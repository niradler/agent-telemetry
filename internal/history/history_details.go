package history

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/niradler/agent-telemetry/internal/config"
)

// One event can contain several tool blocks. Store observations separately
// so unnesting them never multiplies the token counters on the base event.
type observation struct {
	SkillBytes int64        `json:"skill_bytes"`
	Agent      config.Agent `json:"agent"`
	Session    string       `json:"session_key"`
	Event      string       `json:"event_id"`
	Ordinal    int          `json:"ordinal"`
	TS         int64        `json:"ts"`
	Kind       string       `json:"kind"`
	Label      string       `json:"label"`
	Input      uint64       `json:"request_input"`
	Window     uint64       `json:"context_limit"`
	Server     string       `json:"server"`
	Method     string       `json:"method"`
	Status     string       `json:"status"`
	Duration   int64        `json:"duration_ms"`
}

var (
	labelPattern = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,79}$")
	skillFile    = regexp.MustCompile("(?i)(?:^|/)skills/([a-z0-9_.:-]{1,80})/SKILL[.]md(?:$|[^a-z0-9_.])")
)

// Opt-in names are still private. Reject common credential formats even
// when they fit the character set for an identifier.
var credentialLabel = regexp.MustCompile("(?i)^(sk-|gh[pousr]_|github_pat_|xox[baprs]-|AKIA[A-Z0-9]{16}|eyJ[A-Za-z0-9_-]+[.])")

func safeLabel(label string) string {
	if !labelPattern.MatchString(label) || config.IsSecretKey(label) || credentialLabel.MatchString(label) {
		return "unclassified"
	}
	return label
}

func (s *Scan) observe(r Event, kind, label string) *observation {
	n := len(s.details)
	ordinal := 0
	if n > 0 && s.details[n-1].Event == r.ID {
		ordinal = s.details[n-1].Ordinal + 1
	}
	s.details = append(s.details, observation{Agent: r.Agent, Session: r.Session, Event: r.ID, Ordinal: ordinal, TS: r.TS, Kind: kind, Label: safeLabel(label)})
	return &s.details[n]
}

func (s *Scan) tool(r Event, name string, args json.RawMessage) {
	if name == "" {
		name = "unclassified"
	}
	s.observe(r, "tool", name)
	var values struct {
		Skill, Name, ID, FilePath, Path, Command, Cmd, Code string
		File                                                string `json:"file_path"`
	}
	if len(args) == 0 {
		return
	}
	if args[0] == '"' {
		var text string
		if json.Unmarshal(args, &text) != nil {
			return
		}
		args = []byte(text)
	}
	if json.Unmarshal(args, &values) != nil {
		return
	}
	shell := strings.ToLower(name)
	isShell := shell == "bash" || shell == "powershell" || shell == "shell"
	if isShell {
		if values.Command != "" {
			s.command(r, shell, values.Command)
		}
	}
	if strings.EqualFold(name, "skill") {
		for _, v := range []string{values.Skill, values.ID, values.Name} {
			if v != "" {
				s.observe(r, "skill", v)
				return
			}
		}
	}
	if !strings.EqualFold(name, "read") && !strings.EqualFold(name, "exec") && name != "exec_command" && !isShell {
		return
	}
	seen := map[string]bool{}
	for _, v := range []string{values.File, values.FilePath, values.Path, values.Command, values.Cmd, values.Code} {
		v = strings.ReplaceAll(v, "\\", "/")
		for _, m := range skillFile.FindAllStringSubmatch(v, 16) {
			if !seen[m[1]] {
				s.observe(r, "skill_file", m[1])
				seen[m[1]] = true
			}
		}
	}
}

func (s *Scan) claudeDetails(r Event, d lineFields, m messageFields) {
	if d.Subtype == "compact_boundary" {
		s.observe(r, "compaction", "boundary")
	}
	if r.Input+r.Cached+r.Written > 0 {
		s.observe(r, "request", "input").Input = r.Input + r.Cached + r.Written
	}
	if r.Tools == 0 && d.Type != "user" {
		return
	}
	var parts []struct {
		Type, Name, ID string
		Input          json.RawMessage
		ResultID       string `json:"tool_use_id"`
		Failed         bool   `json:"is_error"`
	}
	if json.Unmarshal(m.Content, &parts) != nil {
		return
	}
	for _, part := range parts {
		switch part.Type {
		case "tool_use":
			i := len(s.details)
			s.tool(r, part.Name, part.Input)
			if chunks := strings.SplitN(part.Name, "__", 3); len(chunks) == 3 && chunks[0] == "mcp" {
				s.mcp(r, chunks[1], chunks[2], part.Input)
			}
			if part.ID != "" {
				s.toolIndex[part.ID] = i
			}

		case "tool_result":
			s.toolResult(part.ResultID, part.Failed)
		}
	}
}

