package history

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/pipeline"
	"github.com/niradler/agent-telemetry/internal/sink"
	"github.com/niradler/agent-telemetry/internal/state"
)

const otelChunk = 100

type otelRecord struct {
	agent   config.Agent
	session string
	ts      int64
	name    string
	attrs   []any
}

type sessionMeta struct {
	model, branch, project string
}

func str(key, value string) any {
	return map[string]any{"key": key, "value": map[string]any{"stringValue": value}}
}

func num(key string, value uint64) any {
	return map[string]any{"key": key, "value": map[string]any{"intValue": strconv.FormatUint(value, 10)}}
}

func intNum(key string, value int64) any {
	return map[string]any{"key": key, "value": map[string]any{"intValue": strconv.FormatInt(value, 10)}}
}

func floatNum(key string, value float64) any {
	return map[string]any{"key": key, "value": map[string]any{"doubleValue": value}}
}

func sessionKey(agent config.Agent) string {
	if agent == config.Codex {
		return "conversation.id"
	}
	return "session.id"
}

func eventKey(agent config.Agent, session, id string) string {
	return string(agent) + "\x00" + session + "\x00" + id
}

type eventBuilder struct {
	metas          map[string]*sessionMeta
	requestContext map[string]observation
	rowEvents      map[string]bool
	out            []otelRecord
}

func (b *eventBuilder) meta(agent config.Agent, session string) *sessionMeta {
	key := string(agent) + "\x00" + session
	m := b.metas[key]
	if m == nil {
		m = &sessionMeta{}
		b.metas[key] = m
	}
	return m
}

func (b *eventBuilder) add(agent config.Agent, session string, ts int64, name string, attrs ...any) {
	m := b.meta(agent, session)
	base := []any{str(sessionKey(agent), session), str("telemetry.source", "history")}
	if m.model != "" {
		base = append(base, str("model", m.model))
	}
	if m.branch != "" {
		base = append(base, str("vcs.ref.head.name", m.branch))
	}
	if m.project != "" {
		base = append(base, str("project.name", m.project))
	}
	base = append(base, attrs...)
	b.out = append(b.out, otelRecord{agent, session, ts, name, base})
}

func (b *eventBuilder) withRequest(agent config.Agent, session, id string, attrs []any) []any {
	key := eventKey(agent, session, id)
	b.rowEvents[key] = true
	if o, ok := b.requestContext[key]; ok {
		if o.Input > 0 {
			attrs = append(attrs, num("request.input", o.Input))
		}
		if o.Window > 0 {
			attrs = append(attrs, num("context_window_size", o.Window))
		}
	}
	return attrs
}

func (b *eventBuilder) groupDetails(details []observation) (map[string][]observation, []string) {
	grouped := map[string][]observation{}
	var order []string
	for _, o := range details {
		if o.Kind == "project" {
			if m := b.meta(o.Agent, o.Session); m.project == "" {
				m.project = o.Label
			}
			continue
		}
		key := eventKey(o.Agent, o.Session, o.Event)
		if _, ok := grouped[key]; !ok {
			order = append(order, key)
		}
		grouped[key] = append(grouped[key], o)
		if o.Kind == "request" {
			b.requestContext[key] = o
		}
	}
	return grouped, order
}

func (b *eventBuilder) addRows(rows []Event) {
	// Claude cost-state is a cumulative snapshot per session.
	lastCost := map[string]int{}
	for i, r := range rows {
		if j, ok := lastCost[r.Session]; r.Agent == config.Claude && r.Cost > 0 && (!ok || r.TS >= rows[j].TS) {
			lastCost[r.Session] = i
		}
	}
	for i, r := range rows {
		if r.Agent == config.Claude && lastCost[r.Session] != i {
			r.Cost = 0
		}
		m := b.meta(r.Agent, r.Session)
		if r.Model != "" {
			m.model = r.Model
		}
		if r.Branch != "" {
			m.branch = r.Branch
		}
		switch r.Agent {
		case config.Claude:
			if r.Prompts > 0 {
				b.add(r.Agent, r.Session, r.TS, "user_prompt", str("event.id", r.ID), str("event.kind", r.Kind))
			}
			if r.Input+r.Output+r.Cached+r.Written > 0 {
				attrs := b.withRequest(r.Agent, r.Session, r.ID, []any{
					str("event.id", r.ID),
					num("input_tokens", r.Input),
					num("output_tokens", r.Output),
					num("cache_read_tokens", r.Cached),
					num("cache_creation_tokens", r.Written),
				})
				b.add(r.Agent, r.Session, r.TS, "api_request", attrs...)
			}
			if r.Cost > 0 {
				b.add(r.Agent, r.Session, r.TS, "session_cost", str("event.id", r.ID), floatNum("cost_usd", r.Cost))
			}
		case config.Codex:
			if r.Prompts > 0 {
				b.add(r.Agent, r.Session, r.TS, "codex.user_prompt", str("event.id", r.ID), str("event.kind", r.Kind))
			}
			if r.Input+r.Output+r.Cached > 0 {
				attrs := b.withRequest(r.Agent, r.Session, r.ID, []any{
					str("event.id", r.ID),
					str("event.kind", "response.completed"),
					num("input_token_count", r.Input+r.Cached),
					num("output_token_count", r.Output),
					num("cached_token_count", r.Cached),
				})
				b.add(r.Agent, r.Session, r.TS, "codex.sse_event", attrs...)
			}
			if r.Cost > 0 {
				b.add(r.Agent, r.Session, r.TS, "session_cost", str("event.id", r.ID), floatNum("cost_usd", r.Cost))
			}
		case config.OpenCode:
			if r.Prompts > 0 {
				b.add(r.Agent, r.Session, r.TS, "user_prompt", str("event.id", r.ID), str("event.kind", r.Kind))
			}
			if r.Input+r.Output+r.Cached+r.Written > 0 {
				attrs := b.withRequest(r.Agent, r.Session, r.ID, []any{
					str("event.id", r.ID),
					num("input_tokens", r.Input),
					num("output_tokens", r.Output),
					num("cache_read_tokens", r.Cached),
					num("cache_creation_tokens", r.Written),
				})
				b.add(r.Agent, r.Session, r.TS, "session_usage", attrs...)
			}
			if r.Cost > 0 {
				b.add(r.Agent, r.Session, r.TS, "session_cost", str("event.id", r.ID), floatNum("cost_usd", r.Cost))
			}
		}
	}
}

