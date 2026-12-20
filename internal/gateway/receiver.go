package gateway

import (
	"compress/gzip"
	"crypto/subtle"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/pipeline"
	"github.com/niradler/agent-telemetry/internal/report"
)

const (
	maxRequestBytes  = 4 << 20
	maxActiveUploads = 3
	keyHeader        = "X-Gateway-Key"
)

func authorized(r *http.Request, key string) bool {
	return r.Header.Get("Origin") == "" && subtle.ConstantTimeCompare([]byte(r.Header.Get(keyHeader)), []byte(key)) == 1
}

func (g *Gateway) Handler(key string) http.Handler {
	mux := http.NewServeMux()
	slots := make(chan struct{}, maxActiveUploads)
	if needsReportServer(g.cfg) {
		mux.HandleFunc("GET /report", func(w http.ResponseWriter, r *http.Request) {
			if !authorized(r, key) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var out strings.Builder
			if err := report.Write(r.Context(), &out, g.cfg.Destinations, g.live()); err != nil {
				slog.Warn("report failed", "error", err)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Cache-Control", "no-store")
			io.WriteString(w, out.String())
		})
	}
	for _, agent := range g.cfg.Agents {
		for _, signal := range config.Signals {
			mux.HandleFunc("POST /"+string(agent)+"/v1/"+string(signal), func(w http.ResponseWriter, r *http.Request) {
				if !authorized(r, key) {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				select {
				case slots <- struct{}{}:
					defer func() { <-slots }()
				default:
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				g.ingest(w, r, agent, signal)
			})
		}
	}
	return mux
}

func (g *Gateway) ingest(w http.ResponseWriter, r *http.Request, agent config.Agent, signal config.Signal) {
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/x-protobuf" && contentType != "application/json" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	body, status := readBody(w, r)
	if status != http.StatusOK {
		w.WriteHeader(status)
		return
	}
	raw, err := pipeline.Decode(signal, body, contentType == "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if err := g.accept(r.Context(), agent, signal, raw); err != nil {
		slog.Warn("batch rejected", "agent", agent, "signal", signal, "capacity", errors.Is(err, ErrQueueFull), "error", err)
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", contentType)
	if contentType == "application/json" {
		io.WriteString(w, "{}")
		return
	}
	w.WriteHeader(http.StatusOK)
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, int) {
	var reader io.Reader = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	switch r.Header.Get("Content-Encoding") {
	case "gzip":
		z, err := gzip.NewReader(reader)
		if err != nil {
			return nil, http.StatusBadRequest
		}
		defer z.Close()
		reader = z
	case "", "identity":
	default:
		return nil, http.StatusUnsupportedMediaType
	}
	body, err := io.ReadAll(io.LimitReader(reader, maxRequestBytes+1))
	if err != nil || len(body) > maxRequestBytes {
		return nil, http.StatusRequestEntityTooLarge
	}
	return body, http.StatusOK
}
