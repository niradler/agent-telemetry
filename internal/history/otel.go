package history

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/pipeline"
	"github.com/niradler/agent-telemetry/internal/sink"
	"github.com/niradler/agent-telemetry/internal/state"
)

const otelChunk = 1000

type otelRecord struct {
	agent   config.Agent
	session string
	ts      int64
	name    string
	attrs   []any
}

func str(key, value string) any {
	return map[string]any{"key": key, "value": map[string]any{"stringValue": value}}
}

func num(key string, value uint64) any {
	return map[string]any{"key": key, "value": map[string]any{"intValue": strconv.FormatUint(value, 10)}}
}

func sessionKey(agent config.Agent) string {
	if agent == config.Codex {
		return "conversation.id"
	}
	return "session.id"
}

func eventRecords(scan Scan) []otelRecord {
	var out []otelRecord
	add := func(agent config.Agent, session string, ts int64, name string, attrs ...any) {
		attrs = append(attrs, str(sessionKey(agent), session), str("telemetry.source", "history"))
		out = append(out, otelRecord{agent, session, ts, name, attrs})
	}
	for _, r := range scan.Rows {
		switch r.Agent {
		case config.Claude:
			if r.Prompts > 0 {
				add(r.Agent, r.Session, r.TS, "user_prompt")
			}
			if r.Input+r.Output+r.Cached+r.Written > 0 {
				add(r.Agent, r.Session, r.TS, "api_request", num("input_tokens", r.Input), num("output_tokens", r.Output),
					num("cache_read_tokens", r.Cached), num("cache_creation_tokens", r.Written))
			}
		case config.Codex:
			if r.Prompts > 0 {
				add(r.Agent, r.Session, r.TS, "codex.user_prompt")
			}
			if r.Input+r.Output+r.Cached > 0 {
				add(r.Agent, r.Session, r.TS, "codex.sse_event", str("event.kind", "response.completed"),
					num("input_token_count", r.Input+r.Cached), num("output_token_count", r.Output), num("cached_token_count", r.Cached))
			}
		default:
		}
	}
	for i, o := range scan.details {
		if o.Agent == config.OpenCode {
			continue
		}
		result := func(attrs ...any) {
			if o.Status != "" {
				attrs = append(attrs, str("success", strconv.FormatBool(o.Status != "failed")))
			}
			if o.Duration > 0 {
				attrs = append(attrs, map[string]any{"key": "duration_ms", "value": map[string]any{"intValue": strconv.FormatInt(o.Duration, 10)}})
			}
			name := "tool_result"
			if o.Agent == config.Codex {
				name = "codex.tool_result"
			}
			add(o.Agent, o.Session, o.TS, name, attrs...)
		}
		switch o.Kind {
		case "tool":
			if i+1 < len(scan.details) && scan.details[i+1].Kind == "mcp" && scan.details[i+1].Event == o.Event {
				continue
			}
			result(str("tool_name", o.Label))
		case "mcp":
			if o.Agent == config.Codex {
				result(str("tool_name", o.Method), str("mcp_server", o.Server))
			} else {
				result(str("tool_name", "mcp_tool"), str("mcp_server.name", o.Server), str("mcp_tool.name", o.Label))
			}
		case "skill":
			if o.Agent == config.Claude {
				add(o.Agent, o.Session, o.TS, "skill_activated", str("skill.name", o.Label))
			}
		case "compaction":
			if o.Agent == config.Claude {
				add(o.Agent, o.Session, o.TS, "compaction")
			}
		}
	}
	return out
}

func readJSON[T any](path string, into *T) error {
	data, err := state.ReadOptional(path)
	if err != nil || data == nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}

func exportOTel(ctx context.Context, cfg config.Config, dir string, scan Scan, dests []config.Destination, before time.Time, dry bool, w io.Writer) error {
	since := map[config.Agent]int64{}
	if !before.IsZero() {
		for _, a := range cfg.Agents {
			since[a] = before.Unix()
		}
	} else if err := readJSON(state.LiveSincePath(dir), &since); err != nil {
		return err
	}
	sent := map[string][]string{}
	if err := readJSON(state.HistorySentPath(dir), &sent); err != nil {
		return err
	}
	ends := map[string]int64{}
	records := eventRecords(scan)
	for _, r := range records {
		ends[r.session] = max(ends[r.session], r.ts)
	}
	for _, a := range cfg.Agents {
		if a == config.OpenCode {
			fmt.Fprintln(w, "opencode: no OTel event mapping, history stays in the session tables")
		} else if since[a] != 0 {
			fmt.Fprintf(w, "%s: OTel backfill covers sessions that ended before %s\n", a, time.Unix(since[a], 0).UTC().Format(time.RFC3339))
		}
	}
	for _, d := range dests {
		done := map[string]bool{}
		for _, s := range sent[d.Name] {
			done[s] = true
		}
		sessions := map[string]bool{}
		groups := map[config.Agent][]otelRecord{}
		for _, r := range records {
			cut := since[r.agent]
			if done[r.session] || !config.Matches(d.Agents, r.agent) || (cut != 0 && ends[r.session] >= cut) {
				continue
			}
			sessions[r.session] = true
			groups[r.agent] = append(groups[r.agent], r)
		}
		total := 0
		for _, a := range cfg.Agents {
			for chunk := range slices.Chunk(groups[a], otelChunk) {
				n, err := sendOTel(ctx, cfg, d, a, chunk, dry)
				if err != nil {
					return fmt.Errorf("%s: %w", d.Name, err)
				}
				total += n
			}
		}
		fmt.Fprintf(w, "%s: %d OTel events from %d sessions\n", d.Name, total, len(sessions))
		if dry {
			continue
		}
		for s := range sessions {
			sent[d.Name] = append(sent[d.Name], s)
		}
		data, err := json.Marshal(sent)
		if err != nil {
			return err
		}
		if err := state.WriteFile(state.HistorySentPath(dir), data); err != nil {
			return err
		}
	}
	return nil
}

func sendOTel(ctx context.Context, cfg config.Config, d config.Destination, agent config.Agent, chunk []otelRecord, dry bool) (int, error) {
	logs := make([]any, 0, len(chunk))
	for _, r := range chunk {
		ts := strconv.FormatInt(r.ts*1_000_000_000, 10)
		attrs := append([]any{str("event.name", r.name)}, r.attrs...)
		logs = append(logs, map[string]any{"timeUnixNano": ts, "observedTimeUnixNano": ts, "eventName": r.name, "attributes": attrs})
	}
	raw, err := json.Marshal(map[string]any{"resourceLogs": []any{map[string]any{"scopeLogs": []any{map[string]any{"logRecords": logs}}}}})
	if err != nil {
		return 0, err
	}
	body, n, err := pipeline.Process(cfg, raw, agent, config.Logs, d)
	if err != nil || n == 0 || dry {
		return n, err
	}
	s, err := sink.Open(ctx, d)
	if err != nil {
		return 0, err
	}
	defer s.Close()
	return n, s.Send(ctx, sink.Batch{ID: rand.Text(), Received: time.Now().Unix(), Agent: agent, Signal: config.Logs, Records: n, Payload: string(body)})
}
