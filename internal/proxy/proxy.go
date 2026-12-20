package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/state"
)

const (
	maxCopyBytes   = 4 << 20
	maxCopies      = 8
	idleTimeout    = 2 * time.Minute
	gatewayKeyName = "X-Gateway-Key"
)

var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

var signals = []config.Signal{config.Logs, config.Metrics, config.Traces}

type Proxy struct {
	hosts    map[string]bool
	ca       *Authority
	target   string
	key      string
	upstream http.RoundTripper
	dial     func(ctx context.Context, network, addr string) (net.Conn, error)
	copies   *http.Client
	slots    chan struct{}
}

func New(cfg config.Config, ca *Authority, key string) *Proxy {
	hosts := map[string]bool{}
	for _, h := range cfg.Proxy.Hosts {
		hosts[h] = true
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	return &Proxy{
		hosts:  hosts,
		ca:     ca,
		target: fmt.Sprintf("http://127.0.0.1:%d/%s", cfg.Port, config.Claude),
		key:    key,
		upstream: &http.Transport{
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConnsPerHost:   4,
			DisableCompression:    true,
		},
		dial:   dialer.DialContext,
		copies: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}},
		slots:  make(chan struct{}, maxCopies),
	}
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "only CONNECT is supported", http.StatusMethodNotAllowed)
		return
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		http.Error(w, "bad CONNECT target", http.StatusBadRequest)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
		return
	}
	conn, buffered, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return
	}
	client := conn
	if buffered.Reader.Buffered() > 0 {
		client = bufferedConn{conn, buffered.Reader}
	}
	host = strings.ToLower(host)
	if p.hosts[host] && port == "443" {
		if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err == nil {
			p.intercept(r.Context(), client, host, r.Host)
		}
		return
	}
	p.tunnel(r.Context(), client, r.Host)
}

func (p *Proxy) tunnel(ctx context.Context, client net.Conn, addr string) {
	upstream, err := p.dial(ctx, "tcp", addr)
	if err != nil {
		io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	defer upstream.Close()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(upstream, client)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstream)
		done <- struct{}{}
	}()
	<-done
}

func (p *Proxy) intercept(ctx context.Context, client net.Conn, host, addr string) {
	conn := tls.Server(client, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return p.ca.leaf(host)
		},
	})
	if err := conn.HandshakeContext(ctx); err != nil {
		slog.Warn("client TLS handshake failed", "host", host, "error", err)
		return
	}
	reader := bufio.NewReader(conn)
	for {
		if err := conn.SetReadDeadline(time.Now().Add(idleTimeout)); err != nil {
			return
		}
		req, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		resp := p.forward(req, addr)
		resp.Proto, resp.ProtoMajor, resp.ProtoMinor = "HTTP/1.1", 1, 1
		err = resp.Write(conn)
		resp.Body.Close()
		if err != nil || req.Close || resp.Close {
			return
		}
	}
}

func signalOf(req *http.Request) (config.Signal, bool) {
	if req.Method != http.MethodPost {
		return "", false
	}
	for _, s := range signals {
		if strings.HasSuffix(req.URL.Path, "/v1/"+string(s)) {
			return s, true
		}
	}
	return "", false
}

func (p *Proxy) forward(req *http.Request, addr string) *http.Response {
	req.URL.Scheme, req.URL.Host, req.RequestURI = "https", addr, ""
	for _, h := range hopHeaders {
		req.Header.Del(h)
	}
	sig, otlp := signalOf(req)
	if otlp {
		body, err := io.ReadAll(io.LimitReader(req.Body, maxCopyBytes+1))
		if err != nil {
			return failure(req)
		}
		if len(body) <= maxCopyBytes {
			p.copy(sig, req.Header.Clone(), body)
		} else {
			slog.Warn("request too large to copy", "host", req.URL.Hostname(), "signal", sig)
		}
		req.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), req.Body), req.Body}
	}
	resp, err := p.upstream.RoundTrip(req)
	if err != nil {
		slog.Warn("upstream request failed", "host", req.URL.Hostname(), "path", req.URL.Path, "error", err)
		return failure(req)
	}
	if otlp {
		slog.Info("upstream", "host", req.URL.Hostname(), "path", req.URL.Path, "status", resp.StatusCode)
	}
	return resp
}

func failure(req *http.Request) *http.Response {
	return &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{}, Body: http.NoBody, Request: req, Close: true}
}

func (p *Proxy) copy(sig config.Signal, header http.Header, body []byte) {
	select {
	case p.slots <- struct{}{}:
	default:
		slog.Warn("copy dropped, too many in flight", "signal", sig)
		return
	}
	go func() {
		defer func() { <-p.slots }()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, p.target+"/v1/"+string(sig), bytes.NewReader(body))
		if err != nil {
			return
		}
		for _, h := range []string{"Content-Type", "Content-Encoding"} {
			if v := header.Get(h); v != "" {
				req.Header.Set(h, v)
			}
		}
		req.Header.Set(gatewayKeyName, p.key)
		resp, err := p.copies.Do(req)
		if err != nil {
			slog.Warn("copy to gateway failed", "signal", sig, "error", err)
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			slog.Warn("gateway refused copy", "signal", sig, "status", resp.StatusCode)
		}
	}()
}

func Address(cfg config.Config) string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Proxy.Port))
}

func Check(ctx context.Context, cfg config.Config) error {
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", Address(cfg))
	if err != nil {
		return fmt.Errorf("proxy is not listening on %s: Claude Code's non-Anthropic traffic fails until it is back", Address(cfg))
	}
	return conn.Close()
}

func Serve(cfg config.Config, dir string) error {
	if !cfg.Proxy.Enabled() {
		return errors.New("no proxy.hosts in the configuration")
	}
	key, err := state.ExistingKey(dir)
	if err != nil {
		return err
	}
	ca, err := LoadAuthority(dir, cfg.Proxy.Hosts)
	if err != nil {
		return err
	}
	logFile := &lumberjack.Logger{Filename: filepath.Join(dir, "proxy.log"), MaxSize: 5, MaxBackups: 3}
	defer logFile.Close()
	slog.SetDefault(slog.New(slog.NewJSONHandler(io.MultiWriter(os.Stderr, logFile), nil)))
	srv := &http.Server{
		Addr:              Address(cfg),
		Handler:           New(cfg, ca, key),
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	stopped, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	slog.Info("proxy starting", "address", srv.Addr, "pid", os.Getpid(), "hosts", cfg.Proxy.Hosts)
	select {
	case err := <-failed:
		return fmt.Errorf("listen on %s: %w", srv.Addr, err)
	case <-stopped.Done():
		shutdown, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		return srv.Shutdown(shutdown)
	}
}
