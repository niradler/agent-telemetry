package history

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/niradler/agent-telemetry/internal/clickhouse"
	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/store"
)

const (
	clickHouseChunk = 20000
	localChunk      = 1000
)

const ddl = `CREATE TABLE IF NOT EXISTS history_events(
 agent VARCHAR,session_key VARCHAR,event_id VARCHAR,ts BIGINT,kind VARCHAR,
 input_tokens BIGINT,output_tokens BIGINT,cache_read BIGINT,cache_write BIGINT,
 tools INTEGER,prompts INTEGER, PRIMARY KEY(agent,session_key,event_id))`

const duckDBInsert = `INSERT OR REPLACE INTO history_events SELECT unnest(from_json(?, '[{"agent":"VARCHAR","session_key":"VARCHAR","event_id":"VARCHAR","ts":"BIGINT","kind":"VARCHAR","input_tokens":"BIGINT","output_tokens":"BIGINT","cache_read":"BIGINT","cache_write":"BIGINT","tools":"INTEGER","prompts":"INTEGER"}]'), recursive:=true)`

func Write(ctx context.Context, d config.Destination, rows []Event) error {
	return write(ctx, d, rows, nil)
}

func write(ctx context.Context, d config.Destination, rows []Event, details []observation) error {
	if d.Type == config.ClickHouse {
		if err := writeClickHouse(ctx, d, "agents.history_events", rows); err != nil {
			return err
		}
		return writeClickHouse(ctx, d, "agents.history_observations", details)
	}
	db, err := store.Open(ctx, d.Type, d.Path)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("create history_events: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin history transaction: %w", err)
	}
	defer tx.Rollback()
	for batch := range slices.Chunk(rows, localChunk) {
		if d.Type == config.DuckDB {
			payload, err := json.Marshal(batch)
			if err != nil {
				return fmt.Errorf("encode history rows: %w", err)
			}
			if _, err := tx.ExecContext(ctx, duckDBInsert, string(payload)); err != nil {
				return fmt.Errorf("insert history rows: %w", err)
			}
			continue
		}
		args := make([]any, 0, 11*len(batch))
		for _, r := range batch {
			args = append(args, r.Agent, r.Session, r.ID, r.TS, r.Kind, r.Input, r.Output, r.Cached, r.Written, r.Tools, r.Prompts)
		}
		placeholders := strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?,?,?,?),", len(batch)), ",")
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO history_events VALUES "+placeholders, args...); err != nil {
			return fmt.Errorf("insert history rows: %w", err)
		}
	}
	if len(details) > 0 {
		if err := writeDetails(ctx, tx, d.Type, details); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit history rows: %w", err)
	}
	return nil
}

