package gateway

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/pipeline"
	"github.com/niradler/agent-telemetry/internal/report"
	"github.com/niradler/agent-telemetry/internal/sink"
	"github.com/niradler/agent-telemetry/internal/state"
	"github.com/niradler/agent-telemetry/internal/store"
)

var ErrQueueFull = errors.New("queue full")

const (
	deliveryOverhead = 256
	maxRequestQueue  = 32 << 20
	maxBackoffShift  = 8
)

const schema = `
CREATE TABLE IF NOT EXISTS pending(
 id TEXT PRIMARY KEY, route TEXT, received INTEGER, agent TEXT, signal TEXT,
 records INTEGER, payload BLOB, due INTEGER DEFAULT 0, attempts INTEGER DEFAULT 0
);
CREATE INDEX IF NOT EXISTS ready ON pending(route,due,received);
CREATE TABLE IF NOT EXISTS totals(route TEXT PRIMARY KEY, bytes INTEGER DEFAULT 0, delivered INTEGER DEFAULT 0, failures INTEGER DEFAULT 0, last_ok INTEGER DEFAULT 0);
CREATE TRIGGER IF NOT EXISTS added AFTER INSERT ON pending BEGIN
 INSERT INTO totals(route,bytes) VALUES(new.route,length(new.payload)+256)
 ON CONFLICT(route) DO UPDATE SET bytes=bytes+length(new.payload)+256;
END;
CREATE TRIGGER IF NOT EXISTS sent AFTER DELETE ON pending BEGIN
 UPDATE totals SET bytes=bytes-length(old.payload)-256,delivered=delivered+old.records,last_ok=unixepoch() WHERE route=old.route;
END;`

type route struct {
	config.Destination
	sink sink.Sink
	wake chan struct{}
}

type Gateway struct {
	cfg     config.Config
	dir     string
	seen    sync.Map
	db      *sql.DB
	routes  []*route
	workers sync.WaitGroup
}

func openQueue(ctx context.Context, path string) (*sql.DB, error) {
	db, err := store.Open(ctx, config.SQLite, path)
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("create queue schema: %w", err)
	}
	return db, nil
}

func Start(ctx context.Context, cfg config.Config, queuePath string) (*Gateway, error) {
	db, err := openQueue(ctx, queuePath)
	if err != nil {
		return nil, err
	}
	g := &Gateway{cfg: cfg, dir: filepath.Dir(queuePath), db: db}
	for _, d := range cfg.Destinations {
		s, err := sink.Open(ctx, d)
		if err != nil {
			g.Close()
			return nil, fmt.Errorf("open destination %s: %w", d.Name, err)
		}
		g.routes = append(g.routes, &route{Destination: d, sink: s, wake: make(chan struct{}, 1)})
	}
	for _, r := range g.routes {
		g.workers.Go(func() { g.deliver(ctx, r) })
	}
	return g, nil
}

func (g *Gateway) Close() {
	g.workers.Wait()
	for _, r := range g.routes {
		if err := r.sink.Close(); err != nil {
			slog.Error("destination close failed", "name", r.Name, "error", err)
		}
	}
	g.db.Close()
}

func (g *Gateway) live() report.Live {
	live := report.Live{}
	for _, r := range g.routes {
		if l, ok := r.sink.(*sink.Local); ok {
			live[r.Name] = l.DB
		}
	}
	return live
}

type delivery struct {
	route *route
	batch sink.Batch
}

func (g *Gateway) accept(ctx context.Context, agent config.Agent, signal config.Signal, data []byte) error {
	var rows []delivery
	size := 0
	for _, r := range g.routes {
		if !config.Matches(r.Agents, agent) || !config.Matches(r.Signals, signal) {
			continue
		}
		body, n, err := pipeline.Process(g.cfg, data, agent, signal, r.Destination)
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		size += len(body) + deliveryOverhead
		if size > maxRequestQueue {
			return ErrQueueFull
		}
		rows = append(rows, delivery{r, sink.Batch{ID: rand.Text(), Received: time.Now().Unix(), Agent: agent, Signal: signal, Records: n, Payload: string(body)}})
	}
	if len(rows) == 0 {
		return nil
	}
	if err := g.enqueue(ctx, rows, size); err != nil {
		return err
	}
	g.markLive(agent)
	for _, row := range rows {
		select {
		case row.route.wake <- struct{}{}:
		default:
		}
	}
	return nil
}

