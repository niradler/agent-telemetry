package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/sink"
)

const sample = `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":"allowed","timeUnixNano":"1700000000000000000","body":{"stringValue":"private"}}]}]}]}`

const stream = `{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"LLM.stream","startTimeUnixNano":"1000000","endTimeUnixNano":"4000000","attributes":[{"key":"gen_ai.request.model","value":{"stringValue":"test-model"}},{"key":"gen_ai.prompt","value":{"stringValue":"sensitive"}}],"events":[{"name":"sensitive"}]}]}]}]}`

func start(t *testing.T, cfg config.Config, queue string) (*Gateway, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	g, err := Start(ctx, cfg, queue)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	return g, cancel
}

func post(h http.Handler, path, key, body string, gzipped bool) int {
	reader := strings.NewReader(body)
	req := httptest.NewRequest(http.MethodPost, path, reader)
	if gzipped {
		var buf bytes.Buffer
		z := gzip.NewWriter(&buf)
		z.Write([]byte(body))
		z.Close()
		req = httptest.NewRequest(http.MethodPost, path, &buf)
		req.Header.Set("Content-Encoding", "gzip")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(keyHeader, key)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code
}

func eventually(t *testing.T, check func() bool) {
	t.Helper()
	within(t, 8*time.Second, check)
}

func within(t *testing.T, limit time.Duration, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", limit)
}

func (g *Gateway) pending(t *testing.T) int {
	t.Helper()
	var n int
	if err := g.db.QueryRow("SELECT count(*) FROM pending").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (g *Gateway) delivered() int {
	var n int
	if g.db.QueryRow("SELECT coalesce(sum(delivered),0) FROM totals").Scan(&n) != nil {
		return -1
	}
	return n
}

func TestReceiverRejectsBadRequests(t *testing.T) {
	cfg := config.Config{Agents: []config.Agent{config.Claude}, BufferMiB: 1, Destinations: []config.Destination{{Name: "local", Type: config.SQLite, Path: filepath.Join(t.TempDir(), "l.sqlite"), RetentionDays: 1}}}
	g, cancel := start(t, cfg, filepath.Join(t.TempDir(), "q.sqlite"))
	defer func() { cancel(); g.Close() }()
	h := g.Handler("key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/report", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("SQLite report HTTP status: %d", w.Code)
	}
	cases := []struct {
		name, path, key, body string
		want                  int
	}{
		{"missing key", "/claude/v1/logs", "", sample, http.StatusUnauthorized},
		{"wrong key", "/claude/v1/logs", "nope", sample, http.StatusUnauthorized},
		{"malformed body", "/claude/v1/logs", "key", "{", http.StatusBadRequest},
		{"agent not enabled", "/codex/v1/logs", "key", sample, http.StatusNotFound},
		{"accepted", "/claude/v1/logs", "key", sample, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := post(h, tc.path, tc.key, tc.body, false); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestDeliveryRetriesAndSurvivesRestart(t *testing.T) {
	var offline atomic.Bool
	offline.Store(true)
	var good, bad atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/bad") {
			bad.Add(1)
			if offline.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			return
		}
		good.Add(1)
	}))
	defer server.Close()
	cfg := config.Config{Agents: []config.Agent{config.Claude}, BufferMiB: 1, Destinations: []config.Destination{
		{Name: "good", Type: config.OTLP, Endpoint: server.URL},
		{Name: "bad", Type: config.OTLP, Endpoint: server.URL + "/bad"},
	}}
	queue := filepath.Join(t.TempDir(), "q.sqlite")
	g, cancel := start(t, cfg, queue)
	if post(g.Handler("k"), "/claude/v1/logs", "k", sample, false) != http.StatusOK {
		t.Fatal("receiver refused a valid batch")
	}
	eventually(t, func() bool { return good.Load() == 1 && bad.Load() == 1 && g.pending(t) == 1 })
	g.cfg.BufferMiB = 0
	if post(g.Handler("k"), "/claude/v1/logs", "k", sample, false) != http.StatusServiceUnavailable || g.pending(t) != 1 {
		t.Fatal("full queue accepted new data")
	}
	cancel()
	g.Close()
	offline.Store(false)
	g, cancel = start(t, cfg, queue)
	defer func() { cancel(); g.Close() }()
	eventually(t, func() bool { return g.pending(t) == 0 })
	if good.Load() != 1 || bad.Load() != 2 {
		t.Fatalf("replay went to the wrong route: good=%d bad=%d", good.Load(), bad.Load())
	}
}

func TestOpenCodeSpansAreFilteredPerRoute(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{Agents: []config.Agent{config.OpenCode}, BufferMiB: 2, Device: "test", Destinations: []config.Destination{
		{Name: "analytics", Type: config.DuckDB, Path: filepath.Join(dir, "test.duckdb"), RetentionDays: 7},
		{Name: "local", Type: config.SQLite, Path: filepath.Join(dir, "test.sqlite"), RetentionDays: 7, Redact: []string{"host.name", "gen_ai.request.model"}},
	}}
	g, cancel := start(t, cfg, filepath.Join(dir, "queue.sqlite"))
	defer func() { cancel(); g.Close() }()
	h := g.Handler("secret")
	if code := post(h, "/opencode/v1/traces", "secret", stream, true); code != http.StatusOK {
		t.Fatal(code)
	}
	eventually(t, func() bool { return g.delivered() == 2 })
	for _, r := range g.routes {
		var payload string
		if err := r.sink.(*sink.Local).DB.QueryRow("SELECT payload FROM gateway_batches").Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(payload, "sensitive") || strings.Contains(payload, "test-model") != (r.Name == "analytics") {
			t.Fatalf("%s stored %s", r.Name, payload)
		}
	}
	for _, key := range []string{"", "secret"} {
		req := httptest.NewRequest(http.MethodGet, "/report", nil)
		req.Header.Set(keyHeader, key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if key == "" && w.Code != http.StatusUnauthorized || key != "" && strings.Count(w.Body.String(), "mean duration 3.0 ms") != 2 {
			t.Fatalf("report %q: %d %s", key, w.Code, w.Body.String())
		}
	}
}

func TestDuckDBAndClickHouseWorkTogether(t *testing.T) {
	credential := rand.Text()
	t.Setenv("TEST_CH_PASSWORD", credential)
	var offline atomic.Bool
	offline.Store(true)
	var mu sync.Mutex
	var batches []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-ClickHouse-User") != "telemetry_ingest" || r.Header.Get("X-ClickHouse-Key") != credential {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if offline.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		batches = append(batches, string(body))
		mu.Unlock()
	}))
	defer server.Close()

	dir := t.TempDir()
	local := config.Destination{Name: "local", Type: config.DuckDB, Path: filepath.Join(dir, "telemetry.duckdb"), RetentionDays: 3650}
	company := config.Destination{Name: "company", Type: config.ClickHouse, Endpoint: server.URL, User: "telemetry_ingest", PasswordEnv: "TEST_CH_PASSWORD"}
	cfg := config.Config{Agents: []config.Agent{config.Claude}, BufferMiB: 4, Destinations: []config.Destination{local, company}}
	g, cancel := start(t, cfg, filepath.Join(dir, "queue.sqlite"))
	defer func() { cancel(); g.Close() }()
	h := g.Handler("k")
	if code := post(h, "/claude/v1/logs", "k", sample, false); code != http.StatusOK {
		t.Fatal(code)
	}
	eventually(t, func() bool {
		var n int
		_ = g.routes[0].sink.(*sink.Local).DB.QueryRow("SELECT count(*) FROM gateway_logs").Scan(&n)
		return n == 1 && g.pending(t) == 1
	})
	var localLogs int
	if err := g.routes[0].sink.(*sink.Local).DB.QueryRow("SELECT count(*) FROM gateway_logs").Scan(&localLogs); err != nil || localLogs != 1 {
		t.Fatalf("local DuckDB logs while ClickHouse is down: %d %v", localLogs, err)
	}

	offline.Store(false)
	eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(batches) == 1 && g.pending(t) == 0
	})
	mu.Lock()
	body := batches[0]
	mu.Unlock()
	if !strings.HasPrefix(body, "INSERT INTO agents.gateway_batches FORMAT JSONEachRow\n") || !strings.Contains(body, `"agent":"claude"`) || !strings.Contains(body, `"signal":"logs"`) {
		t.Fatalf("ClickHouse batch: %s", body)
	}
}

