package history

import (
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/store"
)

func TestImportToDuckDBAndClickHouseTogether(t *testing.T) {
	credential := rand.Text()
	t.Setenv("TEST_CH_PASSWORD", credential)
	var mu sync.Mutex
	rows := map[string][]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-ClickHouse-User") != "telemetry_ingest" || r.Header.Get("X-ClickHouse-Key") != credential {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		head, payload, ok := strings.Cut(string(body), " FORMAT JSONEachRow\n")
		if !ok || !strings.HasPrefix(head, "INSERT INTO ") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		table := strings.TrimPrefix(head, "INSERT INTO ")
		mu.Lock()
		for line := range strings.SplitSeq(strings.TrimSpace(payload), "\n") {
			if line != "" {
				rows[table] = append(rows[table], line)
			}
		}
		mu.Unlock()
	}))
	defer server.Close()

	dir := seed(t)
	local := config.Destination{Name: "local", Type: config.DuckDB, Path: filepath.Join(dir, "telemetry.duckdb"), RetentionDays: 3650}
	company := config.Destination{Name: "company", Type: config.ClickHouse, Endpoint: server.URL, User: "telemetry_ingest", PasswordEnv: "TEST_CH_PASSWORD"}
	cfg := config.Config{
		Agents:       []config.Agent{config.Claude, config.Codex, config.OpenCode},
		Destinations: []config.Destination{local, company},
	}
	var out strings.Builder
	if err := Import(t.Context(), cfg, filepath.Join(dir, "gateway"), "local,company", time.Time{}, false, true, &out); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	historyEvents := len(rows["agents.history_events"])
	historyObservations := len(rows["agents.history_observations"])
	batchRows := len(rows["agents.gateway_batches"])
	mu.Unlock()
	if historyEvents != 6 || historyObservations == 0 {
		t.Fatalf("ClickHouse rows: history_events=%d history_observations=%d", historyEvents, historyObservations)
	}
	if batchRows != 0 {
		t.Fatalf("history wrote %d gateway_batches rows to ClickHouse", batchRows)
	}
	if !strings.Contains(out.String(), "local:") || !strings.Contains(out.String(), "company: 6 records") {
		t.Fatalf("unexpected summary: %s", out.String())
	}

	db, err := store.Open(t.Context(), config.DuckDB, local.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var events, logs, observations int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM history_events").Scan(&events); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM gateway_logs").Scan(&logs); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM history_observations").Scan(&observations); err != nil {
		t.Fatal(err)
	}
	if events != 6 || logs == 0 || observations == 0 {
		t.Fatalf("DuckDB rows: history_events=%d gateway_logs=%d history_observations=%d", events, logs, observations)
	}
}
