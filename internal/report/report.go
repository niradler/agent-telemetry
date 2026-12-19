package report

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/store"
)

type Live map[string]*sql.DB

func Write(ctx context.Context, w io.Writer, dests []config.Destination, live Live) error {
	for _, d := range dests {
		if !d.Type.Local() {
			continue
		}
		if err := writeDestination(ctx, w, d, live); err != nil {
			return fmt.Errorf("%s: %w", d.Name, err)
		}
	}
	return nil
}

func writeDestination(ctx context.Context, w io.Writer, d config.Destination, live Live) error {
	if _, err := os.Stat(d.Path); err != nil {
		return fmt.Errorf("database not found: %w", err)
	}
	db := live[d.Name]
	if db == nil {
		opened, err := store.Open(ctx, d.Type, d.Path)
		if err != nil {
			return err
		}
		defer opened.Close()
		db = opened
	}
	var hasHistory, hasLive int
	if err := db.QueryRowContext(ctx, "SELECT count(CASE WHEN name='history_events' THEN 1 END),count(CASE WHEN name='gateway_batches' THEN 1 END) FROM sqlite_master").Scan(&hasHistory, &hasLive); err != nil {
		return fmt.Errorf("list tables: %w", err)
	}
	if hasHistory > 0 {
		if err := writeHistory(ctx, w, d.Name, db); err != nil {
			return err
		}
	}
	if hasLive == 0 {
		return nil
	}
	if err := writeBatches(ctx, w, d.Name, db); err != nil {
		return err
	}
	if live != nil {
		return writeInference(ctx, w, db)
	}
	return nil
}

func writeHistory(ctx context.Context, w io.Writer, name string, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT agent,count(distinct session_key),sum(prompts),sum(tools),sum(input_tokens),sum(output_tokens),sum(cache_read) FROM history_events GROUP BY agent ORDER BY agent")
	if err != nil {
		return fmt.Errorf("query history: %w", err)
	}
	defer rows.Close()
	fmt.Fprintln(w, name, " · history")
	fmt.Fprintln(w, "  AGENT     SESSIONS  USER RECORDS    TOOLS        INPUT       OUTPUT     CACHE READ")
	for rows.Next() {
		var agent string
		var sessions, prompts, tools, input, output, cache int64
		if err := rows.Scan(&agent, &sessions, &prompts, &tools, &input, &output, &cache); err != nil {
			return fmt.Errorf("read history row: %w", err)
		}
		fmt.Fprintf(w, "  %-9s %8d %13d %8d %12d %12d %14d\n", agent, sessions, prompts, tools, input, output, cache)
	}
	return rows.Err()
}

func writeBatches(ctx context.Context, w io.Writer, name string, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT agent,signal,count(*),sum(records),max(received) FROM gateway_batches GROUP BY agent,signal ORDER BY agent,signal")
	if err != nil {
		return fmt.Errorf("query batches: %w", err)
	}
	defer rows.Close()
	fmt.Fprintln(w, name, "  AGENT  SIGNAL  BATCHES  RECORDS  LAST (UTC)")
	for rows.Next() {
		var agent, signal string
		var batches, records, last int64
		if err := rows.Scan(&agent, &signal, &batches, &records, &last); err != nil {
			return fmt.Errorf("read batch row: %w", err)
		}
		fmt.Fprintf(w, "  %-8s %-8s %7d %8d  %s\n", agent, signal, batches, records, time.Unix(last, 0).UTC().Format(time.RFC3339))
	}
	return rows.Err()
}

func writeInference(ctx context.Context, w io.Writer, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT agent,count(*),avg(duration_ms) FROM gateway_inference WHERE duration_ms IS NOT NULL GROUP BY agent ORDER BY agent")
	if err != nil {
		return fmt.Errorf("query inference: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var agent string
		var spans int
		var mean float64
		if err := rows.Scan(&agent, &spans, &mean); err != nil {
			return fmt.Errorf("read inference row: %w", err)
		}
		fmt.Fprintf(w, "  %s  derived model spans: %d  mean duration %.1f ms\n", agent, spans, mean)
	}
	return rows.Err()
}
