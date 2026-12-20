# Go gateway

Run the gateway on the developer's machine. Use a private directory outside your checkout for the JSON file, receiver key, queue and databases. One directory represents one installation. Use local storage with user-only permissions and disk encryption. Windows files inherit the directory ACL. Local databases and queued data are plaintext.

## Small local installation

For concurrent SQL queries, build without DuckDB and copy [sqlite.json](../examples/sqlite.json) to a private directory as `agent-telemetry.json`. No compiler for C or C++ is needed. Use the .exe suffix on Windows.

```sh
go build -tags sqlite_only -trimpath -ldflags="-s -w" -o agent-telemetry ./cmd/agent-telemetry
# From the private directory with the binary on PATH
agent-telemetry validate
agent-telemetry history --to local --dry-run
agent-telemetry history --to local
agent-telemetry apply
agent-telemetry serve
```

Choose `--details` on the first import if you want tool, project, branch and skill labels. Restart existing agents and the OpenCode service to pick up settings. Open `telemetry.sqlite` read-only while the gateway writes. This example retains batches for 3650 days. The session tables are an import snapshot. Live signals arrive in `gateway_batches`, with log records in `gateway_logs` and separate views for metrics and traces.

```sql
SELECT agent, count(DISTINCT session_key) FROM history_events GROUP BY agent;
SELECT agent, name, count(*) FROM gateway_logs GROUP BY agent, name;
SELECT agent, signal, sum(records) FROM gateway_batches GROUP BY agent, signal;
```

Use `ts_ns` for event time and `received` for arrival time (Unix seconds). History has `event_source = 'history'`. Missing attributes are empty strings. Use `NULLIF(cost_usd, '')` before casting. OpenCode history contains session usage totals (`session_usage`), not individual API calls. Codex history separates command and MCP observations from tool invocations. Avoid adding imported session totals to the same historical log events.

## First run

