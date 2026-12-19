package main

import (
	"bufio"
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
	"strings"
	"time"
)

// History deliberately has no free-form field. Only synthetic labels, opaque
// identifiers, timestamps and numeric counters can cross this boundary.
type historyEvent struct {
	Agent   string `json:"agent"`
	Session string `json:"session_key"`
	ID      string `json:"event_id"`
	TS      int64  `json:"ts"`
	Kind    string `json:"kind"`
	Input   uint64 `json:"input_tokens"`
	Output  uint64 `json:"output_tokens"`
	Cached  uint64 `json:"cache_read"`
	Written uint64 `json:"cache_write"`
	Tools   int    `json:"tools"`
	Prompts int    `json:"prompts"`
}
type historyScan struct {
	rows      []historyEvent
	usage     map[string]bool
	malformed int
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
	Type, Timestamp, SessionID, RequestID, PromptSource string
	IsSidechain                                         bool
	Message                                             json.RawMessage
	Payload                                             json.RawMessage
}
type messageFields struct {
	ID, Role, Type string
	SessionID      string `json:"session_id"`
	ResponseID     string `json:"response_id"`
	Content        json.RawMessage
	Usage          *usageFields
	Item           json.RawMessage
}

func (s *historyScan) parse(file, agent string) error {
	f, err := os.Open(file)
	if err != nil {
		return errors.New("cannot read history file")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	scanner := bufio.NewScanner(io.LimitReader(f, info.Size()))
	scanner.Buffer(make([]byte, 64<<10), 64<<20)
	start := len(s.rows)
	sid := ""
	var first, last int64
	base := filepath.Base(file)
	for n := 1; scanner.Scan(); n++ {
		var d lineFields
		if json.Unmarshal(scanner.Bytes(), &d) != nil {
			s.malformed++
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, d.Timestamp); err == nil {
			last = t.Unix()
			if first == 0 {
				first = last
			}
		}
		r := historyEvent{Agent: agent, TS: last, Kind: "other", ID: opaque(base, fmt.Sprint(n))}
		var m messageFields
		var mid string
		if agent == "claude" {
			if sid == "" {
				sid = d.SessionID
			}
			if len(d.Message) > 0 && d.Message[0] == '{' {
				if err = json.Unmarshal(d.Message, &m); err != nil {
					s.malformed++
					continue
				}
			}
			mid = m.ID
			if mid == "" {
				mid = d.RequestID
			}
			var parts []struct{ Type string }
			if len(m.Content) > 0 && m.Content[0] == '[' {
				if err = json.Unmarshal(m.Content, &parts); err != nil {
					s.malformed++
					continue
				}
			}
			result := false
			for _, p := range parts {
				if p.Type == "tool_use" {
					r.Tools++
				}
				if p.Type == "tool_result" {
					result = true
				}
			}
			if d.Type == "user" && m.Role == "user" && !result && !d.IsSidechain && d.PromptSource != "system" {
				r.Prompts = 1
			}
		} else {
			if len(d.Payload) > 0 && d.Payload[0] == '{' {
				if err = json.Unmarshal(d.Payload, &m); err != nil {
					s.malformed++
					continue
				}
			}
			if d.Type == "session_meta" && sid == "" {
				sid = m.ID
				if sid == "" {
					sid = m.SessionID
				}
			}
			if d.Type == "response_item" && slices.Contains([]string{"function_call", "custom_tool_call", "web_search_call", "local_shell_call"}, m.Type) {
				r.Tools = 1
			}
			if d.Type == "event_msg" && m.Type == "item_completed" {
				var item struct{ Type string }
				if json.Unmarshal(m.Item, &item) == nil && item.Type == "UserMessage" {
					r.Prompts = 1
				}
			}
			mid = m.ResponseID
			if d.Type != "token_usage_record" {
				m.Usage = nil
			}
		}
		if u := m.Usage; u != nil && (mid == "" || !s.usage[agent+mid]) {
			if mid != "" {
				s.usage[agent+mid] = true
			}
			r.Kind = "usage"
			r.Input = u.Input
			r.Output = u.Output
			if agent == "codex" {
				r.Input -= min(r.Input, u.Cached)
				r.Cached = u.Cached
				r.Written = u.Written
			} else {
				r.Cached = u.Read
				r.Written = u.Created
			}
		}
		if r.Tools > 0 {
			r.Kind = "tool"
		} else if r.Prompts > 0 {
			r.Kind = "user"
		}
		s.rows = append(s.rows, r)
	}
	if scanner.Err() != nil {
		return errors.New("history read failed or record larger than 64 MiB")
	}
	if sid == "" {
		sid = strings.TrimSuffix(base, ".jsonl")
	}
	if first == 0 {
		first = info.ModTime().Unix()
	}
	key := opaque(agent, sid)
	for i := start; i < len(s.rows); i++ {
		s.rows[i].Session = key
		if s.rows[i].TS == 0 {
			s.rows[i].TS = first
		}
	}
	return nil
}
func (s *historyScan) openCode(path string) error {
	if _, e := os.Stat(path); os.IsNotExist(e) {
		return nil
	}
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	uri := url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro"}
	db, e := sql.Open("sqlite", uri.String())
	if e != nil {
		return e
	}
	defer db.Close()
	tx, e := db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	seen := map[string]bool{}
	for _, version := range []string{"session_v2", "session"} {
		var exists int
		if e = tx.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", version).Scan(&exists); e != nil {
			return e
		}
		if exists == 0 {
			continue
		}
		active := map[string]bool{}
		rows, e := tx.Query("SELECT id,time_created,coalesce(tokens_input,0),coalesce(tokens_output,0),coalesce(tokens_cache_read,0),coalesce(tokens_cache_write,0) FROM " + version)
		if e != nil {
			return e
		}
		for rows.Next() {
			var id string
			r := historyEvent{Agent: "opencode", Kind: "session"}
			if e = rows.Scan(&id, &r.TS, &r.Input, &r.Output, &r.Cached, &r.Written); e != nil {
				return e
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			active[id] = true
			r.TS /= 1000
			r.Session = opaque("opencode", id)
			r.ID = opaque(id, "session")
			s.rows = append(s.rows, r)
		}
		if e = rows.Err(); e != nil {
			return e
		}
		query := "SELECT session_id,id,time_created,type FROM session_message UNION ALL SELECT session_id,message_id||':'||ordinal,time_created,'tool' FROM session_part WHERE type='tool'"
		if version == "session" {
			query = "SELECT session_id,id,time_created,json_extract(data,'$.role') FROM message UNION ALL SELECT session_id,id,time_created,'tool' FROM part WHERE json_extract(data,'$.type')='tool'"
		}
		rows, e = tx.Query(query)
		if e != nil {
			return e
		}
		for rows.Next() {
			var sid, id, kind string
			r := historyEvent{Agent: "opencode", Kind: "other"}
			if e = rows.Scan(&sid, &id, &r.TS, &kind); e != nil {
				return e
			}
			if !active[sid] {
				continue
			}
			r.Session = opaque("opencode", sid)
			r.ID = opaque(id)
			r.TS /= 1000
			if kind == "tool" {
				r.Tools = 1
				r.Kind = "tool"
			} else if kind == "user" {
				r.Prompts = 1
				r.Kind = "user"
			}
			s.rows = append(s.rows, r)
		}
		if e = rows.Err(); e != nil {
			return e
		}
	}
	return nil
}
func scanHistory(agents []string) (historyScan, error) {
	s := historyScan{usage: map[string]bool{}}
	home, e := os.UserHomeDir()
	if e != nil {
		return s, e
	}
	root := func(env, defaultPath string) string {
		if v := os.Getenv(env); v != "" {
			return v
		}
		return filepath.Join(home, defaultPath)
	}
	for _, a := range agents {
		if a == "opencode" {
			e = s.openCode(filepath.Join(root("XDG_DATA_HOME", ".local/share"), "opencode", "opencode.db"))
			if e != nil {
				return s, e
			}
			continue
		}
		dirs := []string{filepath.Join(root("CLAUDE_CONFIG_DIR", ".claude"), "projects")}
		if a == "codex" {
			base := root("CODEX_HOME", ".codex")
			dirs = []string{filepath.Join(base, "sessions"), filepath.Join(base, "archived_sessions")}
		}
		for _, dir := range dirs {
			if _, e := os.Stat(dir); os.IsNotExist(e) {
				continue
			}
			e = filepath.WalkDir(dir, func(p string, item fs.DirEntry, e error) error {
				if e != nil {
					return errors.New("history folder unreadable")
				}
				if item.Type().IsRegular() && strings.HasSuffix(item.Name(), ".jsonl") && !strings.HasPrefix(item.Name(), "._") {
					return s.parse(p, a)
				}
				return nil
			})
			if e != nil {
				return s, e
			}
		}
	}
	return s, nil
}
