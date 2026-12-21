package history

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/plog/plogotlp"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/state"
	"github.com/niradler/agent-telemetry/internal/store"
)

func TestExportOTelBackfillsBeforeLiveStart(t *testing.T) {
	var mu sync.Mutex
	var events []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := plogotlp.NewExportRequest()
		if err := req.UnmarshalProto(body); err != nil {
			t.Errorf("decode: %v", err)
		}
		data, _ := req.MarshalJSON()
		mu.Lock()
		events = append(events, string(data))
		mu.Unlock()
	}))
	defer srv.Close()

	dir := t.TempDir()
	live, _ := json.Marshal(map[config.Agent]int64{config.Claude: 2000})
	if err := state.WriteFile(state.LiveSincePath(dir), live); err != nil {
		t.Fatal(err)
	}
	scan := Scan{
		Rows: []Event{
			{Agent: config.Claude, Session: "old", TS: 1000, Prompts: 1},
			{Agent: config.Claude, Session: "old", TS: 1001, Input: 10, Output: 5},
			{Agent: config.Claude, Session: "new", TS: 2500, Prompts: 1},
		},
		details: []observation{
			{Agent: config.Claude, Session: "old", Event: "e1", TS: 1001, Kind: "tool", Label: "mcp__tracker__list"},
			{Agent: config.Claude, Session: "old", Event: "e1", TS: 1001, Kind: "mcp", Label: "list", Server: "tracker", Method: "list", Status: "completed"},
			{Agent: config.Claude, Session: "old", Event: "e2", TS: 1001, Kind: "skill", Label: "review"},
			{Agent: config.Claude, Session: "old", Event: "e3", TS: 1001, Kind: "project", Label: "secret-folder"},
		},
	}
	cfg := config.Config{Agents: []config.Agent{config.Claude}}
	dest := config.Destination{Name: "server", Type: config.OTLP, Endpoint: srv.URL}

	var out bytes.Buffer
	if err := exportOTel(t.Context(), cfg, dir, scan, []config.Destination{dest}, time.Time{}, false, &out); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(events, "\n")
	for _, want := range []string{`"user_prompt"`, `"api_request"`, `"skill_activated"`, `"mcp_server.name"`, `"tracker"`, `"mcp_tool.name"`, `"telemetry.source"`, `"project.name"`, `"secret-folder"`} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %s in %s", want, all)
		}
	}
	if strings.Contains(all, `"new"`) {
		t.Errorf("exported a live-era session: %s", all)
	}
	if !strings.Contains(out.String(), "server: 4 OTel events from 1 sessions") {
		t.Errorf("summary: %s", out.String())
	}

	events = nil
	out.Reset()
	if err := exportOTel(t.Context(), cfg, dir, scan, []config.Destination{dest}, time.Time{}, false, &out); err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 || !strings.Contains(out.String(), "server: 0 OTel events from 0 sessions") {
		t.Errorf("re-run sent again: %d batches, %s", len(events), out.String())
	}
}

func TestHistoryPreservesCallCounts(t *testing.T) {
	scan := Scan{Rows: []Event{
		{Agent: config.Claude, Session: "a", TS: 2, Cost: 1},
		{Agent: config.Claude, Session: "a", TS: 3, Cost: 2},
		{Agent: config.OpenCode, Session: "b", Input: 1},
	}, details: []observation{
		{Agent: config.Claude, Session: "a", Event: "1", Kind: "tool", Label: "one"},
		{Agent: config.Claude, Session: "a", Event: "1", Kind: "tool", Label: "two"},
		{Agent: config.Codex, Session: "c", Event: "2", Kind: "tool", Label: "exec"},
		{Agent: config.Codex, Session: "c", Event: "3", Kind: "command", Label: "git"},
	}}
	counts := map[string]int{}
	for _, r := range eventRecords(scan) {
		counts[r.name]++
		if r.name == "session_cost" && r.ts != 3 {
			t.Fatal("retained stale cost")
		}
	}
	if counts["tool_result"] != 2 || counts["codex.tool_result"] != 1 || counts["codex.command_execution"] != 1 || counts["session_cost"] != 1 || counts["session_usage"] != 1 || counts["api_request"] != 0 {
		t.Fatal(counts)
	}
}

func TestHistoryMCPRedactionPerDestination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Contains(body, []byte("mcp_tool")) {
			t.Error("expected MCP activity")
		}
		for _, label := range []string{"privateServer", "privateMethod", "native_tool.name", "mcp_server.name", "mcp_tool.name"} {
			if bytes.Contains(body, []byte(label)) {
				t.Errorf("company payload leaked %q", label)
			}
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	cfg := config.Config{Agents: []config.Agent{config.Claude, config.Codex}}
	local := config.Destination{Name: "local", Type: config.SQLite, Path: filepath.Join(dir, "events.sqlite"), RetentionDays: 30}
	company := config.Destination{Name: "company", Type: config.OTLP, Endpoint: srv.URL, Redact: []string{"mcp_server.name", "mcp_tool.name"}}
	scan := Scan{details: []observation{
		{Agent: config.Claude, Session: "a", Event: "1", TS: 10, Kind: "tool", Label: "mcp__privateServer__privateMethod"},
		{Agent: config.Claude, Session: "a", Event: "1", TS: 10, Kind: "mcp", Server: "privateServer", Label: "privateMethod", Method: "privateMethod"},
		{Agent: config.Codex, Session: "b", Event: "2", TS: 10, Kind: "mcp", Server: "privateServer", Label: "privateMethod", Method: "privateMethod"},
		{Agent: config.Codex, Session: "b", Event: "3", TS: 10, Kind: "tool", Label: "mcp__privateServer__privateMethod"},
	}}
	var out bytes.Buffer
	if err := exportOTel(t.Context(), cfg, dir, scan, []config.Destination{local, company}, time.Time{}, false, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "company: 3 OTel events") {
		t.Fatal(out.String())
	}
	db, err := store.Open(t.Context(), local.Type, local.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM gateway_logs WHERE mcp_server='privateServer' AND mcp_tool='privateMethod'").Scan(&n); err != nil || n != 3 {
		t.Fatalf("local labels: %d, %v", n, err)
	}
}
