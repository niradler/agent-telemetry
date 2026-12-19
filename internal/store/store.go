package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	_ "github.com/duckdb/duckdb-go/v2"
	_ "modernc.org/sqlite"

	"github.com/niradler/agent-telemetry/internal/config"
)

func Open(ctx context.Context, kind config.DestinationType, path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create database folder: %w", err)
	}
	dsn := path
	switch kind {
	case config.SQLite:
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if err == nil {
			err = f.Close()
		} else if errors.Is(err, os.ErrExist) {
			err = nil
		}
		if err != nil {
			return nil, fmt.Errorf("create %s: %w", path, err)
		}
	case config.DuckDB:
		dsn += "?enable_external_access=false&threads=2&memory_limit=256MB"
	default:
		return nil, fmt.Errorf("%s is not a local database", kind)
	}
	db, err := sql.Open(string(kind), dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if kind == config.SQLite {
		if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;"); err != nil {
			db.Close()
			return nil, fmt.Errorf("configure %s: %w", path, err)
		}
	}
	return db, nil
}

func EnsureBatches(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS gateway_batches(id VARCHAR PRIMARY KEY, received BIGINT, agent VARCHAR, signal VARCHAR, records BIGINT, payload VARCHAR)"); err != nil {
		return fmt.Errorf("create gateway_batches: %w", err)
	}
	if _, err := db.ExecContext(ctx, views); err != nil {
		return fmt.Errorf("create gateway views: %w", err)
	}
	return nil
}

const views = `CREATE VIEW IF NOT EXISTS gateway_events AS
 SELECT b.id,b.agent,b.received,b.signal,
 coalesce(nullif(r.value ->> '$.eventName',''),(SELECT a.value ->> '$.value.stringValue' FROM json_each(r.value,'$.attributes') a WHERE (a.value ->> '$.key') IN ('event.name','event_name') LIMIT 1)) AS name,
 r.value AS details
 FROM gateway_batches b, json_each(b.payload,'$.resourceLogs') g,
 json_each(g.value,'$.scopeLogs') s,json_each(s.value,'$.logRecords') r WHERE b.signal='logs';
 CREATE VIEW IF NOT EXISTS gateway_spans AS
 SELECT b.id,b.agent,b.received,r.value ->> '$.name' AS name,
 r.value ->> '$.traceId' AS trace_id,
 (CAST(r.value ->> '$.endTimeUnixNano' AS BIGINT)-CAST(r.value ->> '$.startTimeUnixNano' AS BIGINT))/1000000.0 AS duration_ms,
 r.value AS details
 FROM gateway_batches b, json_each(b.payload,'$.resourceSpans') g,
 json_each(g.value,'$.scopeSpans') s,json_each(s.value,'$.spans') r WHERE b.signal='traces';
 CREATE VIEW IF NOT EXISTS gateway_samples AS
 SELECT b.id,b.agent,b.received,m.value ->> '$.name' AS name,
 kind.key AS aggregation,p.value ->> '$.timeUnixNano' AS time_ns,
 CAST(coalesce(p.value ->> '$.asInt',p.value ->> '$.asDouble') AS DOUBLE) AS sample,p.value AS details
 FROM gateway_batches b, json_each(b.payload,'$.resourceMetrics') g,
 json_each(g.value,'$.scopeMetrics') s,json_each(s.value,'$.metrics') m,
 json_each(m.value) kind,json_each(CASE WHEN kind.key IN ('sum','gauge','histogram','exponentialHistogram','summary') THEN kind.value ELSE '{}' END,'$.dataPoints') p
 WHERE b.signal='metrics';
 CREATE VIEW IF NOT EXISTS gateway_inference AS
 SELECT agent,received,name,duration_ms,trace_id FROM gateway_spans
 WHERE (agent='opencode' AND name='LLM.stream') OR (agent='claude' AND name='claude_code.llm_request');`
