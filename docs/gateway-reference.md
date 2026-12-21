# Gateway configuration and routing

[Setup and deployment choices](gateway.md) · [JSON schema](../examples/schema.json) · [Filtering](customize.md)

## Configuration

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

Local types are sqlite and duckdb with path and retentionDays (30 by default, swept on writes approximately hourly). OTLP sends binary OTLP/HTTP to endpoint plus /v1/logs, /v1/traces and /v1/metrics with an optional bearer token from tokenEnv. Use TLS except on loopback. For Datadog, use an OTLP-enabled local Datadog Agent or configure a Collector exporter.

Direct clickhouse uses HTTP endpoint, user and passwordEnv. It writes sanitized batches to agents.gateway_batches with a 30-day TTL. Apply server migrations first. Use the Collector route for the standard otel tables and Grafana panels. Direct storage is optional. Selecting both intentionally stores two representations.

## Storage and routing

The small build supports SQLite, OTLP and direct ClickHouse. For DuckDB use the full build with CGO enabled and a C/C++ compiler. See the [Windows toolchain](platforms/windows.md).

```sh
go build -trimpath -ldflags="-s -w" -o agent-telemetry ./cmd/agent-telemetry
```

SQLite supports concurrent readers. DuckDB holds an exclusive writer lock. Use the authenticated CLI report while the gateway owns DuckDB, or stop the gateway before opening it from another process. The HTTP report is only registered when a DuckDB destination is configured.

Each destination has its own delivery worker. A slow destination can accumulate retries while other destinations continue. All destinations share the queue budget. The [hybrid example](../examples/hybrid.json) demonstrates DuckDB, a collector and direct ClickHouse. For local DuckDB and a company ClickHouse destination, select just those two routes from the [history example](../examples/history.json). Set the company HTTPS endpoint and supply the password through the named environment variable. The [history example](../examples/history.json) targets three databases.

## History

`history --to <route>` writes to each named route in that route's own format:

| Route type | Receives |
|---|---|
| otlp | Reconstructed OTel events (`user_prompt`, `api_request`, `tool_result`, `skill_activated`, `compaction`, Codex `codex.*`, OpenCode events), filtered like live data, for sessions that ended before live export started. They land in `otel.*` next to live data and carry `telemetry.source = history` |
| sqlite, duckdb | The same OTel log events in `gateway_batches` next to live imports, read through `gateway_logs`, plus session tables (`history_events`, and with `--details` `history_observations`) |
| clickhouse | Session tables (`history_events`, and with `--details` `history_observations`) including optional observations with `--details` |

The first live receipt for each agent sets a cutoff in `.gateway/live-since.json`. The OTel export skips sessions ending at or after that cutoff. Set `--before` to an RFC 3339 timestamp to supply a different cutoff. The gateway records sent sessions by route in `.gateway/history-sent.json`. Choose `--details` before the first export if you need detailed labels.

Session tables include the full scan, independent of the OTel cutoff. Their retention is independent of the batch retention window. The importer writes to each named destination. A combined import with `--details` includes sensitive labels for every selected destination. Use separate invocations for different privacy requirements.

The importer scans Claude projects, Codex sessions and archived_sessions, and OpenCode's SQLite message and session tables in read-only mode. It honors CLAUDE_CONFIG_DIR, CODEX_HOME and XDG_DATA_HOME. Newer OpenCode session rows take precedence over overlapping legacy rows. Select only unfiltered database routes. The agents restriction on each destination applies. Named event and signal filters target live telemetry and cannot be translated to these historical records.

Rerunning scans the source files again. Local upserts and ClickHouse replacement keys prevent duplicate counts for stable source IDs and line positions. This is an additive import. It does not reconcile deleted or rewritten source records. Stop the source agents for an exact cutoff. A partially written line or malformed record can prevent import. Retry after it is complete. A failed multi-store import may have committed earlier destinations. Rerun it to finish. Memory use grows with the number of normalized records.

Usage is agent-reported. Claude message IDs and Codex response IDs are counted once where available. The first Codex session header owns the file. Forks can repeat earlier activity. OpenCode counters are session totals attributed to the start date. User records can include generated messages. Do not infer invoices from these numbers.

The event timestamp is `ts_ns` in nanoseconds. Arrival time is `received` in seconds. Imported logs have `event_source = 'history'`. OpenCode usage totals are grouped per session. Codex command and MCP execution records are separate from tool invocations.

## Privacy and failure behavior

The Go client accepts authenticated loopback OTLP/HTTP JSON and protobuf including gzip. The receiver key is stored in .gateway and managed agent config. Do not share those files. Limit access to the current user. A local unattended service should run with a private home. Do not expose the port remotely.

The gateway discards log bodies, span events, links, status messages, exemplars and incoming resource/scope metadata. It keeps scalar attributes except content-like names (prompt, input, output, arguments, command, path, url, error and similar) and identity fields, and scrubs emails, IPs, home paths and tokens from the values and span names it keeps. [Choose what is sent](customize.md) lists the rule and how to keep or remove more. Kept attributes may still identify a session or leak application data. Review new emitters and custom labels before forwarding. This is not a general-purpose secret detector. Full transcripts are outside this pipeline. The legacy Python importer remains a separate sensitive-data opt-in workflow with its own credentials and retention.

A 200 acknowledges filtering and a durable SQLite transaction for every selected route. Independent workers retry failures with backoff. A restart resumes delivery. A crash after upstream acceptance can duplicate an export. Local tables deduplicate by batch ID. Use FINAL on direct ClickHouse reads. OTLP partial rejection retains the entire batch, so accepted records may be replayed. Failed batches retry indefinitely, including invalid credentials. Inspect status and the bounded .gateway/gateway.log. Restore the original target to drain inactive routes. New filters do not change previously queued data.

The budget counts payload plus an allowance per delivery. SQLite files, WAL and logs need additional space. A full shared queue returns 503 to all matching new traffic. Three active uploads are permitted, with 429 on saturation and a 4 MiB compressed and expanded limit per request. Agents may discard data on rejection or while the local receiver itself is down. Use an upstream persistent Collector queue for outages beyond the Collector.

## SQL views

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

## End-to-end test

`make e2e` runs `e2e/` against a live server. It skips unless these are set:

| Variable | Value |
|---|---|
| `AGENT_TELEMETRY_E2E_OTLP` | Collector OTLP/HTTP base URL, e.g. `http://127.0.0.1:4318` |
| `AGENT_TELEMETRY_E2E_OTLP_TOKEN` | `OTLP_TOKEN` from `server/.env` |
| `AGENT_TELEMETRY_E2E_CLICKHOUSE` | ClickHouse HTTP URL, e.g. `http://127.0.0.1:8123` |
| `AGENT_TELEMETRY_E2E_CLICKHOUSE_USER` / `_PASSWORD` | `telemetry_ro` and `CLICKHOUSE_RO_PASSWORD` |
| `AGENT_TELEMETRY_E2E_INGEST_PASSWORD` | optional, `CLICKHOUSE_INGEST_PASSWORD`; adds the direct ClickHouse route and a history import |

The test builds the binary, runs `serve` with a unique `custom.run` label and `host.name = e2e`, sends Claude Code logs, spans and metrics, and waits for each in `otel.*`. It fails if a log body or a non-allowlisted attribute reaches the server. Rows it writes stay on that server under `host.name = e2e`.
