package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"time"
)

type route struct {
	Destination
	sink Sink
	wake chan struct{}
}
type gateway struct {
	Config
	db      *sql.DB
	routes  []*route
	workers sync.WaitGroup
}

func queue(path string) (*sql.DB, error) {
	db, e := database("sqlite", path)
	if e != nil {
		return nil, e
	}
	_, e = db.Exec(`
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
 END;`)
	if e != nil {
		db.Close()
		return nil, e
	}
	return db, nil
}
func start(ctx context.Context, c Config, path string) (*gateway, error) {
	db, e := queue(path)
	if e != nil {
		return nil, e
	}
	g := &gateway{Config: c, db: db}
	for _, d := range c.Destinations {
		sink, e := openSink(d)
		if e != nil {
			g.close()
			return nil, errors.New("cannot open destination " + d.Name)
		}
		g.routes = append(g.routes, &route{d, sink, make(chan struct{}, 1)})
	}
	for _, r := range g.routes {
		g.workers.Go(func() { g.deliver(ctx, r) })
	}
	return g, nil
}
func (g *gateway) close() {
	g.workers.Wait()
	for _, r := range g.routes {
		if e := r.sink.Close(); e != nil {
			slog.Error("destination close failed", "name", r.Name)
		}
	}
	g.db.Close()
}

var full = errors.New("queue full")

func (g *gateway) accept(ctx context.Context, agent, signal string, data []byte) error {
	type delivery struct {
		r *route
		b Batch
	}
	var rows []delivery
	size := 0
	for _, r := range g.routes {
		if !matches(r.Agents, agent) || !matches(r.Signals, signal) {
			continue
		}
		body, n, e := g.process(data, agent, signal, r.Destination)
		if e != nil {
			return e
		}
		if n == 0 {
			continue
		}
		size += len(body) + 256
		if size > 32<<20 {
			return full
		}
		rows = append(rows, delivery{r, Batch{rand.Text(), time.Now().Unix(), agent, signal, n, string(body)}})
	}
	if len(rows) == 0 {
		return nil
	}
	tx, e := g.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var used int
	if e = tx.QueryRow("SELECT coalesce(sum(bytes),0) FROM totals").Scan(&used); e != nil {
		return e
	}
	if used+size > g.BufferMiB<<20 {
		return full
	}
	for _, row := range rows {
		b := row.b
		_, e = tx.Exec("INSERT INTO pending(id,route,received,agent,signal,records,payload) VALUES(?,?,?,?,?,?,?)", b.ID, row.r.key(), b.Received, agent, signal, b.Records, []byte(b.Payload))
		if e != nil {
			return e
		}
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	for _, row := range rows {
		select {
		case row.r.wake <- struct{}{}:
		default:
		}
	}
	return nil
}
func (g *gateway) deliver(ctx context.Context, r *route) {
	key := r.key()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		var b Batch
		var attempts int
		err := g.db.QueryRowContext(ctx, "SELECT id,received,agent,signal,records,payload,attempts FROM pending WHERE route=? AND due<=unixepoch() ORDER BY due,received LIMIT 1", key).Scan(&b.ID, &b.Received, &b.Agent, &b.Signal, &b.Records, &b.Payload, &attempts)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
				slog.Error("queue read failed", "name", r.Name)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-r.wake:
			}
			continue
		}
		if e := r.sink.Send(ctx, b); e != nil {
			if ctx.Err() != nil {
				return
			}
			delay := 1 << min(8, attempts+1)
			_, err = g.db.Exec("UPDATE pending SET attempts=attempts+1,due=unixepoch()+? WHERE id=?", delay, b.ID)
			if err == nil {
				_, err = g.db.Exec("UPDATE totals SET failures=failures+1 WHERE route=?", key)
			}
			slog.Warn("delivery failed, retained for retry", "name", r.Name, "seconds", delay)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		} else {
			_, err = g.db.Exec("DELETE FROM pending WHERE id=?", b.ID)
		}
		if err != nil {
			slog.Error("queue update failed", "name", r.Name)
			time.Sleep(time.Second)
		}
	}
}
