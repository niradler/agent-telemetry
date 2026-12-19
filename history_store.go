package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

const historyDDL = `CREATE TABLE IF NOT EXISTS history_events(
 agent VARCHAR,session_key VARCHAR,event_id VARCHAR,ts BIGINT,kind VARCHAR,
 input_tokens BIGINT,output_tokens BIGINT,cache_read BIGINT,cache_write BIGINT,
 tools INTEGER,prompts INTEGER, PRIMARY KEY(agent,session_key,event_id))`

func writeHistory(d Destination, data []historyEvent) error {
	if d.Type == "clickhouse" {
		for batch := range slices.Chunk(data, 20000) {
			var body bytes.Buffer
			body.WriteString("INSERT INTO agents.history_events FORMAT JSONEachRow\n")
			enc := json.NewEncoder(&body)
			for _, r := range batch {
				if e := enc.Encode(r); e != nil {
					return e
				}
			}
			req, e := http.NewRequest("POST", d.Endpoint, &body)
			if e != nil {
				return e
			}
			req.Header.Set("X-ClickHouse-User", d.User)
			req.Header.Set("X-ClickHouse-Key", os.Getenv(d.PasswordEnv))
			resp, e := client.Do(req)
			if e != nil {
				return errors.New("history transfer failed")
			}
			b, e := io.ReadAll(io.LimitReader(resp.Body, 1024))
			resp.Body.Close()
			if e != nil || resp.StatusCode != 200 || len(bytes.TrimSpace(b)) > 0 {
				return fmt.Errorf("history insert refused (%d), check schema and grants", resp.StatusCode)
			}
		}
		return nil
	}
	db, e := database(d.Type, d.Path)
	if e != nil {
		return e
	}
	defer db.Close()
	if _, e = db.Exec(historyDDL); e != nil {
		return e
	}
	tx, e := db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	for batch := range slices.Chunk(data, 1000) {
		if d.Type == "duckdb" {
			payload, e := json.Marshal(batch)
			if e != nil {
				return e
			}
			_, e = tx.Exec(`INSERT OR REPLACE INTO history_events SELECT unnest(from_json(?, '[{"agent":"VARCHAR","session_key":"VARCHAR","event_id":"VARCHAR","ts":"BIGINT","kind":"VARCHAR","input_tokens":"BIGINT","output_tokens":"BIGINT","cache_read":"BIGINT","cache_write":"BIGINT","tools":"INTEGER","prompts":"INTEGER"}]'), recursive:=true)`, string(payload))
			if e != nil {
				return e
			}
			continue
		}
		args := make([]any, 0, 11*len(batch))
		for _, r := range batch {
			args = append(args, r.Agent, r.Session, r.ID, r.TS, r.Kind, r.Input, r.Output, r.Cached, r.Written, r.Tools, r.Prompts)
		}
		_, e = tx.Exec("INSERT OR REPLACE INTO history_events VALUES "+strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?,?,?,?),", len(batch)), ","), args...)
		if e != nil {
			return e
		}
	}
	return tx.Commit()
}

func history(c Config, targets string, dry bool) error {
	names := strings.Split(targets, ",")
	var dest []Destination
	for _, d := range c.Destinations {
		if !slices.Contains(names, d.Name) {
			continue
		}
		if d.Type == "otlp" || d.Events != nil || d.Signals != nil || c.Events != nil {
			return errors.New("history requires dedicated database routes without live event or signal filters")
		}
		dest = append(dest, d)
	}
	if (!dry || targets != "") && len(dest) != len(names) {
		return errors.New("select database names with --to local,analytics")
	}
	start := time.Now()
	s, e := scanHistory(c.Agents)
	if e != nil {
		return e
	}
	fmt.Printf("Scan: %d records, %d malformed, %s\n", len(s.rows), s.malformed, time.Since(start))
	for _, a := range c.Agents {
		keys := map[string]bool{}
		count := 0
		for _, r := range s.rows {
			if r.Agent == a {
				keys[r.Session] = true
				count++
			}
		}
		fmt.Printf("%s: %d sessions, %d records\n", a, len(keys), count)
	}
	if s.malformed > 0 {
		return errors.New("malformed history, no writes made")
	}
	if dry {
		return nil
	}
	for _, d := range dest {
		data := s.rows
		if d.Agents != nil {
			data = nil
			for _, r := range s.rows {
				if matches(d.Agents, r.Agent) {
					data = append(data, r)
				}
			}
		}
		if len(data) == 0 {
			continue
		}
		start = time.Now()
		if e = writeHistory(d, data); e != nil {
			return fmt.Errorf("%s: %w", d.Name, e)
		}
		fmt.Printf("%s: %d records in %s\n", d.Name, len(data), time.Since(start))
	}
	return nil
}
