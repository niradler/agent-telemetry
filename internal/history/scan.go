package history

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/niradler/agent-telemetry/internal/config"
)

type Event struct {
	Agent   config.Agent `json:"agent"`
	Session string       `json:"session_key"`
	ID      string       `json:"event_id"`
	TS      int64        `json:"ts"`
	Kind    string       `json:"kind"`
	Input   uint64       `json:"input_tokens"`
	Output  uint64       `json:"output_tokens"`
	Cached  uint64       `json:"cache_read"`
	Written uint64       `json:"cache_write"`
	Tools   int          `json:"tools"`
	Prompts int          `json:"prompts"`
	Model   string       `json:"-"`
	Branch  string       `json:"-"`
	Cost    float64      `json:"-"`
}
type Scan struct {
	extended  bool
	details   []observation
	toolIndex map[string]int
	Rows      []Event
	Malformed int
	usage     map[string]bool
}

func opaque(values ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(values, "\x00")))
	return hex.EncodeToString(sum[:16])
}

type usageFields struct {
	Input   uint64 `json:"input_tokens"`
	Output  uint64 `json:"output_tokens"`
	Cached  uint64 `json:"cached_input_tokens"`
	Read    uint64 `json:"cache_read_input_tokens"`
	Written uint64 `json:"cache_write_input_tokens"`
	Created uint64 `json:"cache_creation_input_tokens"`
}
type lineFields struct {
	Cwd, Subtype                                        string
	Type, Timestamp, SessionID, RequestID, PromptSource string
	GitBranch                                           string
	TotalCostUSD                                        float64
	IsSidechain                                         bool
	Message                                             json.RawMessage
	Payload                                             json.RawMessage
}
type messageFields struct {
	Cwd, Name, Model       string
	Arguments, Input, Info json.RawMessage
	ID, Role, Type         string
	SessionID              string `json:"session_id"`
	ResponseID             string `json:"response_id"`
	Content                json.RawMessage
	Usage                  *usageFields
	Item                   json.RawMessage
	Git                    struct{ Branch string }
}

func (s *Scan) parse(file string, agent config.Agent) error {
	f, err := os.Open(file)
	if err != nil {
		return fmt.Errorf("open history file: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat history file: %w", err)
	}
	scanner := bufio.NewScanner(io.LimitReader(f, info.Size()))
	scanner.Buffer(make([]byte, 64<<10), 64<<20)
	start := len(s.Rows)
	detailStart := len(s.details)
	project := ""
	if s.extended {
		s.toolIndex = map[string]int{}
	}
	sid := ""
	var first, last int64
	base := filepath.Base(file)
	for n := 1; scanner.Scan(); n++ {
		var d lineFields
		if json.Unmarshal(scanner.Bytes(), &d) != nil {
			s.Malformed++
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, d.Timestamp); err == nil {
			last = t.Unix()
			if first == 0 {
				first = last
			}
		}
		r := Event{Agent: agent, TS: last, Kind: "other", ID: opaque(base, strconv.Itoa(n))}
		read := codexLine
		if agent == config.Claude {
			read = claudeLine
		}
		m, mid, session, err := read(d, &r)
		if sid == "" {
			sid = session
		}
		if err != nil {
			s.Malformed++
			continue
		}
		if !s.extended || !safeRef(r.Branch) {
			r.Branch = ""
		}
		r.Model = modelLabel(r.Model)
		s.countUsage(agent, m.Usage, mid, &r)
		if r.Tools > 0 {
			r.Kind = "tool"
		} else if r.Prompts > 0 {
			r.Kind = "user"
		}
		if s.extended {
			s.detailLine(r, d, m)
			if project == "" {
				project = projectName(agent, d, m)
			}
		}
		s.Rows = append(s.Rows, r)
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read %s: %w", base, err)
	}
	if sid == "" {
		sid = strings.TrimSuffix(base, ".jsonl")
	}
	if first == 0 {
		first = info.ModTime().Unix()
	}
	key := opaque(string(agent), sid)
	s.finishDetails(agent, key, project, first, detailStart)
	for i := start; i < len(s.Rows); i++ {
		s.Rows[i].Session = key
		if s.Rows[i].TS == 0 {
			s.Rows[i].TS = first
		}
	}
	return nil
}

var codexToolTypes = []string{"function_call", "custom_tool_call", "web_search_call", "local_shell_call"}

