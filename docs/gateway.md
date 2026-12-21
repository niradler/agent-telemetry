# Agent telemetry gateway

Choose where your agents send telemetry. SQLite works on its own. A company can distribute a configuration for its collector, with or without a local database.

| Where should the data go? | Configuration | What you need |
|---|---|---|
| Only this computer | [Local](../examples/local.json) | The gateway |
| Only a company collector | [Company](../examples/company.json) | Collector URL and credentials |
| Both | [Local and company](../examples/local-and-company.json) | Collector URL and credentials |

## Local setup

Build the gateway from the repository root with Go 1.27.5 or newer. On Windows, follow the [Windows build instructions](platforms/windows.md) for a background executable without a console window.

```sh
go build -tags sqlite_only -trimpath -ldflags="-s -w" -o agent-telemetry ./cmd/agent-telemetry
```

Put the executable on your PATH. In a private directory, run `agent-telemetry init`. Select the agents you use and accept SQLite. This creates `agent-telemetry.json` with a destination named `primary` and a database path of `events.sqlite`.

```sh
agent-telemetry validate
agent-telemetry history --to primary
agent-telemetry apply
agent-telemetry serve
```

Skip `history` if you only want new activity. Add `--details` for tool, project, branch and skill labels. Restart any open agents after `apply`. For OpenCode, restart its shared service.

Start a session and check `agent-telemetry status` in another terminal. Delivered records should increase and pending deliveries should drain. To run at login, stop the foreground gateway and run `agent-telemetry install`. On Windows use the background executable for installation.

## Company distribution

Distribute the same binary and a configuration file named `agent-telemetry.json`. Use the company template for central collection, or the combined template if users also need SQL access. Skip `init` when a configuration is provided.

1. Replace `https://collector.example.com` with the collector's HTTPS base URL. The gateway adds the signal paths.
2. Provision `OTLP_TOKEN` through the service environment. Keep credentials outside the configuration and distribution package.
3. Give each user a private writable directory. Run the following commands there as the user who runs the agents.

```sh
agent-telemetry validate
agent-telemetry apply --dry-run
agent-telemetry apply --non-interactive
agent-telemetry install
```

On Windows, use the background executable for the install command. Restart the selected agents after applying the configuration.

The company-only configuration keeps a local delivery queue but creates no local analytics database. The combined configuration sends live records to both destinations. To retain past sessions only on the device, run `agent-telemetry history --to local` before installation. Sending history to the company requires explicitly naming the `company` destination.

For per-route redaction, managed endpoints, direct ClickHouse or DuckDB, see [configuration and routing](gateway-reference.md).

## Local SQL

Open `events.sqlite` read-only while the gateway runs. To find long sessions in imported history, run

```sql
SELECT agent, session_key,
       round((max(ts) - min(ts)) / 60.0, 1) AS elapsed_minutes,
       sum(input_tokens + output_tokens) AS uncached_tokens
FROM history_events
GROUP BY agent, session_key
ORDER BY elapsed_minutes DESC
LIMIT 20;
```

To rank sessions by reported cost, run

```sql
SELECT agent, session_id, sum(CAST(cost_usd AS REAL)) AS reported_usd
FROM gateway_logs
WHERE session_id <> '' AND cost_usd <> ''
GROUP BY agent, session_id
ORDER BY reported_usd DESC
LIMIT 20;
```

Elapsed time includes idle periods. Costs depend on what each agent reports. Live logs, spans and metrics are available through `gateway_logs`, `gateway_spans` and `gateway_samples`. Session tables reflect the most recent import. Avoid adding the same history from both sources.

## Import existing sessions

Stop the gateway before importing. Use the name in your configuration. The wizard uses `primary`, the local templates use `local`, and the collector template uses `company`.

```sh
agent-telemetry history --to local --dry-run
agent-telemetry history --to local --details
```

The importer reads Claude Code projects, active and archived Codex sessions, and the OpenCode database. It stores counters and hashed session IDs. Detailed labels can identify projects. Review the [history and privacy reference](gateway-reference.md#history) before exporting history.

## Verification

Run `go test ./... -count=1` and `golangci-lint run ./...` with the full build toolchain. The [end-to-end test](gateway-reference.md#end-to-end-test) also needs a running collector and ClickHouse.
