package agentconfig

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/niradler/agent-telemetry/internal/config"
)

func testConfig() config.Config {
	return config.Config{Port: config.DefaultPort, Agents: []config.Agent{config.Claude, config.Codex}}
}

func TestApplyAndRestore(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("CODEX_HOME", dir)
	codex := filepath.Join(dir, "config.toml")
	original := []byte("model = \"test\"\n")
	if err := os.WriteFile(codex, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Configure(testConfig(), dir, DryRun, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "receiver.key")); !os.IsNotExist(err) {
		t.Fatal("dry run wrote the receiver key")
	}
	for range 2 {
		if err := Configure(testConfig(), dir, Apply, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	var settings struct{ Env map[string]string }
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Env["OTEL_EXPORTER_OTLP_ENDPOINT"] != "http://127.0.0.1:14320/claude" || settings.Env["OTEL_LOG_USER_PROMPTS"] != "0" {
		t.Errorf("unexpected Claude env: %v", settings.Env)
	}
	if err := Configure(testConfig(), dir, Restore, io.Discard); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(codex)
	if !bytes.Equal(got, original) {
		t.Fatalf("restore lost Codex settings: %q", got)
	}
}

func TestApplyRefusesForeignSettings(t *testing.T) {
	if _, err := patchCodex([]byte("[otel]\n"), "", ""); err == nil {
		t.Error("overwrote an existing Codex otel table")
	}
	if _, err := patchClaude([]byte(`{"env":{"OTEL_EXPORTER_OTLP_HEADERS":"foreign"}}`), "", ""); err == nil {
		t.Error("overwrote existing Claude headers")
	}
	if _, err := patchClaude([]byte(`{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"http://127.0.0.1:14319"}}`), "http://127.0.0.1:14320/claude", "k"); err == nil {
		t.Error("overwrote an existing Claude endpoint")
	}
}

func TestApplyRefusesChangedSettings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	cfg := config.Config{Port: config.DefaultPort, Agents: []config.Agent{config.Claude}}
	if err := Configure(cfg, dir, Apply, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"model":"changed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Configure(cfg, dir, Restore, io.Discard); err == nil {
		t.Fatal("restore replaced settings edited after apply")
	}
}