Build from the repository root with Go 1.27.5 or a newer patched toolchain, CGO enabled and a C/C++ compiler. DuckDB on Windows x64 requires UCRT MinGW-w64 on PATH. See [DuckDB compiler requirements](https://github.com/duckdb/duckdb-go#windows).

```sh
make build          # or: go build -trimpath -ldflags="-s -w" -o agent-telemetry ./cmd/agent-telemetry
```

On Windows use `-o agent-telemetry.exe`. Put the binary on PATH. From your private directory, run `agent-telemetry init` or copy [local.json](../examples/local.json) to `agent-telemetry.json`. Select only agents you use.

```sh
agent-telemetry validate
agent-telemetry apply --dry-run
agent-telemetry apply --non-interactive
agent-telemetry serve
```

Start a fresh Claude Code, Codex CLI or OpenCode session. `apply` configures the shared OpenCode service through `~/.config/opencode/service.json` (`env.OTEL_EXPORTER_OTLP_ENDPOINT` and `env.OTEL_EXPORTER_OTLP_HEADERS`), so plain `opencode` sends telemetry after a service restart. `agent-telemetry opencode` remains available when you need an isolated standalone server and process environment without changing the shared service.

Run `agent-telemetry status --json` for queue bytes, pending batches, failed attempts, delivered records and last success. These are persisted counters, not a process liveness check. Run `agent-telemetry report` for local history, including model span summaries when connected. Allow time for agent flushing. A metric record is one metric descriptor and can contain multiple samples.

## Import existing sessions

`history --to <route>` writes to each named route in that route's own format:

| Route type | Receives |
|---|---|
| otlp | The agents' own OTel events (`user_prompt`, `api_request`, `tool_result`, `skill_activated`, `compaction`, Codex `codex.*`, OpenCode events), filtered like live data, for sessions that ended before live export started. They land in `otel.*` next to live data and carry `telemetry.source = history` |
| sqlite, duckdb | The same OTel log events in `gateway_batches` next to live imports, read through `gateway_logs`, plus session tables (`history_events`, and with `--details` `history_observations`) |
| clickhouse | Session tables (`history_events`, and with `--details` `history_observations`) for data OTel does not carry: folders, shell command classes, skill file references |

The gateway records when it first received live data from each agent in `.gateway/live-since.json`. OTel backfill skips any session that ended at or after that time, so no session is counted twice. A gateway installed before this file existed has no record: pass the first live time yourself, for example `--before 2026-12-19T10:20:55Z`, found with `SELECT min(Timestamp) FROM otel.otel_logs WHERE ResourceAttributes['host.name'] = '<device>'`. Sessions already sent are listed in `.gateway/history-sent.json` and are not sent again. OpenCode history uses the same OTel mapping as live data.

```sh
agent-telemetry history --to server --dry-run
agent-telemetry history --to server
```

### Session tables

Run this once before starting the gateway, or stop it first. Preview reads selected agents locally. Writing requires explicit database names. For the [local example](../examples/local.json) use

```sh
agent-telemetry history --dry-run
agent-telemetry history --to local
agent-telemetry report
```

For [all three databases](../examples/history.json) provision CLICKHOUSE_INGEST_PASSWORD and run the current server migration before importing.

```sh
agent-telemetry history --config history.json --dry-run --to local,analytics,archive
agent-telemetry history --config history.json --to local,analytics,archive
```

Open **Coding agents · Session history** in Grafana. The dashboard uses agents.history_events FINAL. Embedded databases expose history_events directly. History import does not require an OTLP endpoint or agent reconfiguration. It sends no raw messages, titles, file paths or tool arguments. Hashed session identifiers and precise event times still permit correlation. Treat the tables as private. History persists until explicitly managed by the owner, independently of the live batch retention window.

### History insights

For [local Grafana with DuckDB](../server/duckdb/README.md), use the local profile. For central Grafana, apply the current ClickHouse schema and ingest grants, then run `agent-telemetry history --config history.json --details --to archive`. Preview with `--dry-run`. The default history import omits observations. The optional flag adds project basenames, skill and tool names, classified commands, request sizes and recorded outcomes to `history_observations`. Labels may reveal private information. Only select trusted destinations. Omitting the flag later leaves previous observations intact.

- **Coding agents** (`/d/agents`) filters by agent and device and reads only `otel.otel_logs` and the OTel span views: sessions, prompts, requests, tokens, cache share, cost, tool, MCP and skill counts, latency. Backfilled history appears in it once sent to an OTLP route. Cache read share divides reads by reads plus writes plus uncached input.
- **Agent operations** reads only `otel.otel_logs`: MCP servers and tools, agent tools, skill activations, context pressure and long sessions. Missing outcomes are excluded from failure rates. Timing uses positive durations only. Claude MCP names come from `mcp_server.name` and `mcp_tool.name`, or from `tool_parameters` on data that bypassed the gateway.
- **Work patterns** counts distinct five-minute intervals with activity. Quiet hours describe recorded activity only. Estimated active time sums gaps up to five minutes within each session. Overlapping sessions can contribute simultaneously. Commands classify the leading executable from a fixed list. Skill file sizes come from the current installation and don't measure tokens or runtime. A file reference alone cannot confirm invocation.
- **Session history** summarizes the imported records. Reimport after changing versions. ClickHouse writes events and observations in separate batches. Retry a failed import to complete both. Embedded stores commit both in one transaction.
- **Coding agents · Session import** (`/d/agent-sessions`) holds the transcript and session-table panels that used to sit in Coding agents: data only the import has, such as working folders and classified commands. The local DuckDB profile keeps these session layouts as Coding agents and Agent operations.

The importer scans Claude projects, Codex sessions and archived_sessions, and OpenCode's SQLite message and session tables in read-only mode. It honors CLAUDE_CONFIG_DIR, CODEX_HOME and XDG_DATA_HOME. Newer OpenCode session rows take precedence over overlapping legacy rows. Select only unfiltered database routes. The agents restriction on each destination applies. Named event and signal filters target live telemetry and cannot be translated to these historical records.

Rerunning scans the source files again. Local upserts and ClickHouse replacement keys prevent duplicate counts for stable source IDs and line positions. This is an additive import. It does not reconcile deleted or rewritten source records. Stop the source agents for an exact cutoff. A partially written line or malformed record can prevent import. Retry after it is complete. A failed multi-store import may have committed earlier destinations. Rerun it to finish. Memory use grows with the number of normalized records.

Usage is agent-reported. Claude message IDs and Codex response IDs are counted once where available. The first Codex session header owns the file. Forks can repeat earlier activity. OpenCode counters are session totals attributed to the start date. User records can include generated messages. Do not infer invoices from these numbers.

## IT configuration

All commands accept `--config file.json`. Relative storage paths resolve beside that file. Provision the file as trusted administrator policy, with one writable private state directory per user. Apply as the user who runs the agents. Configure service environment credentials separately. The gateway never reads a .env file. Validate before applying. Unknown configuration keys fail validation.

[Hybrid example](../examples/hybrid.json) · [JSON Schema](../examples/schema.json)

| Key | Meaning |
|---|---|
| version, agents | Version 1 and a nonempty selection of claude, codex, opencode |
| device | Optional host.name alias. The real hostname is omitted by default |
| port, bufferMiB | IPv4 loopback port 14320, shared queue budget 256 MiB |
| events | Exact OTLP names across signals. Logs use eventName or event.name/event_name. Spans and metrics use name. Omit for all |
| attributes | String metadata under custom.*. Use literals or `${env:TEAM_NAME}` for non-sensitive labels. Never reference credentials |
| rules | Optional agent and event matches. add attaches custom attributes to records or metric data points |
| keep, redact | Keys to bring back from the sensitive default, and keys to drop. Redaction takes priority. Use custom.team to suppress that label |
| proxy | `hosts` an organization pins Claude Code telemetry to, and an optional `port` (3128). See [Proxy for pinned telemetry](proxy.md) |
| pii | Value filters: `off` disables built-ins (email, ip, home, token), `patterns` adds named regular expressions. See [Choose what is sent](customize.md) |
| destinations | Up to 16 unique named routes. Each may restrict agents, signals and events and add attributes or redact more fields |

Local types are sqlite and duckdb with path and retentionDays (30 by default, swept on writes approximately hourly). OTLP sends binary OTLP/HTTP to endpoint plus /v1/logs, /v1/traces and /v1/metrics with an optional bearer token from tokenEnv. Use TLS except on loopback. For Datadog, use an OTLP-enabled local Datadog Agent or configure a Collector exporter. Vendor-specific protocols have not been tested.

Direct clickhouse uses HTTP endpoint, user and passwordEnv. It writes sanitized batches to agents.gateway_batches with a 30-day TTL. Apply server migrations first. Use the Collector route for the standard otel tables and Grafana panels. Direct storage is optional. Selecting both intentionally stores two representations.

### Local DuckDB and company ClickHouse

Use a local DuckDB route for analytics and a direct ClickHouse route for company reporting at the same time. See [company.json](../examples/company.json).

Live telemetry is queued per route and filtered independently. A ClickHouse outage or rejected credential leaves the ClickHouse queue pending while DuckDB continues ingesting until the shared queue fills. Import existing sessions into both with:

```sh
agent-telemetry history --to local,company
```

Local backfill writes OTel-shaped events and session tables. Add `--details` to include labels and observations on both routes. ClickHouse gets live `agents.gateway_batches` and historical session tables. Use a Collector route for upstream `otel.*` tables. Make sure the service account has the configured password environment variable.

## Privacy and failure behavior

The Go client accepts authenticated loopback OTLP/HTTP JSON and protobuf including gzip. The receiver key is stored in .gateway and managed agent config. Do not share those files. Limit access to the current user. A local unattended service should run with a private home. Do not expose the port remotely.

The gateway discards log bodies, span events, links, status messages, exemplars and incoming resource/scope metadata. It keeps scalar attributes except content-like names (prompt, input, output, arguments, command, path, url, error and similar) and identity fields, and scrubs emails, IPs, home paths and tokens from the values and span names it keeps. [Choose what is sent](customize.md) lists the rule and how to keep or remove more. Kept attributes may still identify a session or leak application data. Review new emitters and custom labels before forwarding. This is not a general-purpose secret detector. Full transcripts are outside this pipeline. The legacy Python importer remains a separate sensitive-data opt-in workflow with its own credentials and retention.

A 200 acknowledges filtering and a durable SQLite transaction for every selected route. Independent workers retry failures with backoff. A restart resumes delivery. A crash after upstream acceptance can duplicate an export. Local tables deduplicate by batch ID. Use FINAL on direct ClickHouse reads. OTLP partial rejection retains the entire batch, so accepted records may be replayed. Failed batches retry indefinitely, including invalid credentials. Inspect status and the bounded .gateway/gateway.log. Restore the original target to drain inactive routes. New filters do not change previously queued data.

The budget counts payload plus an allowance per delivery. SQLite files, WAL and logs need additional space. A full shared queue returns 503 to all matching new traffic. Three active uploads are permitted, with 429 on saturation and a 4 MiB compressed and expanded limit per request. Agents may discard data on rejection or while the local receiver itself is down. Use an upstream persistent Collector queue for outages beyond the Collector.

## Local SQL

SQLite in WAL mode supports live readers. Without DuckDB the gateway only serves OTLP ingest routes and the CLI reads SQLite directly. DuckDB allows one writer process. Use the built-in report while running, then stop the gateway before opening DuckDB externally. Both engines expose the same views.

```sql
SELECT agent, name, count(*) AS points, max(sample) AS peak
FROM gateway_samples GROUP BY agent, name ORDER BY points DESC;

SELECT agent, name, count(*) AS calls, avg(duration_ms) AS mean_ms
FROM gateway_inference GROUP BY agent, name;

SELECT agent, name, count(*) AS events
FROM gateway_events GROUP BY agent, name;
```

gateway_spans contains all spans. gateway_inference selects Claude model requests and OpenCode LLM.stream spans. These are derived counts and durations. OpenCode exports logs and traces, with no native metrics observed. Codex request events appear in gateway_events. Log records are flattened at write time into `gateway_logs` for fast aggregation; `gateway_events` reads from it. Histogram details and original sanitized envelopes remain available via details and gateway_batches.payload. Respect metric temporality before adding counter values.

## Lifecycle

`install` registers startup using a Windows user logon task, Linux systemd user service, or macOS LaunchAgent, for the gateway and, when `proxy` is configured, for `agent-telemetry proxy`. Test foreground operation first. Services may lack environment variables available in a terminal. `uninstall` disables startup and removes the systemd unit or LaunchAgent file (Windows keeps the disabled task). Databases are not erased. Stop running processes before changing configuration. `apply` owns only what it writes: the Claude Code env keys carrying its receiver key, the Codex `[otel]` table whose `x-gateway-key` is its receiver key in any layout Codex rewrites it to, and the OpenCode service.json `env.OTEL_EXPORTER_OTLP_ENDPOINT` and `env.OTEL_EXPORTER_OTLP_HEADERS` pair when the headers carry its receiver key. Everything else in those files, including changes the agents make themselves, is kept. `restore` (with the original agents selected) removes what `apply` owns: Claude Code keys go back to their values in the adjacent `.gateway.bak` (written once, before the first apply), or are deleted if that file did not have them; owned OpenCode env keys are removed. Writes are atomic per file, not across files.

The gateway refuses unmanaged Codex OTEL blocks or conflicting Claude endpoints/headers. Keep existing managed policy intact. The [legacy client](client.md) remains available for SSH tunnels and transcript imports. Do not run two configurators against the same agent.

## Extending

Add a destination type to `internal/config` validation and the JSON Schema, implement Send and Close in a `sink.Sink`, register it in `sink.Open`, and add delivery, recovery, authentication and privacy tests. Keep credentials outside the batch. Prefer OTLP for additional remote systems. New agent support must include an isolated session test and evidence of each signal.

## Verification

| Check | Command | Where it ran |
|---|---|---|
| Unit and integration tests with the race detector | `make test` | macOS arm64, Linux amd64, Windows amd64 |
| Lint, vulnerability scan, Python compile | `make ci` | macOS arm64, CI |
| Live end-to-end against a real collector and ClickHouse | `make e2e` with the variables below | macOS arm64 against a remote stack over ssh, CI against the compose stack |
| Three agents in foreground sessions | logs and spans from all three, native metrics from Claude Code and Codex, OpenCode `LLM.stream` timing | Windows amd64 |
| History parity across SQLite, DuckDB and ClickHouse | `scripts/compare_history.py` from the database directory (Python 3.12, duckdb, `CLICKHOUSE_RO_PASSWORD`); `scripts/history_snapshot.py` counts distinct session IDs independently | Windows amd64 |

`make e2e` runs `e2e/` against a live server. It skips unless these are set:

| Variable | Value |
|---|---|
| `AGENT_TELEMETRY_E2E_OTLP` | Collector OTLP/HTTP base URL, e.g. `http://127.0.0.1:4318` |
| `AGENT_TELEMETRY_E2E_OTLP_TOKEN` | `OTLP_TOKEN` from `server/.env` |
| `AGENT_TELEMETRY_E2E_CLICKHOUSE` | ClickHouse HTTP URL, e.g. `http://127.0.0.1:8123` |
| `AGENT_TELEMETRY_E2E_CLICKHOUSE_USER` / `_PASSWORD` | `telemetry_ro` and `CLICKHOUSE_RO_PASSWORD` |
| `AGENT_TELEMETRY_E2E_INGEST_PASSWORD` | optional, `CLICKHOUSE_INGEST_PASSWORD`; adds the direct ClickHouse route and a history import |

The test builds the binary, runs `serve` with a unique `custom.run` label and `host.name = e2e`, sends Claude Code logs, spans and metrics, and waits for each in `otel.*`. It fails if a log body or a non-allowlisted attribute reaches the server. Rows it writes stay on that server under `host.name = e2e`.

Not yet verified: login-service restart on each OS, multi-user installs, and long outages at queue capacity.