func claudeLine(d lineFields, r *Event) (messageFields, string, string, error) {
	var m messageFields
	if len(d.Message) > 0 && d.Message[0] == '{' {
		if err := json.Unmarshal(d.Message, &m); err != nil {
			return m, "", d.SessionID, fmt.Errorf("claude message: %w", err)
		}
	}
	mid := m.ID
	if mid == "" {
		mid = d.RequestID
	}
	var parts []struct{ Type string }
	if len(m.Content) > 0 && m.Content[0] == '[' {
		if err := json.Unmarshal(m.Content, &parts); err != nil {
			return m, "", d.SessionID, fmt.Errorf("claude content: %w", err)
		}
	}
	result := false
	for _, p := range parts {
		switch p.Type {
		case "tool_use":
			r.Tools++
		case "tool_result":
			result = true
		}
	}
	if d.Type == "user" && m.Role == "user" && !result && !d.IsSidechain && d.PromptSource != "system" {
		r.Prompts = 1
	}
	r.Model = m.Model
	r.Branch = d.GitBranch
	if d.Type == "cost-state" {
		r.Kind = "cost"
		r.Cost = d.TotalCostUSD
	}
	return m, mid, d.SessionID, nil
}

func codexLine(d lineFields, r *Event) (messageFields, string, string, error) {
	var m messageFields
	if len(d.Payload) > 0 && d.Payload[0] == '{' {
		if err := json.Unmarshal(d.Payload, &m); err != nil {
			return m, "", "", fmt.Errorf("codex payload: %w", err)
		}
	}
	session := ""
	if d.Type == "session_meta" {
		session = m.ID
		if session == "" {
			session = m.SessionID
		}
	}
	r.Model = m.Model
	if m.Git.Branch != "" {
		r.Branch = m.Git.Branch
	}
	if d.Type == "response_item" && slices.Contains(codexToolTypes, m.Type) {
		r.Tools = 1
	}
	if d.Type == "event_msg" && m.Type == "item_completed" {
		var item struct{ Type string }
		if json.Unmarshal(m.Item, &item) == nil && item.Type == "UserMessage" {
			r.Prompts = 1
		}
	}
	if d.Type != "token_usage_record" {
		m.Usage = nil
	}
	return m, m.ResponseID, session, nil
}

func (s *Scan) countUsage(agent config.Agent, u *usageFields, mid string, r *Event) {
	if u == nil {
		return
	}
	if mid != "" {
		if s.usage[string(agent)+mid] {
			return
		}
		s.usage[string(agent)+mid] = true
	}
	r.Kind = "usage"
	r.Input = u.Input
	r.Output = u.Output
	if agent == config.Codex {
		r.Input -= min(r.Input, u.Cached)
		r.Cached = u.Cached
		r.Written = u.Written
		return
	}
	r.Cached = u.Read
	r.Written = u.Created
}

func (s *Scan) openCode(ctx context.Context, path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	uri := url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return fmt.Errorf("open OpenCode database: %w", err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("read OpenCode database: %w", err)
	}
	defer tx.Rollback()
	seen := map[string]bool{}
	for _, version := range []string{"session_v2", "session"} {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", version).Scan(&exists); err != nil {
			return fmt.Errorf("inspect OpenCode schema: %w", err)
		}
		if exists == 0 {
			continue
		}
		active, err := s.openCodeSessions(ctx, tx, version, seen)
		if err != nil {
			return err
		}
		if err := s.openCodeMessages(ctx, tx, version, active); err != nil {
			return err
		}
	}
	return nil
}

