package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/niradler/agent-telemetry/internal/agentconfig"
	"github.com/niradler/agent-telemetry/internal/config"
	"github.com/niradler/agent-telemetry/internal/gateway"
	"github.com/niradler/agent-telemetry/internal/history"
	"github.com/niradler/agent-telemetry/internal/proxy"
	"github.com/niradler/agent-telemetry/internal/service"
	"github.com/niradler/agent-telemetry/internal/state"
)

var version = "dev"

const usage = `agent-telemetry collects coding-agent telemetry on this machine.

Usage: agent-telemetry <command> [--config agent-telemetry.json]

Commands:
  init                     write a starter configuration
  validate                 check the configuration
  apply [--dry-run]        point Claude Code, Codex and OpenCode at the gateway
  restore [--dry-run]      put back the agent settings saved by apply
  serve                    run the gateway in the foreground
  proxy                    run the HTTPS proxy that copies telemetry sent to proxy.hosts
  status                   print queue and delivery counters as JSON, and check the proxy
  report                   print local history and live batch summaries
  history --to a,b [--details] [--before TIME]  import existing sessions: OTLP routes get OTel events, local databases get OTel events and session tables, ClickHouse gets session tables
  install | uninstall      start the gateway (and the proxy) at login, or stop doing so
  opencode [-- args...]    run OpenCode with telemetry routed to the gateway
  version                  print the version
`

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "agent-telemetry:", err)
		os.Exit(1)
	}
}

type options struct {
	path, dir, targets string
	dry, details       bool
	before             time.Time
	args               []string
	stdin              io.Reader
	stdout             io.Writer
}

func parse(command string, args []string, stdin io.Reader, stdout io.Writer) (options, error) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(stdout)
	file := flags.String("config", "agent-telemetry.json", "JSON configuration file")
	targets := flags.String("to", "", "comma-separated database names for history")
	details := flags.Bool("details", false, "include project, tool, MCP and skill labels in history")
	before := flags.String("before", "", "OTel history: only sessions that ended before this RFC 3339 time (default: when live export started)")
	dry := flags.Bool("dry-run", false, "preview changes without writing")
	flags.Bool("non-interactive", false, "accepted for scripts; apply never prompts")
	flags.Bool("json", false, "accepted for scripts; status always prints JSON")
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	var cutoff time.Time
	if *before != "" {
		if command != "history" {
			return options{}, errors.New("--before works only with history")
		}
		t, err := time.Parse(time.RFC3339, *before)
		if err != nil {
			return options{}, fmt.Errorf("--before: %w", err)
		}
		cutoff = t
	}
	if *details && command != "history" {
		return options{}, errors.New("--details works only with history")
	}
	if *dry && command != "apply" && command != "restore" && command != "history" {
		return options{}, errors.New("--dry-run works with apply, restore and history")
	}
	if flags.NArg() != 0 && command != "opencode" {
		return options{}, fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	path, err := filepath.Abs(*file)
	if err != nil {
		return options{}, fmt.Errorf("resolve config path: %w", err)
	}
	return options{path: path, dir: state.Dir(path), targets: *targets, dry: *dry, details: *details, before: cutoff, args: flags.Args(), stdin: stdin, stdout: stdout}, nil
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, usage)
		return nil
	}
	command := args[0]
	if command == "version" || command == "--version" {
		fmt.Fprintln(stdout, version)
		return nil
	}
	opts, err := parse(command, args[1:], stdin, stdout)
	if err != nil {
		return err
	}
	switch command {
	case "init":
		return initConfig(opts.path, stdin, stdout)
	case "uninstall":
		return service.Run(service.Uninstall, opts.path, false)
	}
	cfg, err := config.Load(opts.path)
	if err != nil {
		return err
	}
	for _, d := range cfg.Destinations {
		if d.Type == config.DuckDB && !slices.Contains(sql.Drivers(), "duckdb") {
			return errors.New("this build excludes DuckDB; choose SQLite or use the full build")
		}
	}
	return dispatch(ctx, command, cfg, opts)
}

