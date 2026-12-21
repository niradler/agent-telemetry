package store

import (
	"path/filepath"
	"testing"

	"github.com/niradler/agent-telemetry/internal/config"
)

func TestUpgradeAndRetention(t *testing.T) {
	for _, kind := range []config.DestinationType{config.SQLite, config.DuckDB} {
		t.Run(string(kind), func(t *testing.T) {
			ctx := t.Context()
			db, err := Open(ctx, kind, filepath.Join(t.TempDir(), "legacy.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec("CREATE TABLE gateway_batches(id VARCHAR PRIMARY KEY,received BIGINT,agent VARCHAR,signal VARCHAR,records BIGINT,payload VARCHAR)"); err != nil {
				t.Fatal(err)
			}
			const payload = `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":"first","observedTimeUnixNano":"123","attributes":[{"key":"model","value":{"stringValue":"test"}}]},{"eventName":"second"}]}]}]}`
			if _, err := db.Exec("INSERT INTO gateway_batches VALUES ('old',1,'claude','logs',2,?)", payload); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := EnsureBatches(ctx, db); err != nil {
					t.Fatal(err)
				}
			}
			var n int
			if err := db.QueryRow("SELECT count(*) FROM gateway_events").Scan(&n); err != nil || n != 2 {
				t.Fatalf("events=%d err=%v", n, err)
			}
			if err := db.QueryRow("SELECT count(*) FROM gateway_logs WHERE ts_ns=123 AND model='test'").Scan(&n); err != nil || n != 1 {
				t.Fatalf("metadata=%d err=%v", n, err)
			}
			if err := InsertBatch(ctx, db, Batch{ID: "invalid", Signal: config.Logs, Payload: "{"}); err == nil {
				t.Fatal("accepted malformed batch")
			}
			if err := DeleteBefore(ctx, db, 2); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow("SELECT (SELECT count(*) FROM gateway_logs)+(SELECT count(*) FROM gateway_batches)").Scan(&n); err != nil || n != 0 {
				t.Fatalf("retained=%d err=%v", n, err)
			}
		})
	}
}

func TestCodexEventName(t *testing.T) {
	const payload = `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":"event tools.rs:123","attributes":[{"key":"event.name","value":{"stringValue":"codex.tool_result"}}]}]}]}]}`
	rows, err := ParseLogRows("batch", config.Codex, 1, payload)
	if err != nil || len(rows) != 1 || rows[0].Name != "codex.tool_result" {
		t.Fatalf("semantic name: %v %v", rows, err)
	}
}