func writeClickHouse[T any](ctx context.Context, d config.Destination, table string, rows []T) error {
	target := clickhouse.Target{Endpoint: d.Endpoint, User: d.User, Password: d.Credential()}
	for batch := range slices.Chunk(rows, clickHouseChunk) {
		var body bytes.Buffer
		enc := json.NewEncoder(&body)
		for _, r := range batch {
			if err := enc.Encode(r); err != nil {
				return fmt.Errorf("encode history row: %w", err)
			}
		}
		if err := target.InsertJSONRows(ctx, table, body.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

func selectRoutes(cfg config.Config, targets string) (dests, otel []config.Destination, err error) {
	names := strings.Split(targets, ",")
	found := map[string]bool{}
	for _, d := range cfg.Destinations {
		if !slices.Contains(names, d.Name) {
			continue
		}
		found[d.Name] = true
		if d.Type == config.OTLP {
			if !config.Matches(d.Signals, config.Logs) {
				return nil, nil, fmt.Errorf("%s: OTel history needs a route that accepts logs", d.Name)
			}
			otel = append(otel, d)
			continue
		}
		if d.Events != nil || d.Signals != nil || cfg.Events != nil {
			return nil, nil, errors.New("history requires dedicated database routes without live event or signal filters")
		}
		dests = append(dests, d)
		if d.Type == config.SQLite || d.Type == config.DuckDB {
			otel = append(otel, d)
		}
	}
	for _, name := range names {
		if name != "" && !found[name] {
			return nil, nil, fmt.Errorf("unknown route %q", name)
		}
	}
	return dests, otel, nil
}

func validateImportTargets(dests, otel []config.Destination, targets string, dry bool) error {
	unique := map[string]bool{}
	for _, d := range append(append([]config.Destination{}, dests...), otel...) {
		unique[d.Name] = true
	}
	if (!dry || targets != "") && (len(unique) == 0 || len(unique) != len(strings.Split(targets, ","))) {
		return errors.New("select route names with --to local,analytics")
	}
	return nil
}

func Import(ctx context.Context, cfg config.Config, dir, targets string, before time.Time, dry, details bool, w io.Writer) error {
	dests, otel, err := selectRoutes(cfg, targets)
	if err != nil {
		return err
	}
	if err := validateImportTargets(dests, otel, targets, dry); err != nil {
		return err
	}
	started := time.Now()
	scan, err := collect(ctx, cfg.Agents, details)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "Scan: %d records, %d malformed, %s\n", len(scan.Rows), scan.Malformed, time.Since(started))
	for _, a := range cfg.Agents {
		sessions := map[string]bool{}
		count := 0
		for _, r := range scan.Rows {
			if r.Agent == a {
				sessions[r.Session] = true
				count++
			}
		}
		fmt.Fprintf(w, "%s: %d sessions, %d records\n", a, len(sessions), count)
	}
	if scan.Malformed > 0 {
		return errors.New("malformed history, no writes made")
	}
	if details {
		fmt.Fprintf(w, "Observations: %d (includes project and tool labels)\n", len(scan.details))
	}
	if len(otel) > 0 {
		if err := exportOTel(ctx, cfg, dir, scan, otel, before, dry, w); err != nil {
			return err
		}
	}
	if dry {
		return nil
	}
	for _, d := range dests {
		rows := scan.Rows
		obs := scan.details
		if d.Agents != nil {
			rows = nil
			obs = nil
			for _, o := range scan.details {
				if config.Matches(d.Agents, o.Agent) {
					obs = append(obs, o)
				}
			}
			for _, r := range scan.Rows {
				if config.Matches(d.Agents, r.Agent) {
					rows = append(rows, r)
				}
			}
		}
		if len(rows) == 0 {
			continue
		}
		started = time.Now()
		if err := write(ctx, d, rows, obs); err != nil {
			return fmt.Errorf("%s: %w", d.Name, err)
		}
		fmt.Fprintf(w, "%s: %d records in %s\n", d.Name, len(rows), time.Since(started))
	}
	return nil
}

func writeDetails(ctx context.Context, tx *sql.Tx, engine config.DestinationType, data []observation) error {
	if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS history_observations(agent VARCHAR,session_key VARCHAR,event_id VARCHAR,ordinal INTEGER,ts BIGINT,kind VARCHAR,label VARCHAR,request_input BIGINT,context_limit BIGINT,server VARCHAR,method VARCHAR,status VARCHAR,duration_ms BIGINT,skill_bytes BIGINT,PRIMARY KEY(agent,session_key,event_id,ordinal))"); err != nil {
		return fmt.Errorf("create history_observations: %w", err)
	}
	for batch := range slices.Chunk(data, localChunk) {
		payload, e := json.Marshal(batch)
		if e != nil {
			return fmt.Errorf("write history observations: %w", e)
		}
		query := `INSERT OR REPLACE INTO history_observations SELECT value->>'agent',value->>'session_key',value->>'event_id',value->>'ordinal',value->>'ts',value->>'kind',value->>'label',value->>'request_input',value->>'context_limit',value->>'server',value->>'method',value->>'status',value->>'duration_ms',value->>'skill_bytes' FROM json_each(?)`
		if engine == config.DuckDB {
			query = `INSERT OR REPLACE INTO history_observations SELECT unnest(from_json(?, '[{"agent":"VARCHAR","session_key":"VARCHAR","event_id":"VARCHAR","ordinal":"INTEGER","ts":"BIGINT","kind":"VARCHAR","label":"VARCHAR","request_input":"BIGINT","context_limit":"BIGINT","server":"VARCHAR","method":"VARCHAR","status":"VARCHAR","duration_ms":"BIGINT","skill_bytes":"BIGINT"}]'), recursive:=true)`
		}
		if _, e = tx.ExecContext(ctx, query, string(payload)); e != nil {
			return fmt.Errorf("write history observations: %w", e)
		}
	}
	return nil
}
