package pipeline

import (
	"bytes"
	"strings"
	"testing"

	"github.com/niradler/agent-telemetry/internal/config"
)

const sample = `{"resourceLogs":[{"resource":{"attributes":[{"key":"user.email","value":{"stringValue":"private"}}]},"scopeLogs":[{"scope":{"name":"private"},"logRecords":[{"eventName":"allowed","timeUnixNano":"1700000000000000000","body":{"stringValue":"private"},"attributes":[{"key":"directory","value":{"stringValue":"private"}},{"key":"password","value":{"stringValue":"private"}},{"key":"model","value":{"stringValue":"model-a"}}]},{"eventName":"private"}]}]}]}`

func testConfig() config.Config {
	return config.Config{
		Agents:     []config.Agent{config.Claude, config.Codex},
		Events:     []string{"allowed"},
		Keep:       []string{"password"},
		Attributes: map[string]string{"team": "shared"},
		Rules:      []config.Rule{{Agent: config.Claude, Event: "allowed", Add: map[string]string{"kind": "test"}}},
	}
}

func TestProcessDropsPrivateFields(t *testing.T) {
	raw, err := Decode(config.Logs, []byte(sample), true)
	if err != nil {
		t.Fatal(err)
	}
	data, n, err := Process(testConfig(), raw, config.Claude, config.Logs, config.Destination{})
	if err != nil || n != 1 {
		t.Fatalf("records=%d err=%v", n, err)
	}
	for _, want := range []string{"custom.kind", "custom.team", "model-a", `"claude-code"`} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("missing %s in %s", want, data)
		}
	}
	if bytes.Contains(data, []byte("private")) {
		t.Errorf("private value leaked: %s", data)
	}
	if _, err := Decode(config.Logs, data, true); err != nil {
		t.Fatalf("output is not valid OTLP: %v", err)
	}
}