func TestThreeAgentLoad(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{Agents: []config.Agent{config.OpenCode, config.Codex, config.Claude}, BufferMiB: 16}
	for _, kind := range []config.DestinationType{config.SQLite, config.DuckDB} {
		cfg.Destinations = append(cfg.Destinations, config.Destination{Name: string(kind), Type: kind, Path: filepath.Join(dir, string(kind)+".db"), RetentionDays: 7})
	}
	g, cancel := start(t, cfg, filepath.Join(dir, "queue.sqlite"))
	defer func() { cancel(); g.Close() }()
	h := g.Handler("k")
	const batches = 300
	records := strings.TrimSuffix(strings.Repeat(`{"eventName":"test"},`, 100), ",")
	payload := fmt.Sprintf(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[%s]}]}]}`, records)
	began := time.Now()
	for i := range batches {
		if code := post(h, "/"+string(cfg.Agents[i%3])+"/v1/logs", "k", payload, false); code != http.StatusOK {
			t.Fatal(i, code)
		}
	}
	acked := time.Since(began)
	within(t, time.Minute, func() bool { return g.delivered() == batches*200 })
	for _, r := range g.routes {
		var n int
		if err := r.sink.(*sink.Local).DB.QueryRow("SELECT count(*) FROM gateway_events").Scan(&n); err != nil || n != batches*100 {
			t.Fatalf("%s: n=%d err=%v", r.Name, n, err)
		}
	}
	t.Logf("30,000 records, 2 local stores, acked in %s, drained in %s", acked, time.Since(began))
}

func TestDeploymentDelivery(t *testing.T) {
	t.Setenv("OTLP_TOKEN", "test-only")
	for _, tc := range []struct {
		example        string
		local, company bool
	}{{"local", true, false}, {"company", false, true}, {"local-and-company", true, true}} {
		t.Run(tc.example, func(t *testing.T) {
			var calls atomic.Int32
			collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || r.URL.Path != "/v1/logs" || r.Header.Get("Authorization") != "Bearer test-only" ||
					!bytes.Contains(body, []byte("allowed")) || bytes.Contains(body, []byte("private")) {
					t.Error("unexpected collector request")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				calls.Add(1)
			}))
			defer collector.Close()
			cfg, err := config.Load(filepath.Join("..", "..", "examples", tc.example+".json"))
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			for i := range cfg.Destinations {
				d := &cfg.Destinations[i]
				switch d.Type {
				case config.SQLite:
					d.Path = filepath.Join(dir, "events.sqlite")
				case config.OTLP:
					d.Endpoint = collector.URL
				default:
					t.Fatalf("unexpected destination type %s", d.Type)
				}
			}
			g, cancel := start(t, cfg, filepath.Join(dir, "queue.sqlite"))
			defer func() { cancel(); g.Close() }()
			if code := post(g.Handler("k"), "/claude/v1/logs", "k", sample, false); code != http.StatusOK {
				t.Fatal(code)
			}
			eventually(t, func() bool { return g.delivered() == len(cfg.Destinations) && g.pending(t) == 0 })
			if (calls.Load() == 1) != tc.company || calls.Load() > 1 {
				t.Fatalf("collector calls: %d", calls.Load())
			}
			locals := g.live()
			if (len(locals) == 1) != tc.local {
				t.Fatalf("local destinations: %d", len(locals))
			}
			if tc.local {
				var n int
				if err := locals["local"].QueryRow("SELECT count(*) FROM gateway_logs WHERE name='allowed' AND details NOT LIKE '%private%'").Scan(&n); err != nil || n != 1 {
					t.Fatalf("local records=%d err=%v", n, err)
				}
			}
		})
	}
}
