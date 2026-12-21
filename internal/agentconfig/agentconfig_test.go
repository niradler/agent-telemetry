package agentconfig

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/proxy"
	"github.com/niradler/agent-telemetry/internal/state"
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

func TestApplySurvivesAgentRewrites(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("CODEX_HOME", dir)
	claude, codex := filepath.Join(dir, "settings.json"), filepath.Join(dir, "config.toml")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(claude, `{"model":"a","env":{"FOO":"bar","OTEL_LOG_USER_PROMPTS":"1"}}`)
	write(codex, "model = \"test\"\n\n[mcp_servers.x]\ncommand = \"y\"\n")
	if err := Configure(testConfig(), dir, Apply, io.Discard); err != nil {
		t.Fatal(err)
	}
	key, err := state.ExistingKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	write(claude, `{"theme":"dark","env":{"NEW":"1","FOO":"bar","OTEL_LOG_USER_PROMPTS":"0","OTEL_EXPORTER_OTLP_HEADERS":"x-gateway-key=`+key+`","OTEL_EXPORTER_OTLP_ENDPOINT":"http://127.0.0.1:14320/claude"},"model":"a"}`)
	write(codex, `model = "test"
notify = ["x"]

[mcp_servers.x]
command = "y"

[otel]
log_user_prompt = false

[otel.exporter.otlp-http]
endpoint = "http://127.0.0.1:14320/codex/v1/logs"
protocol = "binary"

[otel.exporter.otlp-http.headers]
x-gateway-key = "`+key+`"

[plugins.z]
enabled = true
`)
	if err := Configure(testConfig(), dir, Apply, io.Discard); err != nil {
		t.Fatalf("apply after the agents rewrote their files: %v", err)
	}
	var tomlSettings map[string]any
	data, _ := os.ReadFile(codex)
	if err := toml.Unmarshal(data, &tomlSettings); err != nil {
		t.Fatal(err)
	}
	if tomlSettings["plugins"] == nil || tomlSettings["notify"] == nil || bytes.Count(data, []byte("[otel]")) != 1 || !bytes.Contains(data, []byte(blockBegin)) {
		t.Fatalf("Codex apply lost settings or duplicated otel:\n%s", data)
	}
	if err := Configure(testConfig(), dir, Restore, io.Discard); err != nil {
		t.Fatal(err)
	}
	var restored struct {
		Theme, Model string
		Env          map[string]string
	}
	data, _ = os.ReadFile(claude)
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"FOO": "bar", "NEW": "1", "OTEL_LOG_USER_PROMPTS": "1"}
	if restored.Theme != "dark" || restored.Model != "a" || !maps.Equal(restored.Env, want) {
		t.Fatalf("Claude restore = %+v, want theme, model and env %v", restored, want)
	}
	tomlSettings = nil
	data, _ = os.ReadFile(codex)
	if err := toml.Unmarshal(data, &tomlSettings); err != nil {
		t.Fatal(err)
	}
	if _, ok := tomlSettings["otel"]; ok || tomlSettings["plugins"] == nil || tomlSettings["mcp_servers"] == nil {
		t.Fatalf("Codex restore kept otel or lost settings:\n%s", data)
	}
}

func TestApplyRefusesForeignExpandedCodexOtel(t *testing.T) {
	foreign := "[otel]\nlog_user_prompt = true\n\n[otel.exporter.otlp-http.headers]\nx-gateway-key = \"someone-else\"\n"
	if _, err := patchCodex([]byte(foreign), "http://127.0.0.1:14320/codex", "ours"); err == nil {
		t.Fatal("took over an otel table with another key")
	}
	if got, err := unpatchCodex([]byte(foreign), "ours"); err != nil || string(got) != foreign {
		t.Fatalf("restore touched a foreign otel table: %v\n%s", err, got)
	}
	if _, err := patchCodex([]byte("otel.exporter = \"x\"\n"), "http://127.0.0.1:14320/codex", "ours"); err == nil {
		t.Fatal("took over a dotted otel key")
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

func TestApplyOpenCodeServiceEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "opencode", "service.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	original := rand.Text()
	initial, err := json.Marshal(map[string]string{"password": original})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, initial, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Port: config.DefaultPort, Agents: []config.Agent{config.OpenCode}}
	for range 2 {
		if err := Configure(cfg, dir, Apply, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	key, err := state.ExistingKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	var got struct {
		Password string
		Env      map[string]string
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Password != original || got.Env["OTEL_EXPORTER_OTLP_ENDPOINT"] != "http://127.0.0.1:14320/opencode" ||
		got.Env["OTEL_EXPORTER_OTLP_HEADERS"] != "x-gateway-key="+key {
		t.Fatal("unexpected OpenCode service settings")
	}
	if err := Configure(cfg, dir, Restore, io.Discard); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	got = struct {
		Password string
		Env      map[string]string
	}{}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Password != original || len(got.Env) != 0 {
		t.Fatal("OpenCode restore left managed env or lost settings")
	}
	if _, err := patchOpenCode([]byte(`{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"http://127.0.0.1:4318"}}`), "http://127.0.0.1:14320/opencode", "k"); err == nil {
		t.Fatal("overwrote existing OpenCode endpoint")
	}
	if _, err := patchOpenCode([]byte(`{"env":{"OTEL_EXPORTER_OTLP_HEADERS":"authorization=Bearer x"}}`), "http://127.0.0.1:14320/opencode", "k"); err == nil {
		t.Fatal("overwrote existing OpenCode headers")
	}
}