func detailSuccess(status string) string {
	if status == "completed" || status == "ok" {
		return "true"
	}
	return "false"
}

func (b *eventBuilder) addToolDetails(agent config.Agent, session string, ts int64, eventID string, tools, mcp, commands []observation) {
	if len(tools) == 0 && len(mcp) == 0 && len(commands) == 0 {
		return
	}
	name := "tool_result"
	if agent == config.Codex {
		name = "codex.tool_result"
		// Codex emits separate execution observations for a response item.
		// They carry outcomes, not another invocation.
		if len(tools) == 0 {
			name = "codex.command_execution"
			if len(mcp) > 0 {
				name = "codex.mcp_tool_call"
			}
		}
	}
	status, duration := "", int64(0)
	attrs := []any{str("event.id", eventID)}
	switch {
	case len(mcp) > 0:
		o := mcp[0]
		if o.Server != "" {
			attrs = append(attrs, str("mcp_server.name", o.Server))
		}
		if o.Label != "" {
			attrs = append(attrs, str("mcp_tool.name", o.Label))
		}
		// Keep identifiers only in the canonical fields so route redaction
		// cannot be bypassed through a duplicate tool name.
		attrs = append(attrs, str("tool_name", "mcp_tool"))
		status, duration = o.Status, o.Duration
	case len(tools) > 0:
		label := tools[0].Label
		if rest, ok := strings.CutPrefix(label, "mcp__"); ok {
			if server, method, found := strings.Cut(rest, "__"); found {
				attrs = append(attrs, str("mcp_server.name", safeLabel(server)), str("mcp_tool.name", safeLabel(method)))
			}
			label = "mcp_tool"
		}
		attrs = append(attrs, str("tool_name", label))
		status, duration = tools[0].Status, tools[0].Duration
	default:
		o := commands[0]
		attrs = append(attrs, str("tool_name", o.Method))
		status, duration = o.Status, o.Duration
	}
	for _, o := range commands {
		attrs = append(attrs, str("command.class", o.Label), str("shell.name", o.Method))
		if status == "" {
			status = o.Status
		}
		if o.Duration > duration {
			duration = o.Duration
		}
	}
	if status != "" {
		attrs = append(attrs, str("success", detailSuccess(status)), str("status", status))
	}
	if duration > 0 {
		attrs = append(attrs, intNum("duration_ms", duration))
	}
	b.add(agent, session, ts, name, attrs...)
}

