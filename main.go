package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gofrs/flock"
	"gopkg.in/natefinch/lumberjack.v2"
)

func (g *gateway) handler(key string) http.Handler {
	mux := http.NewServeMux()
	slots := make(chan struct{}, 3)
	mux.HandleFunc("GET /report", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Gateway-Key")), []byte(key)) != 1 {
			w.WriteHeader(401)
			return
		}
		var output strings.Builder
		if err := report(g.Config, g.routes, &output); err != nil {
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Cache-Control", "no-store")
		io.WriteString(w, output.String())
	})
	for _, agent := range g.Agents {
		for _, kind := range []string{"logs", "metrics", "traces"} {
			mux.HandleFunc("POST /"+agent+"/v1/"+kind, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Origin") != "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Gateway-Key")), []byte(key)) != 1 {
					w.WriteHeader(401)
					return
				}
				select {
				case slots <- struct{}{}:
					defer func() { <-slots }()
				default:
					w.WriteHeader(429)
					return
				}
				typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if typ != "application/x-protobuf" && typ != "application/json" {
					w.WriteHeader(415)
					return
				}
				const limit = 4 << 20
				var reader io.Reader = http.MaxBytesReader(w, r.Body, limit)
				switch r.Header.Get("Content-Encoding") {
				case "gzip":
					z, e := gzip.NewReader(reader)
					if e != nil {
						w.WriteHeader(400)
						return
					}
					defer z.Close()
					reader = z
				case "", "identity":
				default:
					w.WriteHeader(415)
					return
				}
				body, e := io.ReadAll(io.LimitReader(reader, limit+1))
				if e != nil || len(body) > limit {
					w.WriteHeader(413)
					return
				}
				raw, e := decode(kind, body, typ == "application/json")
				if e != nil {
					w.WriteHeader(400)
					return
				}
				if err := g.accept(r.Context(), agent, kind, raw); err != nil {
					slog.Warn("batch rejected", "agent", agent, "signal", kind, "capacity", errors.Is(err, full))
					w.Header().Set("Retry-After", "5")
					w.WriteHeader(503)
					return
				}
				w.Header().Set("Content-Type", typ)
				if typ == "application/json" {
					io.WriteString(w, "{}")
				} else {
					w.WriteHeader(200)
				}
			})
		}
	}
	return mux
}
func serve(c Config, dir string) error {
	key, e := token(dir)
	if e != nil {
		return e
	}
	log := &lumberjack.Logger{Filename: filepath.Join(dir, "gateway.log"), MaxSize: 5, MaxBackups: 3}
	defer log.Close()
	slog.SetDefault(slog.New(slog.NewJSONHandler(io.MultiWriter(os.Stderr, log), nil)))
	ctx, cancel := context.WithCancel(context.Background())
	g, e := start(ctx, c, filepath.Join(dir, "queue.sqlite"))
	if e != nil {
		cancel()
		return e
	}
	defer func() { cancel(); g.close() }()
	srv := &http.Server{Addr: fmt.Sprintf("127.0.0.1:%d", c.Port), Handler: g.handler(key), ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	stopped, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	failure := make(chan error, 1)
	go func() { failure <- srv.ListenAndServe() }()
	slog.Info("gateway starting", "port", c.Port, "pid", os.Getpid(), "destinations", len(c.Destinations))
	select {
	case e := <-failure:
		return e
	case <-stopped.Done():
		shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		return srv.Shutdown(shutdown)
	}
}
func status(c Config, dir string) error {
	db, e := queue(filepath.Join(dir, "queue.sqlite"))
	if e != nil {
		return e
	}
	defer db.Close()
	rows, e := db.Query("SELECT route,bytes,delivered,failures,last_ok,(SELECT count(*) FROM pending p WHERE p.route=t.route) FROM totals t")
	if e != nil {
		return e
	}
	defer rows.Close()
	names := map[string]string{}
	result := map[string]any{}
	for _, d := range c.Destinations {
		names[d.key()] = d.Name
		result[d.Name] = object{"pending": 0, "delivered": 0}
	}
	for rows.Next() {
		var key string
		var used, delivered, failures, ok, pending int64
		if e = rows.Scan(&key, &used, &delivered, &failures, &ok, &pending); e != nil {
			return e
		}
		name := names[key]
		if name == "" {
			if pending == 0 {
				continue
			}
			name = "inactive-" + key
		}
		result[name] = object{"bytes": used, "delivered": delivered, "failures": failures, "lastSuccessUnix": ok, "pending": pending}
	}
	if e = rows.Err(); e != nil {
		return e
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
func requestReport(c Config, dir string) error {
	key, e := os.ReadFile(filepath.Join(dir, "receiver.key"))
	if os.IsNotExist(e) {
		return report(c, nil, os.Stdout)
	}
	if e != nil {
		return e
	}
	req, e := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/report", c.Port), nil)
	if e != nil {
		return e
	}
	req.Header.Set("X-Gateway-Key", string(key))
	resp, e := client.Do(req)
	if e != nil {
		return report(c, nil, os.Stdout)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New("gateway report unavailable")
	}
	_, e = io.Copy(os.Stdout, io.LimitReader(resp.Body, 65536))
	return e
}
func report(c Config, routes []*route, out io.Writer) error {
	for i, d := range c.Destinations {
		if d.Type != "sqlite" && d.Type != "duckdb" {
			continue
		}
		if _, err := os.Stat(d.Path); err != nil {
			return err
		}
		var db *sql.DB
		if routes != nil {
			db = routes[i].sink.(*local).DB
		} else {
			var e error
			db, e = database(d.Type, d.Path)
			if e != nil {
				return e
			}
			defer db.Close()
		}
		var hasHistory, hasLive int
		if e := db.QueryRow("SELECT count(CASE WHEN name='history_events' THEN 1 END),count(CASE WHEN name='gateway_batches' THEN 1 END) FROM sqlite_master").Scan(&hasHistory, &hasLive); e != nil {
			return e
		}
		if hasHistory > 0 {
			historyRows, e := db.Query("SELECT agent,count(distinct session_key),sum(prompts),sum(tools),sum(input_tokens),sum(output_tokens),sum(cache_read) FROM history_events GROUP BY agent ORDER BY agent")
			if e != nil {
				return e
			}
			defer historyRows.Close()
			fmt.Fprintln(out, d.Name, " · history")
			fmt.Fprintln(out, "  AGENT     SESSIONS  USER RECORDS    TOOLS        INPUT       OUTPUT     CACHE READ")
			for historyRows.Next() {
				var a string
				var n, p, t, in, o, cache int64
				if e = historyRows.Scan(&a, &n, &p, &t, &in, &o, &cache); e != nil {
					return e
				}
				fmt.Fprintf(out, "  %-9s %8d %13d %8d %12d %12d %14d\n", a, n, p, t, in, o, cache)
			}
			if e = historyRows.Err(); e != nil {
				return e
			}
		}
		if hasLive == 0 {
			continue
		}
		rows, e := db.Query("SELECT agent,signal,count(*),sum(records),max(received) FROM gateway_batches GROUP BY agent,signal ORDER BY agent,signal")
		if e != nil {
			return e
		}
		defer rows.Close()
		fmt.Fprintln(out, d.Name, "  AGENT  SIGNAL  BATCHES  RECORDS  LAST (UTC)")
		for rows.Next() {
			var a, s string
			var batches, n, ts int64
			if e = rows.Scan(&a, &s, &batches, &n, &ts); e != nil {
				return e
			}
			fmt.Fprintf(out, "  %-8s %-8s %7d %8d  %s\n", a, s, batches, n, time.Unix(ts, 0).UTC().Format(time.RFC3339))
		}
		if e = rows.Err(); e != nil {
			return e
		}
		if routes != nil {
			summary, err := db.Query("SELECT agent,count(*),avg(duration_ms) FROM gateway_inference WHERE duration_ms IS NOT NULL GROUP BY agent ORDER BY agent")
			if err != nil {
				return err
			}
			defer summary.Close()
			for summary.Next() {
				var agent string
				var n int
				var ms float64
				if err = summary.Scan(&agent, &n, &ms); err != nil {
					return err
				}
				fmt.Fprintf(out, "  %s  derived model spans: %d  mean duration %.1f ms\n", agent, n, ms)
			}
			if err = summary.Err(); err != nil {
				return err
			}
		}
	}
	return nil
}
func initFile(path string) error {
	if _, e := os.Stat(path); !os.IsNotExist(e) {
		return errors.New("config already exists")
	}
	in := bufio.NewReader(os.Stdin)
	ask := func(prompt string) string {
		fmt.Print(prompt)
		line, _ := in.ReadString('\n')
		return strings.TrimSpace(line)
	}
	agents := []string{}
	for _, name := range []string{"claude", "codex", "opencode"} {
		if strings.ToLower(ask("Enable "+name+"? [Y/n] ")) != "n" {
			agents = append(agents, name)
		}
	}
	if len(agents) == 0 {
		return errors.New("select at least one agent")
	}
	kind := ask("Destination [sqlite/duckdb/otlp] (sqlite) ")
	if kind == "" {
		kind = "sqlite"
	}
	d := object{"name": "primary", "type": kind}
	switch kind {
	case "sqlite", "duckdb":
		d["path"] = "events." + kind
	case "otlp":
		d["endpoint"] = ask("OTLP HTTP base URL: ")
		d["tokenEnv"] = "OTLP_TOKEN"
	default:
		return errors.New("invalid destination")
	}
	data, _ := json.MarshalIndent(object{"version": 1, "agents": agents, "destinations": []any{d}}, "", "  ")
	return privateWrite(path, data)
}
func run() error {
	if len(os.Args) < 2 || os.Args[1] == "--help" || os.Args[1] == "help" {
		fmt.Println("agent-telemetry init | validate | apply [--dry-run] | restore | serve | status | report | history --to names | install | uninstall | opencode [--config file] [-- args...]")
		return nil
	}
	command := os.Args[1]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	file := flags.String("config", "agent-telemetry.json", "JSON configuration")
	targets := flags.String("to", "", "comma-separated database names for history")
	dry := flags.Bool("dry-run", false, "preview agent changes")
	flags.Bool("non-interactive", false, "apply never prompts")
	flags.Bool("json", false, "status always prints JSON")
	if e := flags.Parse(os.Args[2:]); e != nil {
		return e
	}
	if *dry && command != "apply" && command != "restore" && command != "history" {
		return errors.New("dry-run supports apply, restore and history")
	}
	if flags.NArg() != 0 && command != "opencode" {
		return errors.New("unexpected arguments")
	}
	path, e := filepath.Abs(*file)
	if e != nil {
		return e
	}
	if command == "init" {
		return initFile(path)
	}
	dir := filepath.Join(filepath.Dir(path), ".gateway")
	if command == "uninstall" {
		return service(command, path)
	}
	c, e := load(path)
	if e != nil {
		return e
	}
	if command == "validate" {
		fmt.Println("Configuration valid")
		return nil
	}
	if command == "opencode" {
		return launchOpenCode(c, dir, flags.Args())
	}
	if command == "status" {
		return status(c, dir)
	}
	if command == "report" {
		return requestReport(c, dir)
	}
	if command == "install" {
		return service(command, path)
	}
	if command != "serve" && command != "apply" && command != "restore" && command != "history" {
		return errors.New("unknown command")
	}

	if *dry && command == "history" {
		return history(c, *targets, true)
	}
	if *dry {
		return configure(c, dir, true, command == "restore")
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	lock := flock.New(filepath.Join(dir, "gateway.lock"))
	ok, e := lock.TryLock()
	if e != nil || !ok {
		return errors.New("gateway is busy, stop it before changing settings")
	}
	defer lock.Unlock()
	if command == "history" {
		return history(c, *targets, false)
	}
	if command == "serve" {
		return serve(c, dir)
	}
	return configure(c, dir, false, command == "restore")
}
func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
