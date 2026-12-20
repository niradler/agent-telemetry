package history

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/report"
	"github.com/niradler/agent-telemetry/internal/state"
	"github.com/niradler/agent-telemetry/internal/store"
)

func seed(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	files := map[string]string{
		"projects": `{"sessionId":"private","message":{"id":"mid","content":[{"type":"tool_use","input":"private"}],"usage":{"input_tokens":7,"output_tokens":3}}}
{"sessionId":"private","message":{"id":"mid","usage":{"input_tokens":7,"output_tokens":3}}}`,
		"archived_sessions": `{"type":"session_meta","payload":{"id":"private"}}
{"type":"session_meta","payload":{"id":"parent"}}
{"type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":29,"cached_input_tokens":5,"output_tokens":2}}}`,
	}
	for folder, data := range files {
		if err := state.WriteFile(filepath.Join(dir, folder, "private.jsonl"), []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(t.Context(), config.SQLite, filepath.Join(dir, "opencode", "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE session_v2(id,time_created,tokens_input,tokens_output,tokens_cache_read,tokens_cache_write);
 INSERT INTO session_v2 VALUES('private',100000,10,20,30,40);
 CREATE TABLE session AS SELECT * FROM session_v2;
 CREATE TABLE session_message(id,time_created,type,session_id);
 CREATE TABLE session_part(message_id,ordinal,time_created,type,session_id);
 CREATE TABLE message(id,time_created,data,session_id);
 CREATE TABLE part(id,time_created,data,session_id);`)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCollectCountsWithoutPrivateData(t *testing.T) {
	seed(t)
	scan, err := Collect(t.Context(), []config.Agent{config.Claude, config.Codex, config.OpenCode})
	if err != nil || len(scan.Rows) != 6 || scan.Malformed != 0 {
		t.Fatalf("rows=%d malformed=%d err=%v", len(scan.Rows), scan.Malformed, err)
	}
	data, _ := json.Marshal(scan.Rows)
	if bytes.Contains(data, []byte("private")) {
		t.Errorf("private identifier leaked: %s", data)
	}
	if scan.Rows[4].Session != opaque("codex", "private") || scan.Rows[1].Input != 0 || scan.Rows[4].Input != 24 {
		t.Errorf("wrong session key or token counts: %+v", scan.Rows)
	}
}

func TestWriteIsIdempotent(t *testing.T) {
	dir := seed(t)
	scan, err := Collect(t.Context(), []config.Agent{config.Claude, config.Codex, config.OpenCode})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []config.DestinationType{config.SQLite, config.DuckDB} {
		t.Run(string(kind), func(t *testing.T) {
			d := config.Destination{Name: string(kind), Type: kind, Path: filepath.Join(dir, string(kind)+".db")}
			for range 2 {
				if err := Write(t.Context(), d, scan.Rows); err != nil {
					t.Fatal(err)
				}
			}
			var out strings.Builder
			if err := report.Write(t.Context(), &out, []config.Destination{d}, nil); err != nil || !strings.Contains(out.String(), "opencode") {
				t.Fatalf("report: %v %s", err, out.String())
			}
			db, err := store.Open(t.Context(), kind, d.Path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var count, input int
			if err := db.QueryRow("SELECT count(*),sum(input_tokens) FROM history_events").Scan(&count, &input); err != nil || count != 6 || input != 41 {
				t.Fatalf("count=%d input=%d err=%v", count, input, err)
			}
		})
	}
}

func TestCollectSkipsAppleDouble(t *testing.T) {
	dir := seed(t)
	if err := os.WriteFile(filepath.Join(dir, "projects", "._private.jsonl"), []byte("\x00\x05\x16\x07\x00\x02\x00\x00Mac OS X"), 0o600); err != nil {
		t.Fatal(err)
	}
	scan, err := Collect(t.Context(), []config.Agent{config.Claude, config.Codex, config.OpenCode})
	if err != nil || len(scan.Rows) != 6 || scan.Malformed != 0 {
		t.Fatalf("rows=%d malformed=%d err=%v", len(scan.Rows), scan.Malformed, err)
	}
}

func TestNormalizeModel(t *testing.T) {
	if got := normalizeModel(`{"id":"deepseek-v4.1-flash-1214","providerID":"bailian-cli"}`); got != "deepseek-v4.1-flash-1214" {
		t.Fatalf("normalizeModel = %q", got)
	}
	if got := normalizeModel("gpt-6.3-astra"); got != "gpt-6.3-astra" {
		t.Fatalf("normalizeModel plain = %q", got)
	}
}

func TestRunRefusesMalformedHistory(t *testing.T) {
	dir := seed(t)
	if err := os.WriteFile(filepath.Join(dir, "projects", "bad.jsonl"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Import(t.Context(), config.Config{Agents: []config.Agent{config.Claude}}, t.TempDir(), "", time.Time{}, true, false, io.Discard); err == nil {
		t.Fatal("accepted malformed history")
	}
}
