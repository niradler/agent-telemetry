package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent-telemetry.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadRejectsUnsafeConfig(t *testing.T) {
	cases := map[string]string{
		"plain HTTP to a remote host": `"type":"otlp","endpoint":"http://example.org"`,
		"credentials in the URL":      `"type":"otlp","endpoint":"https://user:p@example.org"`,
		"empty signal list":           `"type":"otlp","endpoint":"https://example.org","signals":[]`,
		"unknown field":               `"type":"otlp","endpoint":"https://example.org","secret":"bad"`,
		"unset token variable":        `"type":"otlp","endpoint":"https://example.org","tokenEnv":"AGENT_TELEMETRY_UNSET"`,
		"unknown type":                `"type":"kafka","path":"x"`,
		"queue path collision":        `"type":"sqlite","path":".gateway/queue.sqlite"`,
	}
	for name, dest := range cases {
		t.Run(name, func(t *testing.T) {
			path := write(t, `{"version":1,"agents":["claude"],"destinations":[{"name":"test",`+dest+`}]}`)
			if _, err := Load(path); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestLoadAppliesDefaults(t *testing.T) {
	t.Setenv("TEAM_NAME", "platform")
	path := write(t, `{"version":1,"agents":["claude","codex"],"attributes":{"team":"${env:TEAM_NAME}"},"destinations":[{"name":"local","type":"sqlite","path":"events.sqlite"}]}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	d := cfg.Destinations[0]
	if cfg.Port != DefaultPort || cfg.BufferMiB != DefaultBufferMiB || d.RetentionDays != DefaultRetentionDays {
		t.Errorf("defaults not applied: %+v", cfg)
	}
	if d.Path != filepath.Join(filepath.Dir(path), "events.sqlite") {
		t.Errorf("relative path not resolved: %s", d.Path)
	}
	if cfg.Attributes["team"] != "platform" {
		t.Errorf("env attribute not resolved: %v", cfg.Attributes)
	}
}

func TestLoadRefusesCredentialAsAttribute(t *testing.T) {
	t.Setenv("OTLP_TOKEN", "secret-value")
	path := write(t, `{"version":1,"agents":["claude"],"attributes":{"team":"${env:OTLP_TOKEN}"},"destinations":[{"name":"c","type":"otlp","endpoint":"https://example.org","tokenEnv":"OTLP_TOKEN"}]}`)
	_, err := Load(path)
	if err == nil || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("credential leaked or accepted: %v", err)
	}
}

func TestExamplesValidate(t *testing.T) {
	t.Setenv("OTLP_TOKEN", "x")
	t.Setenv("CLICKHOUSE_INGEST_PASSWORD", "x")
	files, err := filepath.Glob("../../examples/*.json")
	if err != nil || len(files) < 3 {
		t.Fatalf("examples not found: %v", err)
	}
	for _, f := range files {
		if filepath.Base(f) == "schema.json" {
			continue
		}
		if _, err := Load(f); err != nil {
			t.Errorf("%s: %v", filepath.Base(f), err)
		}
	}
}

func TestLoadRejectsBadPII(t *testing.T) {
	for name, pii := range map[string]string{
		"unknown built-in": `{"off":["phone"]}`,
		"invalid regex":    `{"patterns":{"ticket":"("}}`,
		"invalid name":     `{"patterns":{"bad name":"x"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := write(t, `{"version":1,"agents":["claude"],"pii":`+pii+`,"destinations":[{"name":"local","type":"sqlite","path":"events.sqlite"}]}`)
			if _, err := Load(path); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}
