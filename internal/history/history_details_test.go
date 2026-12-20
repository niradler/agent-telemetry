package history

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/state"
	"github.com/niradler/agent-telemetry/internal/store"
)

func TestHistoryMetadataBoundaries(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if e := state.WriteFile(filepath.Join(dir, "sessions", "test.jsonl"), []byte(`{"type":"session_meta","payload":{"id":"private","cwd":"/private/repo"}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","server":"orc","tool":"tool_invoke","arguments":{"name":"list","arguments":{"raw":"private"}},"duration":{"secs":1,"nanos":32000000},"status":"failed"}}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","command":["C:\\Program Files\\PowerShell\\7\\pwsh.exe","-Command","git status private"],"status":"completed"}}}
{"type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":100,"last_token_usage":{"input_tokens":83}}}}
{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","input":"read /private/skills/example/SKILL.md"}}
`)); e != nil {
		t.Fatal(e)
	}
	if e := state.WriteFile(filepath.Join(dir, "projects", "test.jsonl"), []byte(`{"sessionId":"private","type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__tracker__search","id":"x","input":{"query":"private"}},{"type":"tool_use","name":"Skill","input":{"skill":"example"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"x","is_error":true,"content":"private"}]}}`)); e != nil {
		t.Fatal(e)
	}
	agents := []config.Agent{"claude", "codex"}
	plain, e := Collect(t.Context(), agents)
	if e != nil || len(plain.details) != 0 {
		t.Fatal(e)
	}
	s, e := collect(t.Context(), agents, true)
	if e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(s.details)
	if bytes.Contains(b, []byte("private")) {
		t.Fatal("leaked sensitive text")
	}
	counts := map[string]int{}
	for _, o := range s.details {
		counts[o.Kind]++
		switch o.Kind {
		case "mcp":
			if o.Status != "failed" || o.Server == "orc" && (o.Label != "list" || o.Duration != 1032) {
				t.Fatal(o)
			}
		case "command":
			if o.Label != "git" || o.Method != "pwsh" {
				t.Fatal(o)
			}
		case "project":
			if o.Label != "repo" {
				t.Fatal(o)
			}
		case "request":
			if o.Input != 83 || o.Window != 100 {
				t.Fatal(o)
			}
		}
	}
	for name, want := range map[string]int{"tool": 3, "mcp": 2, "skill": 1, "skill_file": 1, "command": 1, "project": 1, "request": 1} {
		if counts[name] != want {
			t.Fatal(counts)
		}
	}
	checkReplay(t, dir, s)
}

func checkReplay(t *testing.T, dir string, s Scan) {
	t.Helper()
	for _, engine := range []config.DestinationType{"sqlite", "duckdb"} {
		d := config.Destination{Type: engine, Path: filepath.Join(dir, string(engine)+".db")}
		for range 2 {
			if err := write(t.Context(), d, s.Rows, s.details); err != nil {
				t.Fatal(err)
			}
		}
		db, err := store.Open(t.Context(), engine, d.Path)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err = db.QueryRowContext(t.Context(), "select count(*) from history_observations").Scan(&n); err != nil || n != len(s.details) {
			t.Fatal(err, n)
		}
		db.Close()
	}
}

func TestOpenCodeDetailTimestamps(t *testing.T) {
	dir := seed(t)
	ctx := t.Context()
	agents := []config.Agent{config.OpenCode}
	if _, err := collect(ctx, agents, true); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, config.SQLite, filepath.Join(dir, "opencode", "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `ALTER TABLE session_v2 ADD COLUMN directory TEXT DEFAULT '/private/repo';
ALTER TABLE session_message ADD COLUMN data TEXT;
ALTER TABLE session_part ADD COLUMN data TEXT;
INSERT INTO session_message VALUES('a',101000,'assistant','private','{"tokens":{"input":30,"cache":{"read":2}}}');
INSERT INTO session_part VALUES('a',0,102000,'tool','private','{"name":"bash","state":{"status":"error","input":{"command":"git status private"}}}');
INSERT INTO session VALUES('legacy',103000,0,0,0,0);
INSERT INTO part VALUES('p',104000,'{"type":"tool","tool":"read"}','legacy');`)
	if err != nil {
		t.Fatal(err)
	}
	scan, err := collect(ctx, agents, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.details) != 5 {
		t.Fatalf("got %d observations", len(scan.details))
	}
	for _, o := range scan.details {
		if o.TS < 100 || o.TS > 104 {
			t.Fatal(o)
		}
		if o.Kind == "request" && o.Input != 32 {
			t.Fatal(o)
		}
		if o.Kind == "command" && (o.Status != "error" || o.Label != "git") {
			t.Fatal(o)
		}
	}
}

func TestDetailDestinationScope(t *testing.T) {
	dir := seed(t)
	d := config.Destination{Name: "local", Type: config.SQLite, Path: filepath.Join(dir, "test.db"), Agents: []config.Agent{config.Claude}}
	cfg := config.Config{Agents: []config.Agent{config.Codex, config.Claude}, Destinations: []config.Destination{d}}
	ctx := t.Context()
	if err := Import(ctx, cfg, t.TempDir(), d.Name, time.Time{}, true, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d.Path); !os.IsNotExist(err) {
		t.Fatal("dry run touched database")
	}
	if err := Import(ctx, cfg, t.TempDir(), d.Name, time.Time{}, false, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, d.Type, d.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n, other int
	if err := db.QueryRowContext(ctx, "SELECT count(*),sum(agent!='claude') FROM history_observations").Scan(&n, &other); err != nil || n == 0 || other != 0 {
		t.Fatal(n, other, err)
	}
}

func TestSensitiveLabels(t *testing.T) {
	for _, label := range []string{"api_key", "sk-example", "user@example.org", "/tmp/private", "a b", "github_pat_example"} {
		if safeLabel(label) != "unclassified" {
			t.Fatal("sensitive label allowed")
		}
	}
}
