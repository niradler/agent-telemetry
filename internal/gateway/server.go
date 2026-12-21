package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/report"
	"github.com/niradler/agent-telemetry/internal/state"
)

func address(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

func Serve(cfg config.Config, dir string) error {
	key, err := state.ReceiverKey(dir)
	if err != nil {
		return err
	}
	logFile := &lumberjack.Logger{Filename: state.LogPath(dir), MaxSize: 5, MaxBackups: 3}
	defer logFile.Close()
	slog.SetDefault(slog.New(slog.NewJSONHandler(io.MultiWriter(os.Stderr, logFile), nil)))
	ctx, cancel := context.WithCancel(context.Background())
	g, err := Start(ctx, cfg, state.QueuePath(dir))
	if err != nil {
		cancel()
		return err
	}
	defer func() {
		cancel()
		g.Close()
	}()
	srv := &http.Server{
		Addr:           address(cfg.Port),
		Handler:        g.Handler(key),
		ReadTimeout:    10 * time.Second,
		WriteTimeout:   20 * time.Second,
		IdleTimeout:    30 * time.Second,
		MaxHeaderBytes: 16 << 10,
	}
	stopped, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	failure := make(chan error, 1)
	go func() { failure <- srv.ListenAndServe() }()
	slog.Info("gateway starting", "address", srv.Addr, "pid", os.Getpid(), "destinations", len(cfg.Destinations))
	select {
	case err := <-failure:
		return fmt.Errorf("listen on %s: %w", srv.Addr, err)
	case <-stopped.Done():
		shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		return srv.Shutdown(shutdown)
	}
}

type routeStatus struct {
	Bytes           int64 `json:"bytes"`
	Delivered       int64 `json:"delivered"`
	Failures        int64 `json:"failures"`
	LastSuccessUnix int64 `json:"lastSuccessUnix"`
	Pending         int64 `json:"pending"`
}

func Status(ctx context.Context, cfg config.Config, dir string, w io.Writer) error {
	db, err := openQueue(ctx, state.QueuePath(dir))
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "SELECT route,bytes,delivered,failures,last_ok,(SELECT count(*) FROM pending p WHERE p.route=t.route) FROM totals t")
	if err != nil {
		return fmt.Errorf("read queue totals: %w", err)
	}
	defer rows.Close()
	names := map[string]string{}
	result := map[string]routeStatus{}
	for _, d := range cfg.Destinations {
		names[d.Key()] = d.Name
		result[d.Name] = routeStatus{}
	}
	for rows.Next() {
		var key string
		var s routeStatus
		if err := rows.Scan(&key, &s.Bytes, &s.Delivered, &s.Failures, &s.LastSuccessUnix, &s.Pending); err != nil {
			return fmt.Errorf("read queue row: %w", err)
		}
		name := names[key]
		if name == "" {
			if s.Pending == 0 {
				continue
			}
			name = "inactive-" + key
		}
		result[name] = s
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read queue totals: %w", err)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(result)
}

var reportClient = &http.Client{Timeout: 15 * time.Second}

// DuckDB holds an exclusive file lock while serving. SQLite supports a
// concurrent reader, so it needs no HTTP reporting surface.
func needsReportServer(cfg config.Config) bool {
	for _, d := range cfg.Destinations {
		if d.Type == config.DuckDB {
			return true
		}
	}
	return false
}

func Report(ctx context.Context, cfg config.Config, dir string, w io.Writer) error {
	if !needsReportServer(cfg) {
		return report.Write(ctx, w, cfg.Destinations, report.Live{})
	}
	key, err := state.ExistingKey(dir)
	if errors.Is(err, state.ErrNoReceiverKey) {
		return report.Write(ctx, w, cfg.Destinations, nil)
	}
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address(cfg.Port)+"/report", nil)
	if err != nil {
		return fmt.Errorf("build report request: %w", err)
	}
	req.Header.Set(keyHeader, key)
	resp, err := reportClient.Do(req)
	if err != nil {
		return report.Write(ctx, w, cfg.Destinations, nil)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("gateway report unavailable: HTTP %d", resp.StatusCode)
	}
	_, err = io.Copy(w, io.LimitReader(resp.Body, 65536))
	return err
}