func (g *Gateway) markLive(agent config.Agent) {
	if _, loaded := g.seen.LoadOrStore(agent, true); loaded {
		return
	}
	path := state.LiveSincePath(g.dir)
	since := map[config.Agent]int64{}
	if data, err := state.ReadOptional(path); err == nil && data != nil {
		if err := json.Unmarshal(data, &since); err != nil {
			slog.Error("read live start failed", "error", err)
			return
		}
	}
	if since[agent] != 0 {
		return
	}
	since[agent] = time.Now().Unix()
	data, _ := json.Marshal(since)
	if err := state.WriteFile(path, data); err != nil {
		slog.Error("record live start failed", "agent", agent, "error", err)
	}
}

func (g *Gateway) enqueue(ctx context.Context, rows []delivery, size int) error {
	tx, err := g.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin queue transaction: %w", err)
	}
	defer tx.Rollback()
	var used int
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(sum(bytes),0) FROM totals").Scan(&used); err != nil {
		return fmt.Errorf("read queue size: %w", err)
	}
	if used+size > g.cfg.BufferMiB<<20 {
		return ErrQueueFull
	}
	for _, row := range rows {
		b := row.batch
		_, err := tx.ExecContext(ctx, "INSERT INTO pending(id,route,received,agent,signal,records,payload) VALUES(?,?,?,?,?,?,?)", b.ID, row.route.Key(), b.Received, b.Agent, b.Signal, b.Records, []byte(b.Payload))
		if err != nil {
			return fmt.Errorf("queue batch: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit queue transaction: %w", err)
	}
	return nil
}

func (g *Gateway) next(ctx context.Context, key string) (sink.Batch, int, error) {
	var b sink.Batch
	var attempts int
	err := g.db.QueryRowContext(ctx, "SELECT id,received,agent,signal,records,payload,attempts FROM pending WHERE route=? AND due<=unixepoch() ORDER BY due,received LIMIT 1", key).Scan(&b.ID, &b.Received, &b.Agent, &b.Signal, &b.Records, &b.Payload, &attempts)
	return b, attempts, err
}

func (g *Gateway) deliver(ctx context.Context, r *route) {
	key := r.Key()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		b, attempts, err := g.next(ctx, key)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
				slog.Error("queue read failed", "name", r.Name, "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-r.wake:
			}
			continue
		}
		if sendErr := r.sink.Send(ctx, b); sendErr != nil {
			if ctx.Err() != nil {
				return
			}
			delay := 1 << min(maxBackoffShift, attempts+1)
			err = g.retryLater(context.WithoutCancel(ctx), b.ID, key, delay)
			slog.Warn("delivery failed, retained for retry", "name", r.Name, "seconds", delay, "error", sendErr)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		} else {
			_, err = g.db.ExecContext(context.WithoutCancel(ctx), "DELETE FROM pending WHERE id=?", b.ID)
		}
		if err != nil {
			slog.Error("queue update failed", "name", r.Name, "error", err)
			time.Sleep(time.Second)
		}
	}
}

func (g *Gateway) retryLater(ctx context.Context, id, key string, delay int) error {
	if _, err := g.db.ExecContext(ctx, "UPDATE pending SET attempts=attempts+1,due=unixepoch()+? WHERE id=?", delay, id); err != nil {
		return err
	}
	_, err := g.db.ExecContext(ctx, "UPDATE totals SET failures=failures+1 WHERE route=?", key)
	return err
}
