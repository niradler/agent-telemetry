package e2e

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

type env struct {
	otlp, otlpToken             string
	clickhouse, reader, readKey string
	ingestKey                   string
}

func load(t *testing.T) env {
	t.Helper()
	e := env{
		otlp:       os.Getenv("AGENT_TELEMETRY_E2E_OTLP"),
		otlpToken:  os.Getenv("AGENT_TELEMETRY_E2E_OTLP_TOKEN"),
		clickhouse: os.Getenv("AGENT_TELEMETRY_E2E_CLICKHOUSE"),
		reader:     os.Getenv("AGENT_TELEMETRY_E2E_CLICKHOUSE_USER"),
		readKey:    os.Getenv("AGENT_TELEMETRY_E2E_CLICKHOUSE_PASSWORD"),
		ingestKey:  os.Getenv("AGENT_TELEMETRY_E2E_INGEST_PASSWORD"),
	}
	if e.otlp == "" || e.clickhouse == "" || e.reader == "" || e.readKey == "" {
		t.Skip("set AGENT_TELEMETRY_E2E_OTLP, _CLICKHOUSE, _CLICKHOUSE_USER and _CLICKHOUSE_PASSWORD to run against a live server")
	}
	return e
}

func build(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "agent-telemetry")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../cmd/agent-telemetry")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func writeConfig(t *testing.T, dir string, e env, port int, run string) string {
	t.Helper()
	collector := map[string]any{"name": "collector", "type": "otlp", "endpoint": e.otlp}
	if e.otlpToken != "" {
		collector["tokenEnv"] = "E2E_OTLP_TOKEN"
	}
	dests := []any{
		map[string]any{"name": "analytics", "type": "duckdb", "path": "telemetry.duckdb", "retentionDays": 3650},
		map[string]any{"name": "local", "type": "sqlite", "path": "events.sqlite"},
		collector,
	}
	if e.ingestKey != "" {
		dests = append(dests, map[string]any{"name": "archive", "type": "clickhouse", "endpoint": e.clickhouse, "user": "telemetry_ingest", "passwordEnv": "E2E_INGEST_PASSWORD"})
	}
	cfg := map[string]any{
		"version": 1, "port": port, "agents": []string{"claude", "codex"}, "device": "e2e",
		"attributes": map[string]string{"run": run}, "destinations": dests,
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agent-telemetry.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func gatewayEnv(e env, home string) []string {
	vars := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude"), "CODEX_HOME=" + filepath.Join(home, ".codex"), "XDG_DATA_HOME=" + filepath.Join(home, "data")}
	if e.otlpToken != "" {
		vars = append(vars, "E2E_OTLP_TOKEN="+e.otlpToken)
	}
	if e.ingestKey != "" {
		vars = append(vars, "E2E_INGEST_PASSWORD="+e.ingestKey)
	}
	return vars
}

func cli(t *testing.T, bin, config string, vars []string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, append(args, "--config", config)...)
	cmd.Env = vars
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func serve(t *testing.T, bin, config string, vars []string, port int) {
	t.Helper()
	cmd := exec.Command(bin, "serve", "--config", config)
	cmd.Env = vars
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Signal(os.Interrupt)
		cmd.Wait()
		if t.Failed() {
			t.Logf("gateway log:\n%s", logs.String())
		}
	})
	waitFor(t, 15*time.Second, func() bool {
		c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
}

func waitFor(t *testing.T, limit time.Duration, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", limit)
}

func send(t *testing.T, port int, key, path string, body []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("X-Gateway-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: HTTP %d", path, resp.StatusCode)
	}
}

func claudeTelemetry(t *testing.T, now time.Time) (logs, traces, metrics []byte) {
	t.Helper()
	ts := pcommon.NewTimestampFromTime(now)
	l := plog.NewLogs()
	rec := l.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	rec.SetTimestamp(ts)
	rec.SetEventName("claude_code.api_request")
	rec.Body().SetStr("prompt text that must not leave the machine")
	rec.Attributes().PutStr("event.name", "api_request")
	rec.Attributes().PutStr("model", "e2e-model")
	rec.Attributes().PutStr("user.email", "must-not-leave@example.com")
	logs, err := plogotlp.NewExportRequestFromLogs(l).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	tr := ptrace.NewTraces()
	span := tr.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetName("claude_code.llm_request")
	span.SetTraceID(pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}))
	span.SetSpanID(pcommon.SpanID([8]byte{1, 2, 3, 4, 5, 6, 7, 8}))
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(now.Add(-1500 * time.Millisecond)))
	span.SetEndTimestamp(ts)
	for k, v := range map[string]string{"model": "e2e-model", "session.id": "e2e-session"} {
		span.Attributes().PutStr(k, v)
	}
	for k, v := range map[string]int64{"input_tokens": 120, "output_tokens": 30, "duration_ms": 1500, "ttft_ms": 400} {
		span.Attributes().PutInt(k, v)
	}
	span.Attributes().PutDouble("cost_usd", 0.0125)
	traces, err = ptraceotlp.NewExportRequestFromTraces(tr).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	m := pmetric.NewMetrics()
	metric := m.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metric.SetName("claude_code.token.usage")
	sum := metric.SetEmptySum()
	sum.SetIsMonotonic(true)
	sum.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
	point := sum.DataPoints().AppendEmpty()
	point.SetTimestamp(ts)
	point.SetIntValue(150)
	point.Attributes().PutStr("type", "input")
	metrics, err = pmetricotlp.NewExportRequestFromMetrics(m).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	return logs, traces, metrics
}

