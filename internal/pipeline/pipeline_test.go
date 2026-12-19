package pipeline

import (
	"bytes"
	"testing"

	"github.com/niradler/agent-telemetry/internal/config"
)

const sample = `{"resourceLogs":[{"resource":{"attributes":[{"key":"user.email","value":{"stringValue":"private"}}]},"scopeLogs":[{"scope":{"name":"private"},"logRecords":[{"eventName":"allowed","timeUnixNano":"1700000000000000000","body":{"stringValue":"private"},"attributes":[{"key":"password","value":{"stringValue":"private"}},{"key":"model","value":{"stringValue":"model-a"}}]},{"eventName":"private"}]}]}]}`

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
