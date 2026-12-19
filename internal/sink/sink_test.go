package sink

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/niradler/agent-telemetry/internal/config"
)

const logs = `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":"allowed","timeUnixNano":"1700000000000000000"}]}]}]}`

func TestLocalStores(t *testing.T) {
	for _, kind := range []config.DestinationType{config.DuckDB, config.SQLite} {
		t.Run(string(kind), func(t *testing.T) {
			s, err := Open(t.Context(), config.Destination{Type: kind, Path: filepath.Join(t.TempDir(), "test."+string(kind)), RetentionDays: 30})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			db := s.(*Local).DB
			b := Batch{ID: "abc", Received: time.Now().Unix(), Agent: config.Claude, Signal: config.Logs, Records: 1, Payload: logs}
			for range 2 {
				if err := s.Send(t.Context(), b); err != nil {
					t.Fatal(err)
				}
			}
			var n int
			if err := db.QueryRow("SELECT count(*) FROM gateway_batches").Scan(&n); err != nil || n != 1 {
				t.Fatalf("duplicate batch stored: n=%d err=%v", n, err)
			}
			if err := db.QueryRow("SELECT count(*) FROM gateway_events WHERE name='allowed'").Scan(&n); err != nil || n != 1 {
				t.Fatalf("gateway_events: n=%d err=%v", n, err)
			}
			b.ID, b.Signal = "metrics", config.Metrics
			b.Payload = `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"tokens","sum":{"dataPoints":[{"asInt":"73"}]}}]}]}]}`
			if err := s.Send(t.Context(), b); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow("SELECT CAST(sample AS INTEGER) FROM gateway_samples WHERE name='tokens'").Scan(&n); err != nil || n != 73 {
				t.Fatalf("gateway_samples: n=%d err=%v", n, err)
			}
		})
	}
}

func TestOTLPSendsProtobufWithToken(t *testing.T) {
	t.Setenv("TEST_OTLP_TOKEN", "token-value")
	var gotPath, gotAuth, gotType string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotType = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
	}))
	defer server.Close()
	s, err := Open(t.Context(), config.Destination{Type: config.OTLP, Endpoint: server.URL + "/", TokenEnv: "TEST_OTLP_TOKEN"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(t.Context(), Batch{Signal: config.Logs, Payload: logs}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/logs" || gotAuth != "Bearer token-value" || gotType != "application/x-protobuf" {
		t.Fatalf("path=%s auth=%s type=%s", gotPath, gotAuth, gotType)
	}
}

func TestOTLPReportsRefusal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	s, err := Open(t.Context(), config.Destination{Type: config.OTLP, Endpoint: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(t.Context(), Batch{Signal: config.Logs, Payload: logs}); err == nil {
		t.Fatal("refused delivery reported as success")
	}
}
