package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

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

type Batch struct {
	ID       string
	Received int64
	Agent    config.Agent
	Signal   config.Signal
	Records  int
	Payload  string
}

const logsDDL = `CREATE TABLE IF NOT EXISTS gateway_logs(
 record_key VARCHAR, batch_id VARCHAR, agent VARCHAR, received BIGINT,
 name VARCHAR, ts_ns BIGINT, session_id VARCHAR, model VARCHAR, event_source VARCHAR,
 input_tokens VARCHAR, output_tokens VARCHAR, cache_read_tokens VARCHAR, cache_creation_tokens VARCHAR,
 input_token_count VARCHAR, output_token_count VARCHAR, cached_token_count VARCHAR,
 cost_usd VARCHAR, duration_ms VARCHAR, tool_name VARCHAR, mcp_server VARCHAR, mcp_tool VARCHAR,
 skill_name VARCHAR, success VARCHAR, event_kind VARCHAR, project VARCHAR, branch VARCHAR,
 command_class VARCHAR, context_window_size VARCHAR, skill_bytes VARCHAR, attributes VARCHAR, details VARCHAR)`

const logInsertPrefix = `INSERT INTO gateway_logs VALUES `

const logInsertRow = `(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

func EnsureBatches(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS gateway_batches(id VARCHAR PRIMARY KEY, received BIGINT, agent VARCHAR, signal VARCHAR, records BIGINT, payload VARCHAR)"); err != nil {
		return fmt.Errorf("create gateway_batches: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var existing int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='gateway_logs'").Scan(&existing); err != nil {
		return fmt.Errorf("inspect gateway_logs: %w", err)
	}
	if _, err := tx.ExecContext(ctx, logsDDL); err != nil {
		return fmt.Errorf("create gateway_logs: %w", err)
	}
	if existing == 0 {
		if err := migrateLogs(ctx, tx); err != nil {
			return fmt.Errorf("backfill gateway_logs: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, views); err != nil {
		return fmt.Errorf("create gateway views: %w", err)
	}
	return tx.Commit()
}

// Older databases exposed logs through a JSON view. Rebuild from retained
// filtered batches once, atomically with the new view. Bound memory to one batch.
func migrateLogs(ctx context.Context, tx *sql.Tx) error {
	var last string
	for {
		var b Batch
		err := tx.QueryRowContext(ctx, "SELECT id,agent,received,payload FROM gateway_batches WHERE signal='logs' AND id>? ORDER BY id LIMIT 1", last).Scan(&b.ID, &b.Agent, &b.Received, &b.Payload)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := flatten(ctx, tx, b); err != nil {
			return err
		}
		last = b.ID
	}
}

func flatten(ctx context.Context, tx *sql.Tx, b Batch) error {
	rows, err := ParseLogRows(b.ID, b.Agent, b.Received, b.Payload)
	if err != nil {
		return fmt.Errorf("flatten logs: %w", err)
	}
	return insertLogRows(ctx, tx, rows)
}

func InsertBatch(ctx context.Context, db *sql.DB, b Batch) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM gateway_batches WHERE id=?", b.ID).Scan(&exists); err != nil {
		return fmt.Errorf("look up batch: %w", err)
	}
	if exists > 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO gateway_batches VALUES(?,?,?,?,?,?)", b.ID, b.Received, b.Agent, b.Signal, b.Records, b.Payload); err != nil {
		return fmt.Errorf("store batch: %w", err)
	}
	if b.Signal == config.Logs {
		if err := flatten(ctx, tx, b); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit batch: %w", err)
	}
	return nil
}

func DeleteBefore(ctx context.Context, db *sql.DB, cutoff int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM gateway_logs WHERE received < ?", cutoff); err != nil {
		return fmt.Errorf("sweep expired logs: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM gateway_batches WHERE received < ?", cutoff); err != nil {
		return fmt.Errorf("sweep expired batches: %w", err)
	}
	return tx.Commit()
}

type LogRow struct {
	RecordKey, BatchID, Agent         string
	Received, TSNs                    int64
	Name, SessionID, Model            string
	EventSource, InputTokens          string
	OutputTokens, CacheReadTokens     string
	CacheCreationTokens               string
	InputTokenCount, OutputTokenCount string
	CachedTokenCount, CostUSD         string
	DurationMS, ToolName              string
	MCPServer, MCPTool, SkillName     string
	Success, EventKind, Project       string
	Branch, CommandClass              string
	ContextWindowSize, SkillBytes     string
	Attributes, Details               string
}

func (r LogRow) values() []any {
	return []any{
		r.RecordKey, r.BatchID, r.Agent, r.Received,
		r.Name, r.TSNs, r.SessionID, r.Model, r.EventSource,
		r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheCreationTokens,
		r.InputTokenCount, r.OutputTokenCount, r.CachedTokenCount,
		r.CostUSD, r.DurationMS, r.ToolName, r.MCPServer, r.MCPTool,
		r.SkillName, r.Success, r.EventKind, r.Project, r.Branch,
		r.CommandClass, r.ContextWindowSize, r.SkillBytes, r.Attributes, r.Details,
	}
}

type otelLogAttribute struct {
	Key   string                     `json:"key"`
	Value map[string]json.RawMessage `json:"value"`
}

func attrValue(a otelLogAttribute) string {
	for _, kind := range []string{"stringValue", "intValue", "doubleValue", "boolValue"} {
		raw, ok := a.Value[kind]
		if !ok {
			continue
		}
		raw = bytes.TrimSpace(raw)
		if kind == "stringValue" {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				return s
			}
			return ""
		}
		if len(raw) > 0 && raw[0] == '"' {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				return s
			}
		}
		return string(raw)
	}
	return ""
}

func pickAttr(attrs []otelLogAttribute, keys ...string) string {
	for _, a := range attrs {
		for _, key := range keys {
			if a.Key == key {
				if v := attrValue(a); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

func parseTS(raw json.RawMessage) int64 {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return 0
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			n, _ := strconv.ParseInt(s, 10, 64)
			return n
		}
	}
	if n, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		return n
	}
	f, _ := strconv.ParseFloat(string(raw), 64)
	return int64(f)
}

func ParseLogRows(batchID string, agent config.Agent, received int64, payload string) ([]LogRow, error) {
	var root struct {
		ResourceLogs []struct {
			ScopeLogs []struct {
				LogRecords []json.RawMessage `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal([]byte(payload), &root); err != nil {
		return nil, err
	}
	var rows []LogRow
	for gi, g := range root.ResourceLogs {
		for si, s := range g.ScopeLogs {
			for ri, raw := range s.LogRecords {
				var rec struct {
					Observed     json.RawMessage `json:"observedTimeUnixNano"`
					TimeUnixNano json.RawMessage `json:"timeUnixNano"`
					EventName    string          `json:"eventName"`
					Attributes   json.RawMessage `json:"attributes"`
				}
				if err := json.Unmarshal(raw, &rec); err != nil {
					return nil, err
				}
				var attrs []otelLogAttribute
				if len(rec.Attributes) > 0 && !bytes.Equal(bytes.TrimSpace(rec.Attributes), []byte("null")) {
					if err := json.Unmarshal(rec.Attributes, &attrs); err != nil {
						return nil, err
					}
				}
				attrJSON := "[]"
				if len(attrs) > 0 {
					attrJSON = string(rec.Attributes)
				}
				name := rec.EventName
				// Codex may put a Rust source location in the OTLP record name.
				// The semantic event name is carried by the filtered attributes.
				if name == "" || (agent == config.Codex && strings.HasPrefix(name, "event ")) {
					if semantic := pickAttr(attrs, "event.name", "event_name"); semantic != "" {
						name = semantic
					}
				}
				ts := parseTS(rec.TimeUnixNano)
				if ts == 0 {
					ts = parseTS(rec.Observed)
				}
				rows = append(rows, LogRow{
					RecordKey:           fmt.Sprintf("%s:%d:%d:%d", batchID, gi, si, ri),
					BatchID:             batchID,
					Agent:               string(agent),
					Received:            received,
					Name:                name,
					TSNs:                ts,
					SessionID:           pickAttr(attrs, "session.id", "conversation.id", "session_id", "gen_ai.conversation.id"),
					Model:               pickAttr(attrs, "model", "gen_ai.request.model", "gen_ai.response.model"),
					EventSource:         pickAttr(attrs, "telemetry.source"),
					InputTokens:         pickAttr(attrs, "input_tokens"),
					OutputTokens:        pickAttr(attrs, "output_tokens"),
					CacheReadTokens:     pickAttr(attrs, "cache_read_tokens"),
					CacheCreationTokens: pickAttr(attrs, "cache_creation_tokens"),
					InputTokenCount:     pickAttr(attrs, "input_token_count"),
					OutputTokenCount:    pickAttr(attrs, "output_token_count"),
					CachedTokenCount:    pickAttr(attrs, "cached_token_count"),
					CostUSD:             pickAttr(attrs, "cost_usd"),
					DurationMS:          pickAttr(attrs, "duration_ms"),
					ToolName:            pickAttr(attrs, "tool_name"),
					MCPServer:           pickAttr(attrs, "mcp_server.name", "mcp_server"),
					MCPTool:             pickAttr(attrs, "mcp_tool.name"),
					SkillName:           pickAttr(attrs, "skill.name"),
					Success:             pickAttr(attrs, "success"),
					EventKind:           pickAttr(attrs, "event.kind"),
					Project:             pickAttr(attrs, "project.name"),
					Branch:              pickAttr(attrs, "vcs.ref.head.name"),
					CommandClass:        pickAttr(attrs, "command.class"),
					ContextWindowSize:   pickAttr(attrs, "context_window_size"),
					SkillBytes:          pickAttr(attrs, "skill.bytes"),
					Attributes:          attrJSON,
					Details:             string(raw),
				})
			}
		}
	}
	return rows, nil
}