func TestProcessRedactsPerDestination(t *testing.T) {
	cfg := testConfig()
	cfg.Device = "laptop"
	raw, err := Decode(config.Logs, []byte(sample), true)
	if err != nil {
		t.Fatal(err)
	}
	data, _, err := Process(cfg, raw, config.Codex, config.Logs, config.Destination{Redact: []string{"host.name", "model", "custom.team"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"laptop", "model-a", "custom.team"} {
		if bytes.Contains(data, []byte(gone)) {
			t.Errorf("%s survived redaction: %s", gone, data)
		}
	}
}

func TestProcessKeepsToolContext(t *testing.T) {
	in := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":"allowed","attributes":[` +
		`{"key":"mcp_server.name","value":{"stringValue":"docs"}},{"key":"mcp_tool.name","value":{"stringValue":"search"}},` +
		`{"key":"skill.name","value":{"stringValue":"review"}},{"key":"context_window_size","value":{"intValue":"200000"}},` +
		`{"key":"tool_parameters","value":{"stringValue":"private"}},{"key":"tool_input","value":{"stringValue":"private"}},` +
		`{"key":"arguments","value":{"stringValue":"private"}}]},{"eventName":"allowed","attributes":[` +
		`{"key":"tool_parameters","value":{"stringValue":"{\"mcp_server_name\":\"tracker\",\"mcp_tool_name\":\"list_tasks\",\"full_command\":\"private\"}"}}]}]}]}]}`
	raw, err := Decode(config.Logs, []byte(in), true)
	if err != nil {
		t.Fatal(err)
	}
	data, _, err := Process(testConfig(), raw, config.Claude, config.Logs, config.Destination{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mcp_server.name", "docs", "mcp_tool.name", "search", "skill.name", "review", "context_window_size", "tracker", "list_tasks"} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("missing %s in %s", want, data)
		}
	}
	if bytes.Contains(data, []byte("private")) {
		t.Errorf("tool input leaked: %s", data)
	}
}

func TestProcessScrubsPII(t *testing.T) {
	in := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":"allowed","attributes":[` +
		`{"key":"model","value":{"stringValue":"a@b.io at /Users/someone/x from 10.1.2.3 key sk-abcdefghijklmnopqrst"}},` +
		`{"key":"status","value":{"stringValue":"TICKET-42 ok"}},{"key":"operation","value":{"stringValue":"dev@corp.com"}}]}]}]}]}`
	cfg := testConfig()
	cfg.PII = config.PII{Off: []string{"email"}, Patterns: map[string]string{"ticket": `TICKET-\d+`}}
	raw, err := Decode(config.Logs, []byte(in), true)
	if err != nil {
		t.Fatal(err)
	}
	data, _, err := Process(cfg, raw, config.Claude, config.Logs, config.Destination{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[pii:home]/x", "[pii:ip]", "[pii:token]", "[pii:ticket] ok", "dev@corp.com"} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("missing %s in %s", want, data)
		}
	}
	for _, gone := range []string{"someone", "10.1.2.3", "sk-abc", "TICKET-42"} {
		if bytes.Contains(data, []byte(gone)) {
			t.Errorf("%s survived: %s", gone, data)
		}
	}
	cfg.PII = config.PII{}
	data, _, _ = Process(cfg, raw, config.Claude, config.Logs, config.Destination{})
	if !bytes.Contains(data, []byte("[pii:email]")) {
		t.Errorf("built-in email filter off by default: %s", data)
	}
}

func BenchmarkProcess(b *testing.B) {
	cfg := testConfig()
	b.ReportAllocs()
	for b.Loop() {
		raw, err := Decode(config.Logs, []byte(sample), true)
		if err != nil {
			b.Fatal(err)
		}
		if _, n, err := Process(cfg, raw, config.Claude, config.Logs, config.Destination{}); err != nil || n != 1 {
			b.Fatal(err)
		}
	}
}

func TestProcessDropsContentAndIdentityNames(t *testing.T) {
	names := []string{
		"new_context", "system_prompt_preview", "decision_reason", "ai.response.toolCalls", "ai.response.object", "ai.response.reasoning",
		"input.value", "llm.prompts.0", "mcp_server_origin", "server.address", "query", "url", "file_path", "cwd", "stdout", "argv",
		"exception.stacktrace", "user.name", "enduser.id", "auth.account_id", "connected_account_email",
	}
	attrs := []string{}
	for _, n := range names {
		attrs = append(attrs, `{"key":"`+n+`","value":{"stringValue":"private"}}`)
	}
	in := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":"allowed","attributes":[` + strings.Join(attrs, ",") +
		`,{"key":"query_source","value":{"stringValue":"main"}},{"key":"context_window_size","value":{"intValue":"1"}}]}]}]}]}`
	raw, err := Decode(config.Logs, []byte(in), true)
	if err != nil {
		t.Fatal(err)
	}
	data, _, err := Process(testConfig(), raw, config.Claude, config.Logs, config.Destination{})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("private")) {
		t.Errorf("content leaked: %s", data)
	}
	for _, want := range []string{"query_source", "context_window_size"} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("missing %s in %s", want, data)
		}
	}
}

func TestProcessToolContextRespectsRedactAndExistingKeys(t *testing.T) {
	params := `{"key":"tool_parameters","value":{"stringValue":"{\"mcp_server_name\":\"tracker\",\"skill_name\":\"review\"}"}}`
	in := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":"allowed","attributes":[` +
		`{"key":"mcp_server.name","value":{"stringValue":"top"}},` + params + `]}]}]}]}`
	raw, err := Decode(config.Logs, []byte(in), true)
	if err != nil {
		t.Fatal(err)
	}
	data, _, err := Process(testConfig(), raw, config.Claude, config.Logs, config.Destination{})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(data, []byte(`"mcp_server.name"`)) != 1 || bytes.Contains(data, []byte("tracker")) {
		t.Errorf("promoted key duplicated an existing one: %s", data)
	}
	c := testConfig()
	c.Redact = []string{"tool_parameters"}
	data, _, err = Process(c, raw, config.Claude, config.Logs, config.Destination{})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("skill.name")) {
		t.Errorf("redacted tool_parameters still promoted: %s", data)
	}
}

func TestProcessScrubsSpanNames(t *testing.T) {
	in := `{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"read /Users/someone/x","startTimeUnixNano":"1","endTimeUnixNano":"2"}]}]}]}`
	raw, err := Decode(config.Traces, []byte(in), true)
	if err != nil {
		t.Fatal(err)
	}
	c := testConfig()
	c.Events = nil
	data, _, err := Process(c, raw, config.Claude, config.Traces, config.Destination{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("[pii:home]")) || bytes.Contains(data, []byte("someone")) {
		t.Errorf("span name not scrubbed: %s", data)
	}
}