func (s *Scan) toolResult(id string, failed bool) {
	i, ok := s.toolIndex[id]
	if !ok {
		return
	}
	status := "completed"
	if failed {
		status = "failed"
	}
	s.details[i].Status = status
	if i+1 < len(s.details) {
		next := &s.details[i+1]
		if next.Event == s.details[i].Event && (next.Kind == "command" || next.Kind == "mcp") {
			next.Status = status
		}
	}
}

func (s *Scan) detailLine(r Event, d lineFields, m messageFields) {
	if r.Agent == config.Claude {
		s.claudeDetails(r, d, m)
		return
	}
	if r.Tools > 0 {
		name := m.Name
		if name == "" {
			name = m.Type
		}
		args := m.Arguments
		if len(args) == 0 && len(m.Input) > 0 {
			var code string
			if json.Unmarshal(m.Input, &code) == nil {
				args, _ = json.Marshal(map[string]string{"code": code})
			}
		}
		s.tool(r, name, args)
	}
	if d.Type == "event_msg" && m.Type == "item_completed" {
		s.commandEvent(r, m.Item)
		var item struct {
			Type, Server, Tool, Status string
			Arguments                  json.RawMessage
			Duration                   struct{ Secs, Nanos int64 }
		}
		if json.Unmarshal(m.Item, &item) == nil && item.Type == "McpToolCall" {
			o := s.mcp(r, item.Server, item.Tool, item.Arguments)
			if item.Status == "completed" || item.Status == "failed" {
				o.Status = item.Status
			}
			o.Duration = max(int64(0), item.Duration.Secs*1000+item.Duration.Nanos/1000000)
		}
	}
	if d.Type == "compacted" {
		s.observe(r, "compaction", "boundary")
	}
	if d.Type == "event_msg" && m.Type == "token_count" {
		var info struct {
			Last   usageFields `json:"last_token_usage"`
			Window uint64      `json:"model_context_window"`
		}
		if json.Unmarshal(m.Info, &info) == nil && info.Last.Input > 0 {
			sample := s.observe(r, "request", "input")
			sample.Input = info.Last.Input
			sample.Window = info.Window
		}
	}
}

func (s *Scan) mcp(r Event, server, method string, args json.RawMessage) *observation {
	label := method
	if method == "tool_invoke" {
		var wrapper struct{ Name string }
		if json.Unmarshal(args, &wrapper) == nil && wrapper.Name != "" {
			label = wrapper.Name
		}
	}
	if strings.HasPrefix(server, "orc_runtime_") {
		server = "orc_runtime"
	}
	o := s.observe(r, "mcp", label)
	o.Server = safeLabel(server)
	o.Method = safeLabel(method)
	return o
}

func (s *Scan) openCodeDetail(r Event, kind string, data []byte) error {
	if kind == "compaction" {
		s.observe(r, "compaction", "boundary")
		return nil
	}
	if kind != "tool" && kind != "assistant" {
		return nil
	}
	var part struct {
		Name, Tool string
		State      struct {
			Input  json.RawMessage
			Status string
			Time   struct{ Start, End int64 }
		}
		Time   struct{ Ran, Completed int64 }
		Tokens struct {
			Input uint64
			Cache struct{ Read, Write uint64 }
		}
	}
	if json.Unmarshal(data, &part) != nil {
		return fmt.Errorf("invalid OpenCode %s metadata", kind)
	}
	if kind == "assistant" {
		input := part.Tokens.Input + part.Tokens.Cache.Read + part.Tokens.Cache.Write
		if input > 0 {
			s.observe(r, "request", "input").Input = input
		}
		return nil
	}
	name := part.Name
	if name == "" {
		name = part.Tool
	}
	i := len(s.details)
	s.tool(r, name, part.State.Input)
	if part.State.Status == "completed" || part.State.Status == "error" {
		s.details[i].Status = part.State.Status
	}
	start, end := part.Time.Ran, part.Time.Completed
	if start == 0 {
		start, end = part.State.Time.Start, part.State.Time.End
	}
	if end >= start && start > 0 {
		s.details[i].Duration = end - start
	}
	if i+1 < len(s.details) && s.details[i+1].Kind == "command" {
		s.details[i+1].Status = s.details[i].Status
		s.details[i+1].Duration = s.details[i].Duration
	}
	return nil
}
