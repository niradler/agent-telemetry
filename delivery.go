package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

type Batch struct {
	ID       string `json:"id"`
	Received int64  `json:"received"`
	Agent    string `json:"agent"`
	Signal   string `json:"signal"`
	Records  int    `json:"records"`
	Payload  string `json:"payload"`
}
type Sink interface {
	Send(context.Context, Batch) error
	Close() error
}
type local struct {
	*sql.DB
	days      int
	lastSweep int64
}

func database(driver, path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if driver == "sqlite" {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err == nil {
			if err = f.Close(); err != nil {
				return nil, err
			}
		} else if !os.IsExist(err) {
			return nil, err
		}
	} else {
		path += "?enable_external_access=false&threads=2&memory_limit=256MB"
	}
	db, err := sql.Open(driver, path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if driver == "sqlite" {
		_, err = db.Exec("PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;")
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
func openSink(d Destination) (Sink, error) {
	switch d.Type {
	case "sqlite", "duckdb":
		db, err := database(d.Type, d.Path)
		if err != nil {
			return nil, err
		}
		_, err = db.Exec("CREATE TABLE IF NOT EXISTS gateway_batches(id VARCHAR PRIMARY KEY, received BIGINT, agent VARCHAR, signal VARCHAR, records BIGINT, payload VARCHAR)")
		if err == nil {
			err = views(db)
		}
		if err != nil {
			db.Close()
			return nil, err
		}
		return &local{DB: db, days: d.RetentionDays}, nil
	default:
		return remote{d}, nil
	}
}
func (l *local) Send(ctx context.Context, b Batch) error {
	now := time.Now().Unix()
	if now-l.lastSweep >= 3600 {
		if _, e := l.ExecContext(ctx, "DELETE FROM gateway_batches WHERE received < ?", now-int64(l.days)*86400); e != nil {
			return e
		}
		l.lastSweep = now
	}
	_, e := l.ExecContext(ctx, "INSERT INTO gateway_batches VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING", b.ID, b.Received, b.Agent, b.Signal, b.Records, b.Payload)
	return e
}

type remote struct{ Destination }

func (remote) Close() error { return nil }

var client = &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (r remote) Send(ctx context.Context, b Batch) error {
	endpoint := strings.TrimRight(r.Endpoint, "/")
	var data []byte
	var err error
	if r.Type == "otlp" {
		request := codec(b.Signal)
		if err = request.UnmarshalJSON([]byte(b.Payload)); err != nil {
			return err
		}
		data, err = request.MarshalProto()
		endpoint += "/v1/" + b.Signal
	} else {
		data, err = json.Marshal(b)
		data = append([]byte("INSERT INTO agents.gateway_batches FORMAT JSONEachRow\n"), data...)
	}
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if r.Type == "otlp" {
		req.Header.Set("Content-Type", "application/x-protobuf")
		if r.TokenEnv != "" {
			req.Header.Set("Authorization", "Bearer "+os.Getenv(r.TokenEnv))
		}
	} else {
		req.Header.Set("X-ClickHouse-User", r.User)
		req.Header.Set("X-ClickHouse-Key", os.Getenv(r.PasswordEnv))
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("transport error")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		return err
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if r.Type == "clickhouse" && len(bytes.TrimSpace(body)) > 0 {
		return errors.New("insert failed")
	}
	if r.Type == "otlp" && len(body) > 0 {
		if err = checkResponse(b.Signal, body); err != nil {
			return err
		}
	}
	return nil
}
func checkResponse(signal string, body []byte) error {
	var count int64
	switch signal {
	case "logs":
		r := plogotlp.NewExportResponse()
		if err := r.UnmarshalProto(body); err != nil {
			return err
		}
		count = r.PartialSuccess().RejectedLogRecords()
	case "metrics":
		r := pmetricotlp.NewExportResponse()
		if err := r.UnmarshalProto(body); err != nil {
			return err
		}
		count = r.PartialSuccess().RejectedDataPoints()
	case "traces":
		r := ptraceotlp.NewExportResponse()
		if err := r.UnmarshalProto(body); err != nil {
			return err
		}
		count = r.PartialSuccess().RejectedSpans()
	}
	if count > 0 {
		return errors.New("partial rejection")
	}
	return nil
}
