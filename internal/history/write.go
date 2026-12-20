package history

import (
	"bytes"
	"context"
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
	if d.Type == config.ClickHouse {
		return writeClickHouse(ctx, d, rows)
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
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit history rows: %w", err)
	}
	return nil
}

func writeClickHouse(ctx context.Context, d config.Destination, rows []Event) error {
	target := clickhouse.Target{Endpoint: d.Endpoint, User: d.User, Password: d.Credential()}
	for batch := range slices.Chunk(rows, clickHouseChunk) {
		var body bytes.Buffer
		enc := json.NewEncoder(&body)
		for _, r := range batch {
			if err := enc.Encode(r); err != nil {
				return fmt.Errorf("encode history row: %w", err)
			}
		}
		if err := target.InsertJSONRows(ctx, "agents.history_events", body.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

func Run(ctx context.Context, cfg config.Config, targets string, dry bool, w io.Writer) error {
	names := strings.Split(targets, ",")
	var dests []config.Destination
	for _, d := range cfg.Destinations {
		if !slices.Contains(names, d.Name) {
			continue
		}
		if d.Type == config.OTLP || d.Events != nil || d.Signals != nil || cfg.Events != nil {
			return errors.New("history requires dedicated database routes without live event or signal filters")
		}
		dests = append(dests, d)
	}
	if (!dry || targets != "") && len(dests) != len(names) {
		return errors.New("select database names with --to local,analytics")
	}
	started := time.Now()
	scan, err := Collect(ctx, cfg.Agents)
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
	if dry {
		return nil
	}
	for _, d := range dests {
		rows := scan.Rows
		if d.Agents != nil {
			rows = nil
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
		if err := Write(ctx, d, rows); err != nil {
			return fmt.Errorf("%s: %w", d.Name, err)
		}
		fmt.Fprintf(w, "%s: %d records in %s\n", d.Name, len(rows), time.Since(started))
	}
	return nil
}