func query(t *testing.T, e env, sql string) string {
	t.Helper()
	u, err := url.Parse(e.clickhouse)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, u.String(), strings.NewReader(sql))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-ClickHouse-User", e.reader)
	req.Header.Set("X-ClickHouse-Key", e.readKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "error: " + strings.TrimSpace(string(body))
	}
	return strings.TrimSpace(string(body))
}

func seedHistory(t *testing.T, home, session string) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", "e2e")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	lines := fmt.Sprintf(`{"type":"user","timestamp":%q,"sessionId":%q,"message":{"role":"user","content":"hello"}}
{"type":"assistant","timestamp":%q,"sessionId":%q,"message":{"id":"m1","role":"assistant","content":[{"type":"tool_use"}],"usage":{"input_tokens":11,"output_tokens":7}}}
`, now, session, now, session)
	if err := os.WriteFile(filepath.Join(dir, session+".jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLiveServer(t *testing.T) {
	e := load(t)
	bin := build(t)
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	run := "run-" + rand.Text()
	port := freePort(t)
	config := writeConfig(t, dir, e, port, run)
	vars := gatewayEnv(e, home)
	cli(t, bin, config, vars, "validate")
	if e.ingestKey != "" {
		session := "e2e-" + rand.Text()
		seedHistory(t, home, session)
		t.Log(cli(t, bin, config, vars, "history", "--to", "archive,analytics"))
		sum := sha256.Sum256([]byte("claude\x00" + session))
		key := hex.EncodeToString(sum[:16])
		got := query(t, e, fmt.Sprintf("SELECT sum(prompts), sum(tools), sum(input_tokens) FROM agents.history_events FINAL WHERE session_key = '%s'", key))
		if got != "1\t1\t11" {
			t.Fatalf("history_events for the seeded session: %q", got)
		}
	}
	serve(t, bin, config, vars, port)
	key, err := os.ReadFile(filepath.Join(dir, ".gateway", "receiver.key"))
	if err != nil || len(key) < 24 {
		t.Fatalf("receiver key: %v", err)
	}
	logs, traces, metrics := claudeTelemetry(t, time.Now())
	send(t, port, string(key), "/claude/v1/logs", logs)
	send(t, port, string(key), "/claude/v1/traces", traces)
	send(t, port, string(key), "/claude/v1/metrics", metrics)
	where := fmt.Sprintf("ResourceAttributes['custom.run'] = '%s' AND ResourceAttributes['host.name'] = 'e2e' AND ServiceName = 'claude-code'", run)
	checks := map[string]string{
		"logs":    "SELECT count() FROM otel.otel_logs WHERE " + where,
		"traces":  "SELECT count() FROM otel.otel_traces WHERE SpanAttributes['model'] = 'e2e-model' AND " + where,
		"metrics": "SELECT count() FROM otel.otel_metrics_sum WHERE MetricName = 'claude_code.token.usage' AND " + where,
	}
	for name, sql := range checks {
		waitFor(t, 90*time.Second, func() bool { return query(t, e, sql) == "1" })
		t.Logf("%s reached ClickHouse", name)
	}
	leaked := query(t, e, "SELECT count() FROM otel.otel_logs WHERE (Body != '' OR LogAttributes['user.email'] != '') AND "+where)
	if leaked != "0" {
		t.Fatalf("private fields reached the server: %s", leaked)
	}

	if e.ingestKey != "" {
		batches := fmt.Sprintf("SELECT count() FROM agents.gateway_batches FINAL WHERE agent = 'claude' AND position(payload, '%s') > 0", run)
		waitFor(t, 60*time.Second, func() bool { return query(t, e, batches) == "3" })
		t.Log("3 batches stored through the ClickHouse sink")
	}
	status := cli(t, bin, config, vars, "status")
	var routes map[string]struct{ Delivered, Pending int }
	if err := json.Unmarshal([]byte(status), &routes); err != nil {
		t.Fatalf("status: %v\n%s", err, status)
	}
	for name, r := range routes {
		if r.Delivered != 3 || r.Pending != 0 {
			t.Fatalf("route %s: %+v", name, r)
		}
	}
	if len(routes) < 2 {
		t.Fatalf("status: %s", status)
	}
	report := cli(t, bin, config, vars, "report")
	if !strings.Contains(report, "claude") || !strings.Contains(report, "analytics") {
		t.Fatalf("report: %s", report)
	}
}