func dispatch(ctx context.Context, command string, cfg config.Config, opts options) error {
	switch command {
	case "validate":
		fmt.Fprintln(opts.stdout, "Configuration valid")
		return nil
	case "opencode":
		return agentconfig.LaunchOpenCode(ctx, cfg, opts.dir, opts.args)
	case "status":
		if err := gateway.Status(ctx, cfg, opts.dir, opts.stdout); err != nil || !cfg.Proxy.Enabled() {
			return err
		}
		if err := proxy.Check(ctx, cfg); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "proxy: %s up, copying %s\n", proxy.Address(cfg), strings.Join(cfg.Proxy.Hosts, ", "))
		return nil
	case "report":
		return gateway.Report(ctx, cfg, opts.dir, opts.stdout)
	case "install":
		return service.Run(service.Install, opts.path, cfg.Proxy.Enabled())
	case "serve":
		return locked(opts.dir, func() error { return gateway.Serve(cfg, opts.dir) })
	case "proxy":
		return proxy.Serve(cfg, opts.dir)
	case "history":
		importHistory := func() error {
			return history.Import(ctx, cfg, opts.dir, opts.targets, opts.before, opts.dry, opts.details, opts.stdout)
		}
		if opts.dry {
			return importHistory()
		}
		return locked(opts.dir, importHistory)
	case "apply", "restore":
		mode := agentconfig.Apply
		if command == "restore" {
			mode = agentconfig.Restore
		}
		if opts.dry {
			mode = mode.Preview()
		}
		configure := func() error { return agentconfig.Configure(cfg, opts.dir, mode, opts.stdout) }
		if opts.dry {
			return configure()
		}
		return locked(opts.dir, configure)
	}
	return fmt.Errorf("unknown command %q, run agent-telemetry help", command)
}

func locked(dir string, fn func() error) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create state folder: %w", err)
	}
	lock := flock.New(state.LockPath(dir))
	ok, err := lock.TryLock()
	if err != nil || !ok {
		return errors.New("gateway is busy, stop it before changing settings")
	}
	defer func() {
		if err := lock.Unlock(); err != nil {
			fmt.Fprintln(os.Stderr, "agent-telemetry: release lock:", err)
		}
	}()
	return fn()
}

func initConfig(path string, stdin io.Reader, stdout io.Writer) error {
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s already exists", path)
	}
	in := bufio.NewReader(stdin)
	ask := func(prompt string) string {
		fmt.Fprint(stdout, prompt)
		line, _ := in.ReadString('\n')
		return strings.TrimSpace(line)
	}
	var agents []config.Agent
	for _, agent := range config.Agents {
		if !strings.EqualFold(ask("Enable "+string(agent)+"? [Y/n] "), "n") {
			agents = append(agents, agent)
		}
	}
	if len(agents) == 0 {
		return errors.New("select at least one agent")
	}
	options := "sqlite/otlp"
	if slices.Contains(sql.Drivers(), "duckdb") {
		options = "sqlite/duckdb/otlp"
	}
	kind := config.DestinationType(ask("Destination [" + options + "] (sqlite) "))
	if kind == config.DuckDB && !slices.Contains(sql.Drivers(), "duckdb") {
		return errors.New("DuckDB requires the full build")
	}
	if kind == "" {
		kind = config.SQLite
	}
	d := config.Destination{Name: "primary", Type: kind}
	switch kind {
	case config.SQLite, config.DuckDB:
		d.Path = "events." + string(kind)
	case config.OTLP:
		d.Endpoint = ask("OTLP HTTP base URL: ")
		d.TokenEnv = "OTLP_TOKEN"
	default:
		return fmt.Errorf("unknown destination %q", kind)
	}
	data, err := json.MarshalIndent(config.Config{Version: 1, Agents: agents, Destinations: []config.Destination{d}}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	return state.WriteFile(path, append(data, '\n'))
}