func insertLogRows(ctx context.Context, tx *sql.Tx, rows []LogRow) error {
	const chunkSize = 100
	for start := 0; start < len(rows); start += chunkSize {
		end := min(start+chunkSize, len(rows))
		chunk := rows[start:end]
		var query strings.Builder
		query.WriteString(logInsertPrefix)
		args := make([]any, 0, len(chunk)*31)
		for i, row := range chunk {
			if i > 0 {
				query.WriteString(",")
			}
			query.WriteString(logInsertRow)
			args = append(args, row.values()...)
		}
		if _, err := tx.ExecContext(ctx, query.String(), args...); err != nil {
			return fmt.Errorf("insert logs: %w", err)
		}
	}
	return nil
}

const views = `
DROP VIEW IF EXISTS gateway_inference;
DROP VIEW IF EXISTS gateway_events;
DROP VIEW IF EXISTS gateway_spans;
DROP VIEW IF EXISTS gateway_samples;
CREATE VIEW gateway_events AS
 SELECT batch_id AS id,agent,received,'logs' AS signal,record_key,name,details FROM gateway_logs;
 CREATE VIEW gateway_spans AS
 SELECT b.id,b.agent,b.received,r.value ->> '$.name' AS name,
 r.value ->> '$.traceId' AS trace_id,
 (CAST(r.value ->> '$.endTimeUnixNano' AS BIGINT)-CAST(r.value ->> '$.startTimeUnixNano' AS BIGINT))/1000000.0 AS duration_ms,
 r.value AS details
 FROM gateway_batches b, json_each(b.payload,'$.resourceSpans') g,
 json_each(g.value,'$.scopeSpans') s,json_each(s.value,'$.spans') r WHERE b.signal='traces';
 CREATE VIEW gateway_samples AS
 SELECT b.id,b.agent,b.received,m.value ->> '$.name' AS name,
 kind.key AS aggregation,p.value ->> '$.timeUnixNano' AS time_ns,
 CAST(coalesce(p.value ->> '$.asInt',p.value ->> '$.asDouble') AS DOUBLE) AS sample,p.value AS details
 FROM gateway_batches b, json_each(b.payload,'$.resourceMetrics') g,
 json_each(g.value,'$.scopeMetrics') s,json_each(s.value,'$.metrics') m,
 json_each(m.value) kind,json_each(CASE WHEN kind.key IN ('sum','gauge','histogram','exponentialHistogram','summary') THEN kind.value ELSE '{}' END,'$.dataPoints') p
 WHERE b.signal='metrics';
 CREATE VIEW gateway_inference AS
 SELECT agent,received,name,duration_ms,trace_id FROM gateway_spans
 WHERE (agent='opencode' AND name='LLM.stream') OR (agent='claude' AND name='claude_code.llm_request');`