func (s *Scan) openCodeSessions(ctx context.Context, tx *sql.Tx, table string, seen map[string]bool) (map[string]bool, error) {
	directory, model, cost := "''", "''", "0"
	if s.extended && hasColumn(ctx, tx, table, "directory") {
		directory = "coalesce(directory,'')"
	}
	if s.extended && hasColumn(ctx, tx, table, "model") {
		model = "coalesce(model,'')"
	}
	if s.extended && hasColumn(ctx, tx, table, "cost") {
		cost = "CAST(coalesce(cost,0) AS REAL)"
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,time_created,coalesce(tokens_input,0),coalesce(tokens_output,0),coalesce(tokens_cache_read,0),coalesce(tokens_cache_write,0),"+directory+","+model+","+cost+" FROM "+table)
	if err != nil {
		return nil, fmt.Errorf("read OpenCode sessions: %w", err)
	}
	defer rows.Close()
	active := map[string]bool{}
	for rows.Next() {
		var id, dir string
		r := Event{Agent: config.OpenCode, Kind: "session"}
		if err := rows.Scan(&id, &r.TS, &r.Input, &r.Output, &r.Cached, &r.Written, &dir, &r.Model, &r.Cost); err != nil {
			return nil, fmt.Errorf("read OpenCode session: %w", err)
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		active[id] = true
		r.Model = modelLabel(normalizeModel(r.Model))
		r.TS /= 1000
		r.Session = opaque("opencode", id)
		r.ID = opaque(id, "session")
		if name := folder(dir); name != "" {
			s.observe(r, "project", name)
		}
		s.Rows = append(s.Rows, r)
	}
	return active, rows.Err()
}

func safeRef(v string) bool {
	if len(v) > 255 {
		return false
	}
	for part := range strings.SplitSeq(v, "/") {
		if part == "" || safeLabel(part) != part {
			return false
		}
	}
	return true
}

func modelLabel(v string) string {
	if safeRef(v) {
		return v
	}
	return ""
}

func normalizeModel(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "{") {
		var m struct{ ID, Model, Name string }
		if json.Unmarshal([]byte(value), &m) == nil {
			for _, candidate := range []string{m.ID, m.Model, m.Name} {
				if candidate != "" {
					return candidate
				}
			}
		}
	}
	return value
}

func hasColumn(ctx context.Context, tx *sql.Tx, table, column string) bool {
	var count int
	return tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info(?) WHERE name=?", table, column).Scan(&count) == nil && count > 0
}

func (s *Scan) openCodeMessages(ctx context.Context, tx *sql.Tx, table string, active map[string]bool) error {
	msg, part := "NULL", "NULL"
	if s.extended {
		if table == "session" || hasColumn(ctx, tx, "session_message", "data") {
			msg = "data"
		}
		if table == "session" || hasColumn(ctx, tx, "session_part", "data") {
			part = "data"
		}
	}
	query := "SELECT session_id,id,time_created,type," + msg + " FROM session_message UNION ALL SELECT session_id,message_id||':'||ordinal,time_created,'tool'," + part + " FROM session_part WHERE type='tool'"
	if table == "session" {
		query = "SELECT session_id,id,time_created,json_extract(data,'$.role')," + msg + " FROM message UNION ALL SELECT session_id,id,time_created,'tool'," + part + " FROM part WHERE json_extract(data,'$.type')='tool'"
	}
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("read OpenCode messages: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var sid, id, kind string
		var data []byte
		r := Event{Agent: config.OpenCode, Kind: "other"}
		if err := rows.Scan(&sid, &id, &r.TS, &kind, &data); err != nil {
			return fmt.Errorf("read OpenCode message: %w", err)
		}
		if !active[sid] {
			continue
		}
		r.Session = opaque("opencode", sid)
		r.ID = opaque(id)
		r.TS /= 1000
		if len(data) > 0 {
			if err := s.openCodeDetail(r, kind, data); err != nil {
				return err
			}
		}
		switch kind {
		case "tool":
			r.Tools = 1
			r.Kind = "tool"
		case "user":
			r.Prompts = 1
			r.Kind = "user"
		}
		s.Rows = append(s.Rows, r)
	}
	return rows.Err()
}

func Collect(ctx context.Context, agents []config.Agent) (Scan, error) {
	return collect(ctx, agents, false)
}

func collect(ctx context.Context, agents []config.Agent, details bool) (Scan, error) {
	s := Scan{extended: details, usage: map[string]bool{}}
	home, err := os.UserHomeDir()
	if err != nil {
		return s, fmt.Errorf("find home folder: %w", err)
	}
	root := func(env, defaultPath string) string {
		if v := os.Getenv(env); v != "" {
			return v
		}
		return filepath.Join(home, defaultPath)
	}
	for _, a := range agents {
		if a == config.OpenCode {
			err = s.openCode(ctx, filepath.Join(root("XDG_DATA_HOME", ".local/share"), "opencode", "opencode.db"))
			if err != nil {
				return s, err
			}
			continue
		}
		dirs := []string{filepath.Join(root("CLAUDE_CONFIG_DIR", ".claude"), "projects")}
		if a == config.Codex {
			base := root("CODEX_HOME", ".codex")
			dirs = []string{filepath.Join(base, "sessions"), filepath.Join(base, "archived_sessions")}
		}
		for _, dir := range dirs {
			if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
				continue
			}
			err = filepath.WalkDir(dir, func(p string, item fs.DirEntry, err error) error {
				if err != nil {
					return fmt.Errorf("walk %s: %w", dir, err)
				}
				if item.Type().IsRegular() && strings.HasSuffix(item.Name(), ".jsonl") && !strings.HasPrefix(item.Name(), "._") {
					return s.parse(p, a)
				}
				return nil
			})
			if err != nil {
				return s, err
			}
		}
	}
	if details {
		s.skillSizes(home)
	}
	return s, nil
}

func projectName(agent config.Agent, d lineFields, m messageFields) string {
	if agent == config.Claude {
		return folder(d.Cwd)
	}
	if d.Type == "session_meta" || d.Type == "turn_context" {
		return folder(m.Cwd)
	}
	return ""
}

func (s *Scan) finishDetails(agent config.Agent, key, project string, first int64, detailStart int) {
	if project != "" {
		s.observe(Event{Agent: agent, ID: opaque(key, "project"), TS: first}, "project", project)
	}
	for i := detailStart; i < len(s.details); i++ {
		s.details[i].Session = key
		if s.details[i].TS == 0 {
			s.details[i].TS = first
		}
	}
}
