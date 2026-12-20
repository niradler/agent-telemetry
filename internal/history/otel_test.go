package history

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/plog/plogotlp"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/state"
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
	for _, want := range []string{`"user_prompt"`, `"api_request"`, `"skill_activated"`, `"mcp_server.name"`, `"tracker"`, `"mcp_tool.name"`, `"telemetry.source"`} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %s in %s", want, all)
		}
	}
	if strings.Contains(all, `"new"`) || strings.Contains(all, "secret-folder") {
		t.Errorf("exported a live-era session or a session-only label: %s", all)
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
