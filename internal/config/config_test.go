package config

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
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
		"matches empty":    `{"patterns":{"opt":"x*"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := write(t, `{"version":1,"agents":["claude"],"pii":`+pii+`,"destinations":[{"name":"local","type":"sqlite","path":"events.sqlite"}]}`)
			if _, err := Load(path); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestBuiltinPIIScrubs(t *testing.T) {
	scrubbers, err := PII{}.Scrubbers()
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{
		`C:\Users\someone\repo`, "github_pat_11ABCDEFGHIJKLMNOPQRSTUV", "sk_live_abcdefghijklmnop1234",
		"glpat-abcdefghijklmnopqrst", "Bearer abcdefghijklmnop1234", "-----BEGIN RSA PRIVATE KEY-----", "2001:db8::1", "fe80:0:0:0:0:0:0:1",
	} {
		out := secret
		for _, s := range scrubbers {
			out = s.Re.ReplaceAllString(out, "")
		}
		if out == secret {
			t.Errorf("%q not scrubbed", secret)
		}
	}
	for _, safe := range []string{"10:20:55", "claude-opus-5-5", "mcp__orc__tool_invoke"} {
		out := safe
		for _, s := range scrubbers {
			out = s.Re.ReplaceAllString(out, "")
		}
		if out != safe {
			t.Errorf("%q scrubbed to %q", safe, out)
		}
	}
}

func TestPIIScrubbersDistinguishPatternSets(t *testing.T) {
	one, err := PII{Off: slices.Collect(maps.Keys(BuiltinPII)), Patterns: map[string]string{"a": "x b:y"}}.Scrubbers()
	if err != nil {
		t.Fatal(err)
	}
	two, err := PII{Off: slices.Collect(maps.Keys(BuiltinPII)), Patterns: map[string]string{"a": "x", "b": "y"}}.Scrubbers()
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || len(two) != 2 {
		t.Errorf("got %d and %d scrubbers, want 1 and 2", len(one), len(two))
	}
}

func TestLoadProxy(t *testing.T) {
	load := func(agents, proxy string) (Config, error) {
		return Load(write(t, `{"version":1,"agents":[`+agents+`],"proxy":`+proxy+`,"destinations":[{"name":"local","type":"sqlite","path":"events.sqlite"}]}`))
	}
	cfg, err := load(`"claude"`, `{"hosts":["otlp.example.com"]}`)
	if err != nil || cfg.Proxy.Port != DefaultProxyPort {
		t.Fatalf("default port not applied: %+v %v", cfg.Proxy, err)
	}
	rejected := map[string][2]string{
		"port without hosts": {`"claude"`, `{"port":3128}`},
		"no claude agent":    {`"codex"`, `{"hosts":["otlp.example.com"]}`},
		"same port":          {`"claude"`, `{"port":14320,"hosts":["otlp.example.com"]}`},
		"host with port":     {`"claude"`, `{"hosts":["otlp.example.com:443"]}`},
		"wildcard host":      {`"claude"`, `{"hosts":["*.example.com"]}`},
		"duplicate host":     {`"claude"`, `{"hosts":["otlp.example.com","otlp.example.com"]}`},
		"uppercase host":     {`"claude"`, `{"hosts":["OTLP.example.com"]}`},
	}
	for name, c := range rejected {
		t.Run(name, func(t *testing.T) {
			if _, err := load(c[0], c[1]); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestDeploymentExamples(t *testing.T) {
	t.Setenv("OTLP_TOKEN", "test-only")
	for file, want := range map[string][]DestinationType{
		"local": {SQLite}, "sqlite": {SQLite}, "company": {OTLP}, "local-and-company": {SQLite, OTLP},
	} {
		t.Run(file, func(t *testing.T) {
			cfg, err := Load(filepath.Join("..", "..", "examples", file+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var got []DestinationType
			for _, d := range cfg.Destinations {
				got = append(got, d.Type)
				if d.Type == OTLP && (d.TokenEnv != "OTLP_TOKEN" || !strings.HasPrefix(d.Endpoint, "https://")) {
					t.Fatal("expected authenticated HTTPS collector")
				}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("got %v want %v", got, want)
			}
		})
	}
}
