package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const sample = `{"resourceLogs":[{"resource":{"attributes":[{"key":"user.email","value":{"stringValue":"private"}}]},"scopeLogs":[{"scope":{"name":"private"},"logRecords":[{"eventName":"allowed","timeUnixNano":"1700000000000000000","body":{"stringValue":"private"},"attributes":[{"key":"password","value":{"stringValue":"private"}},{"key":"model","value":{"stringValue":"model-a"}}]},{"eventName":"private"}]}]}]}`

func config() Config {
	return Config{Agents: []string{"claude", "codex"}, Events: []string{"allowed"}, BufferMiB: 1, Keep: []string{"password"}, Attributes: map[string]string{"team": "shared"}, Rules: []Rule{{Agent: "claude", Event: "allowed", Add: map[string]string{"kind": "test"}}}}
}
func TestPrivacy(t *testing.T) {
	raw, e := decode("logs", []byte(sample), true)
	if e != nil {
		t.Fatal(e)
	}
	c := config()
	data, n, e := c.process(raw, "claude", "logs", Destination{})
	if e != nil || n != 1 || bytes.Contains(data, []byte("private")) || !bytes.Contains(data, []byte("custom.kind")) || !bytes.Contains(data, []byte("model-a")) {
		t.Fatal(string(data), n, e)
	}
	if _, e = decode("logs", data, true); e != nil {
		t.Fatal(e)
	}
}
func TestSettings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("CODEX_HOME", dir)
	old := []byte("model = \"test\"\n")
	path := filepath.Join(dir, "config.toml")
	if e := os.WriteFile(path, old, 0600); e != nil {
		t.Fatal(e)
	}
	for _, dry := range []bool{true, false, false} {
		if e := configure(config(), dir, dry, false); e != nil {
			t.Fatal(e)
		}
		if dry {
			if _, e := os.Stat(filepath.Join(dir, "receiver.key")); !os.IsNotExist(e) {
				t.Fatal("dry run wrote files")
			}
		}
	}
	if e := configure(config(), dir, false, true); e != nil {
		t.Fatal(e)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, old) {
		t.Fatal("restore lost settings")
	}
	if _, e := patchCodex([]byte("[otel]\n"), "", ""); e == nil {
		t.Fatal("overwrote existing otel")
	}
	if _, e := patchClaude([]byte(`{"env":{"OTEL_EXPORTER_OTLP_HEADERS":"foreign"}}`), "", ""); e == nil {
		t.Fatal("overwrote existing headers")
	}
}
func TestStorage(t *testing.T) {
	for _, kind := range []string{"duckdb", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			d := Destination{Type: kind, Path: filepath.Join(t.TempDir(), "test."+kind), RetentionDays: 30}
			s, e := openSink(d)
			if e != nil {
				t.Fatal(e)
			}
			defer s.Close()
			b := Batch{"abc", time.Now().Unix(), "claude", "logs", 1, sample}
			for range 2 {
				if e := s.Send(t.Context(), b); e != nil {
					t.Fatal(e)
				}
			}
			var n int
			var payload string
			if e := s.(*local).QueryRow("SELECT count(*),min(payload) FROM gateway_batches").Scan(&n, &payload); e != nil || n != 1 || payload != sample {
				t.Fatal(e, n)
			}
			if e := s.(*local).QueryRow("SELECT count(*) FROM gateway_events WHERE name='allowed'").Scan(&n); e != nil || n != 1 {
				t.Fatal(e, n)
			}
			b.ID = "metrics"
			b.Signal = "metrics"
			b.Payload = `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"tokens","sum":{"dataPoints":[{"asInt":"73"}]}}]}]}]}`
			if e := s.Send(t.Context(), b); e != nil {
				t.Fatal(e)
			}
			if e := s.(*local).QueryRow("SELECT CAST(sample AS INTEGER) FROM gateway_samples WHERE name='tokens'").Scan(&n); e != nil || n != 73 {
				t.Fatal(e, n)
			}
		})
	}
}
func await(t *testing.T, check func() bool) {
	t.Helper()
	end := time.Now().Add(8 * time.Second)
	for time.Now().Before(end) {
		if check() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("condition timed out")
}
func TestRecovery(t *testing.T) {
	var offline atomic.Bool
	offline.Store(true)
	var good, bad atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/bad") {
			bad.Add(1)
			if offline.Load() {
				w.WriteHeader(503)
				return
			}
		} else {
			good.Add(1)
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	c := config()
	c.Destinations = []Destination{{Name: "good", Type: "otlp", Endpoint: server.URL}, {Name: "bad", Type: "otlp", Endpoint: server.URL + "/bad"}}
	path := filepath.Join(t.TempDir(), "q.db")
	ctx, cancel := context.WithCancel(t.Context())
	g, e := start(ctx, c, path)
	if e != nil {
		cancel()
		t.Fatal(e)
	}
	defer func() {
		cancel()
		if g != nil {
			g.close()
		}
	}()
	post := func(key, body string) int {
		req := httptest.NewRequest("POST", "/claude/v1/logs", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Gateway-Key", key)
		w := httptest.NewRecorder()
		g.handler("test").ServeHTTP(w, req)
		return w.Code
	}
	if post("", sample) != 401 || post("test", "{") != 400 || post("test", sample) != 200 {
		t.Fatal("receiver")
	}
	pending := func() int {
		var n int
		if e := g.db.QueryRow("SELECT count(*) FROM pending").Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	await(t, func() bool { return good.Load() == 1 && bad.Load() == 1 && pending() == 1 })
	g.BufferMiB = 0
	if post("test", sample) != 503 || pending() != 1 {
		t.Fatal("capacity")
	}
	cancel()
	g.close()
	offline.Store(false)
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	g, e = start(ctx, c, path)
	if e != nil {
		t.Fatal(e)
	}
	await(t, func() bool { return pending() == 0 })
	if good.Load() != 1 || bad.Load() != 2 {
		t.Fatal("wrong route replay")
	}
}
func TestConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.json")
	for _, bad := range []string{`"endpoint":"http://example.org"`, `"endpoint":"https://user:p@example.org"`, `"endpoint":"https://example.org","signals":[]`, `"endpoint":"https://example.org","secret":"bad"`} {
		data := `{"version":1,"agents":["claude"],"destinations":[{"name":"test","type":"otlp",` + bad + `}]}`
		if !json.Valid([]byte(data)) {
			t.Fatal(data)
		}
		if e := os.WriteFile(file, []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
		if _, err := load(file); err == nil {
			t.Fatal(bad)
		}
	}
}
func BenchmarkPipeline(b *testing.B) {
	c := config()
	b.ReportAllocs()
	for b.Loop() {
		raw, e := decode("logs", []byte(sample), true)
		if e != nil {
			b.Fatal(e)
		}
		if _, n, e := c.process(raw, "claude", "logs", Destination{}); e != nil || n != 1 {
			b.Fatal(e)
		}
	}
}
