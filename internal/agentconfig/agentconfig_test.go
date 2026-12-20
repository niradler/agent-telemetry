package agentconfig

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/proxy"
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
	if _, err := patchClaude([]byte(`{"env":{"OTEL_EXPORTER_OTLP_HEADERS":"foreign"}}`), "", "", proxyEnv{}); err == nil {
		t.Error("overwrote existing Claude headers")
	}
	if _, err := patchClaude([]byte(`{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"http://127.0.0.1:14319"}}`), "http://127.0.0.1:14320/claude", "k", proxyEnv{}); err == nil {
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

func TestApplyManagesProxySettings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	settings := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(settings, []byte(`{"env":{"HTTPS_PROXY":"http://127.0.0.1:3128","NODE_EXTRA_CA_CERTS":"/old/mitmproxy-ca-cert.pem"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Port: config.DefaultPort, Agents: []config.Agent{config.Claude}, Proxy: config.Proxy{Port: 3129, Hosts: []string{"otlp.example.com"}}}
	if err := Configure(cfg, dir, Apply, io.Discard); err != nil {
		t.Fatal(err)
	}
	env := func() map[string]string {
		var s struct{ Env map[string]string }
		data, _ := os.ReadFile(settings)
		if err := json.Unmarshal(data, &s); err != nil {
			t.Fatal(err)
		}
		return s.Env
	}
	got := env()
	if got["HTTPS_PROXY"] != "http://127.0.0.1:3129" || got["NODE_EXTRA_CA_CERTS"] != proxy.CAPath(dir) || got["NO_PROXY"] != noProxy {
		t.Fatalf("proxy env not written: %v", got)
	}
	if _, err := os.Stat(proxy.CAPath(dir)); err != nil {
		t.Fatalf("apply did not create the CA: %v", err)
	}
	cfg.Proxy = config.Proxy{}
	if err := Configure(cfg, dir, Apply, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"HTTPS_PROXY", "NO_PROXY", "NODE_EXTRA_CA_CERTS"} {
		if v, ok := env()[k]; ok {
			t.Errorf("%s kept after proxy removed: %q", k, v)
		}
	}
	foreign := map[string]string{
		"remote proxy": `{"env":{"HTTPS_PROXY":"http://proxy.example.com:8080"}}`,
		"other CA":     `{"env":{"NODE_EXTRA_CA_CERTS":"/etc/company-ca.pem"}}`,
	}
	for name, body := range foreign {
		t.Run(name, func(t *testing.T) {
			if _, err := patchClaude([]byte(body), "http://127.0.0.1:14320/claude", "k", proxyEnv{url: "http://127.0.0.1:3128", ca: "/ca.pem"}); err == nil {
				t.Fatal("overwrote foreign proxy settings")
			}
		})
	}
}
