package sink

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/niradler/agent-telemetry/internal/clickhouse"
	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/pipeline"
	"github.com/niradler/agent-telemetry/internal/store"
)

type Batch struct {
	ID       string        `json:"id"`
	Received int64         `json:"received"`
	Agent    config.Agent  `json:"agent"`
	Signal   config.Signal `json:"signal"`
	Records  int           `json:"records"`
	Payload  string        `json:"payload"`
}

type Sink interface {
	Send(ctx context.Context, b Batch) error
	Close() error
}

func Open(ctx context.Context, d config.Destination) (Sink, error) {
	switch d.Type {
	case config.SQLite, config.DuckDB:
		db, err := store.Open(ctx, d.Type, d.Path)
		if err != nil {
			return nil, err
		}
		if err := store.EnsureBatches(ctx, db); err != nil {
			db.Close()
			return nil, err
		}
		return &Local{DB: db, retention: time.Duration(d.RetentionDays) * 24 * time.Hour}, nil
	case config.OTLP:
		return otlpSink{endpoint: strings.TrimRight(d.Endpoint, "/"), dest: d}, nil
	case config.ClickHouse:
		return clickHouseSink{dest: d}, nil
	}
	return nil, fmt.Errorf("unknown destination type %q", d.Type)
}

type Local struct {
	DB        *sql.DB
	retention time.Duration
	lastSweep time.Time
}

func (l *Local) Send(ctx context.Context, b Batch) error {
	if now := time.Now(); now.Sub(l.lastSweep) >= time.Hour {
		if _, err := l.DB.ExecContext(ctx, "DELETE FROM gateway_batches WHERE received < ?", now.Add(-l.retention).Unix()); err != nil {
			return fmt.Errorf("sweep expired batches: %w", err)
		}
		l.lastSweep = now
	}
	_, err := l.DB.ExecContext(ctx, "INSERT INTO gateway_batches VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING", b.ID, b.Received, b.Agent, b.Signal, b.Records, b.Payload)
	if err != nil {
		return fmt.Errorf("store batch: %w", err)
	}
	return nil
}

func (l *Local) Close() error { return l.DB.Close() }

var client = &http.Client{
	Timeout:       15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type otlpSink struct {
	endpoint string
	dest     config.Destination
}

func (otlpSink) Close() error { return nil }

func (s otlpSink) Send(ctx context.Context, b Batch) error {
	req := pipeline.NewRequest(b.Signal)
	if err := req.UnmarshalJSON([]byte(b.Payload)); err != nil {
		return fmt.Errorf("decode queued batch: %w", err)
	}
	data, err := req.MarshalProto()
	if err != nil {
		return fmt.Errorf("encode OTLP protobuf: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint+"/v1/"+string(b.Signal), bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("build OTLP request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/x-protobuf")
	if s.dest.TokenEnv != "" {
		httpReq.Header.Set("Authorization", "Bearer "+s.dest.Credential())
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("send OTLP %s: %w", b.Signal, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		return fmt.Errorf("read OTLP reply: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("OTLP %s refused with HTTP %d", b.Signal, resp.StatusCode)
	}
	if len(body) == 0 {
		return nil
	}
	return checkPartialSuccess(b.Signal, body)
}

func checkPartialSuccess(signal config.Signal, body []byte) error {
	var rejected int64
	switch signal {
	case config.Logs:
		r := plogotlp.NewExportResponse()
		if err := r.UnmarshalProto(body); err != nil {
			return fmt.Errorf("decode OTLP reply: %w", err)
		}
		rejected = r.PartialSuccess().RejectedLogRecords()
	case config.Metrics:
		r := pmetricotlp.NewExportResponse()
		if err := r.UnmarshalProto(body); err != nil {
			return fmt.Errorf("decode OTLP reply: %w", err)
		}
		rejected = r.PartialSuccess().RejectedDataPoints()
	case config.Traces:
		r := ptraceotlp.NewExportResponse()
		if err := r.UnmarshalProto(body); err != nil {
			return fmt.Errorf("decode OTLP reply: %w", err)
		}
		rejected = r.PartialSuccess().RejectedSpans()
	}
	if rejected > 0 {
		return errors.New("OTLP partial rejection, batch kept for retry")
	}
	return nil
}

type clickHouseSink struct {
	dest config.Destination
}

func (clickHouseSink) Close() error { return nil }

func (s clickHouseSink) Send(ctx context.Context, b Batch) error {
	row, err := json.Marshal(b)
	if err != nil {
		return fmt.Errorf("encode batch row: %w", err)
	}
	target := clickhouse.Target{Endpoint: s.dest.Endpoint, User: s.dest.User, Password: s.dest.Credential()}
	return target.InsertJSONRows(ctx, "agents.gateway_batches", row)
}