func (b *eventBuilder) addDetailRecords(key string, obs []observation) {
	if len(obs) == 0 {
		return
	}
	agent, session, ts := obs[0].Agent, obs[0].Session, obs[0].TS
	var tools, mcp, commands, skills, skillFiles, compactions, requests []observation
	for _, o := range obs {
		switch o.Kind {
		case "tool":
			// Claude can issue multiple tool calls in one assistant message.
			if len(tools) > 0 {
				b.addToolDetails(agent, session, ts, obs[0].Event, tools, mcp, commands)
				tools, mcp, commands = nil, nil, nil
			}
			tools = append(tools, o)
		case "mcp":
			mcp = append(mcp, o)
		case "command":
			commands = append(commands, o)
		case "skill":
			skills = append(skills, o)
		case "skill_file":
			skillFiles = append(skillFiles, o)
		case "compaction":
			compactions = append(compactions, o)
		case "request":
			requests = append(requests, o)
		}
	}
	b.addToolDetails(agent, session, ts, obs[0].Event, tools, mcp, commands)
	for _, o := range skills {
		attrs := []any{str("event.id", o.Event), str("skill.name", o.Label)}
		if o.SkillBytes > 0 {
			attrs = append(attrs, intNum("skill.bytes", o.SkillBytes))
		}
		if o.Status != "" {
			attrs = append(attrs, str("success", detailSuccess(o.Status)))
		}
		if o.Duration > 0 {
			attrs = append(attrs, intNum("duration_ms", o.Duration))
		}
		b.add(agent, session, o.TS, "skill_activated", attrs...)
	}
	for _, o := range skillFiles {
		attrs := []any{str("event.id", o.Event), str("skill.name", o.Label), str("skill.file", "true")}
		if o.SkillBytes > 0 {
			attrs = append(attrs, intNum("skill.bytes", o.SkillBytes))
		}
		b.add(agent, session, o.TS, "skill_file_referenced", attrs...)
	}
	for _, o := range compactions {
		b.add(agent, session, o.TS, "compaction", str("event.id", o.Event))
	}
	if len(requests) > 0 && !b.rowEvents[key] {
		for _, o := range requests {
			attrs := []any{str("event.id", o.Event)}
			if o.Input > 0 {
				attrs = append(attrs, num("request.input", o.Input))
			}
			if o.Window > 0 {
				attrs = append(attrs, num("context_window_size", o.Window))
			}
			b.add(agent, session, o.TS, "context_window", attrs...)
		}
	}
}

func eventRecords(scan Scan) []otelRecord {
	b := &eventBuilder{
		metas:          map[string]*sessionMeta{},
		requestContext: map[string]observation{},
		rowEvents:      map[string]bool{},
	}
	for _, r := range scan.Rows {
		m := b.meta(r.Agent, r.Session)
		if m.model == "" && r.Model != "" {
			m.model = r.Model
		}
		if m.branch == "" && r.Branch != "" {
			m.branch = r.Branch
		}
	}
	grouped, order := b.groupDetails(scan.details)
	b.addRows(scan.Rows)
	for _, key := range order {
		b.addDetailRecords(key, grouped[key])
	}
	sort.SliceStable(b.out, func(i, j int) bool {
		if b.out[i].ts != b.out[j].ts {
			return b.out[i].ts < b.out[j].ts
		}
		if b.out[i].agent != b.out[j].agent {
			return b.out[i].agent < b.out[j].agent
		}
		if b.out[i].session != b.out[j].session {
			return b.out[i].session < b.out[j].session
		}
		return b.out[i].name < b.out[j].name
	})
	return b.out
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
		if since[a] != 0 {
			fmt.Fprintf(w, "%s: OTel backfill covers sessions that ended before %s\n", a, time.Unix(since[a], 0).UTC().Format(time.RFC3339))
		}
	}
	for _, d := range dests {
		if err := exportDestination(ctx, cfg, dir, d, records, ends, since, sent, dry, w); err != nil {
			return err
		}
	}
	return nil
}

func exportDestination(ctx context.Context, cfg config.Config, dir string, d config.Destination, records []otelRecord, ends map[string]int64, since map[config.Agent]int64, sent map[string][]string, dry bool, w io.Writer) error {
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
	var s sink.Sink
	if !dry {
		opened, err := sink.Open(ctx, d)
		if err != nil {
			return fmt.Errorf("%s: %w", d.Name, err)
		}
		s = opened
	}
	total := 0
	for _, a := range cfg.Agents {
		group := groups[a]
		for i := 0; i < len(group); i += otelChunk {
			chunk := group[i:min(i+otelChunk, len(group))]
			n, err := sendOTel(ctx, cfg, d, s, a, chunk)
			if err != nil {
				if s != nil {
					s.Close()
				}
				return fmt.Errorf("%s: %w", d.Name, err)
			}
			total += n
		}
	}
	if s != nil {
		if err := s.Close(); err != nil {
			return fmt.Errorf("%s: %w", d.Name, err)
		}
	}
	fmt.Fprintf(w, "%s: %d OTel events from %d sessions\n", d.Name, total, len(sessions))
	if dry {
		return nil
	}
	for session := range sessions {
		sent[d.Name] = append(sent[d.Name], session)
	}
	data, err := json.Marshal(sent)
	if err != nil {
		return err
	}
	return state.WriteFile(state.HistorySentPath(dir), data)
}

func sendOTel(ctx context.Context, cfg config.Config, d config.Destination, s sink.Sink, agent config.Agent, chunk []otelRecord) (int, error) {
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
	if err != nil || n == 0 || s == nil {
		return n, err
	}
	id := opaque(d.Name, string(agent), string(body))
	return n, s.Send(ctx, sink.Batch{ID: id, Received: time.Now().Unix(), Agent: agent, Signal: config.Logs, Records: n, Payload: string(body)})
}
