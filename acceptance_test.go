package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const stream = `{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"LLM.stream","startTimeUnixNano":"1000000","endTimeUnixNano":"4000000","attributes":[{"key":"gen_ai.request.model","value":{"stringValue":"test-model"}},{"key":"gen_ai.prompt","value":{"stringValue":"sensitive"}}],"events":[{"name":"sensitive"}]}]}]}]}`

func TestOpenCode(t *testing.T) {
	dir := t.TempDir()
	c := Config{Agents: []string{"opencode"}, BufferMiB: 2, Device: "test", Destinations: []Destination{
		{Name: "analytics", Type: "duckdb", Path: filepath.Join(dir, "test.duckdb"), RetentionDays: 7},
		{Name: "local", Type: "sqlite", Path: filepath.Join(dir, "test.sqlite"), RetentionDays: 7, Redact: []string{"host.name", "gen_ai.request.model"}},
	}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g, e := start(ctx, c, filepath.Join(dir, "queue.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	defer func() { cancel(); g.close() }()
	h := g.handler("secret")
	var body bytes.Buffer
	z := gzip.NewWriter(&body)
	z.Write([]byte(stream))
	z.Close()
	req := httptest.NewRequest("POST", "/opencode/v1/traces", &body)
	req.Header.Set("X-Gateway-Key", "secret")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	await(t, func() bool {
		var n int
		return g.db.QueryRow("SELECT sum(delivered) FROM totals").Scan(&n) == nil && n == 2
	})
	for _, r := range g.routes {
		var data string
		if e := r.sink.(*local).QueryRow("SELECT payload FROM gateway_batches").Scan(&data); e != nil {
			t.Fatal(e)
		}
		if strings.Contains(data, "sensitive") || strings.Contains(data, "test-model") != (r.Name == "analytics") {
			t.Fatal("privacy", r.Name)
		}
	}
	for _, key := range []string{"", "secret"} {
		req = httptest.NewRequest("GET", "/report", nil)
		req.Header.Set("X-Gateway-Key", key)
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if key == "" && w.Code != 401 || key != "" && strings.Count(w.Body.String(), "mean duration 3.0 ms") != 2 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
func TestThreeAgentLoad(t *testing.T) {
	dir := t.TempDir()
	c := Config{Agents: []string{"opencode", "codex", "claude"}, BufferMiB: 16}
	for _, kind := range []string{"sqlite", "duckdb"} {
		c.Destinations = append(c.Destinations, Destination{Name: kind, Type: kind, Path: filepath.Join(dir, kind+".db"), RetentionDays: 7})
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g, e := start(ctx, c, filepath.Join(dir, "queue.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	defer func() { cancel(); g.close() }()
	handler := g.handler("test")
	const batches = 300
	logs := strings.Repeat(`{"eventName":"test"},`, 99) + `{"eventName":"test"}`
	payload := fmt.Sprintf(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[%s]}]}]}`, logs)
	then := time.Now()
	for i := range batches {
		req := httptest.NewRequest("POST", "/"+c.Agents[i%3]+"/v1/logs", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Gateway-Key", "test")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatal(i, w.Code)
		}
	}
	elapsed := time.Since(then)
	await(t, func() bool {
		var n int
		return g.db.QueryRow("SELECT sum(delivered) FROM totals").Scan(&n) == nil && n == batches*200
	})
	for _, r := range g.routes {
		var n int
		if e := r.sink.(*local).QueryRow("SELECT count(*) FROM gateway_events").Scan(&n); e != nil || n != batches*100 {
			t.Fatal(e, n)
		}
	}
	t.Logf("30,000 records, 2 local stores, ack %s, drained and counted %s", elapsed, time.Since(then))
}
