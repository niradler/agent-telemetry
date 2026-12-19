package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHistory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	for folder, data := range map[string]string{
		"projects": `{"sessionId":"private","message":{"id":"mid","content":[{"type":"tool_use","input":"private"}],"usage":{"input_tokens":7,"output_tokens":3}}}
{"sessionId":"private","message":{"id":"mid","usage":{"input_tokens":7,"output_tokens":3}}}`,
		"archived_sessions": `{"type":"session_meta","payload":{"id":"private"}}
{"type":"session_meta","payload":{"id":"parent"}}
{"type":"token_usage_record","payload":{"response_id":"r1","usage":{"input_tokens":29,"cached_input_tokens":5,"output_tokens":2}}}`,
	} {
		path := filepath.Join(dir, folder, "private.jsonl")
		if err := privateWrite(path, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	db, err := database("sqlite", filepath.Join(dir, "opencode", "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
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
	db.Close()
	scan, e := scanHistory([]string{"claude", "codex", "opencode"})
	if e != nil || len(scan.rows) != 6 || scan.malformed != 0 {
		t.Fatal(e, len(scan.rows))
	}
	data, _ := json.Marshal(scan.rows)
	if bytes.Contains(data, []byte("private")) || scan.rows[4].Session != opaque("codex", "private") || scan.rows[1].Input != 0 || scan.rows[4].Input != 24 {
		t.Fatal("history privacy or counting")
	}
	for _, kind := range []string{"sqlite", "duckdb"} {
		d := Destination{Type: kind, Path: filepath.Join(dir, kind+".db")}
		for range 2 {
			if e := writeHistory(d, scan.rows); e != nil {
				t.Fatal(e)
			}
		}
		var out strings.Builder
		if e = report(Config{Destinations: []Destination{d}}, nil, &out); e != nil || !strings.Contains(out.String(), "opencode") {
			t.Fatal(e)
		}
		db, e := database(kind, d.Path)
		if e != nil {
			t.Fatal(e)
		}
		var count, total int
		if e = db.QueryRow("SELECT count(*),sum(input_tokens) FROM history_events").Scan(&count, &total); e != nil || count != 6 || total != 41 {
			t.Fatal(e, count, total)
		}
		db.Close()
	}
	if e = os.WriteFile(filepath.Join(dir, "projects", "._private.jsonl"), []byte("\x00\x05\x16\x07\x00\x02\x00\x00Mac OS X"), 0600); e != nil {
		t.Fatal(e)
	}
	if scan, e = scanHistory([]string{"claude", "codex", "opencode"}); e != nil || len(scan.rows) != 6 || scan.malformed != 0 {
		t.Fatal("AppleDouble sidecar scanned", e, len(scan.rows), scan.malformed)
	}
	if e = os.WriteFile(filepath.Join(dir, "projects", "bad.jsonl"), []byte("{"), 0600); e != nil {
		t.Fatal(e)
	}
	if history(Config{Agents: []string{"claude"}}, "", true) == nil {
		t.Fatal("accepted malformed history")
	}
}
