# Architecture

## Server (`server/docker-compose.yml`)

| Service | Port | Role |
|---|---|---|
| `clickhouse` | 8123 HTTP (`BIND_ADDR`), 9000 native (127.0.0.1) | Storage: `otel` (live OTel) and `agents` (transcripts and views) |
| `otel-collector` | 4317 gRPC, 4318 HTTP (`BIND_ADDR`) | OTLP ingest with bearer-token auth, writes to ClickHouse |
| `grafana` | 3001 (`GRAFANA_BIND_ADDR`) | Dashboard "Coding agents", provisioned from `server/grafana/` |

ClickHouse users:

| User | Rights | Used by |
|---|---|---|
| `CLICKHOUSE_USER` (admin) | all | collector, migrations |
| `telemetry_ro` | SELECT on `agents`, `otel` | Grafana, MCP |
| `telemetry_ingest` | INSERT on `agents.transcript_events` | device importers |

## Client (per device)

| Piece | What |
|---|---|
| `client/agent-telemetry` | setup, status, import, uninstall |
| `client/import_transcripts.py` | reads transcript folders, sends rows tagged with the device name; incremental and idempotent |
| importer timer | systemd user timer (Linux) or launchd agent (macOS), every 5 minutes |
| local relay | `otelcol-contrib` on 127.0.0.1:14319 (launchd or systemd). Agents send here; it forwards to the server with the token and queues on disk while the server is down |
| `client/proxy/` | optional tee proxy (mitmproxy), see [tee-proxy.md](tee-proxy.md) |

## Two data paths

1. **Live OTel** from each agent, through the local relay: metrics, events and traces. Good for live dashboards,
   latency, cost per request. An outage of the server or tunnel delays it while the relay's disk queue has room.
   Data the agents send while the relay itself is down, or the last few seconds before a hard kill, can be lost.
2. **Transcripts** from disk: every message, tool call and result, plus Claude Code's own per-session cost.
   This is the complete record. It covers history from before setup and data that OTel redacts or never sends.
   The files are their own buffer: the importer saves a file's offset only after its rows are inserted.

Both carry the device name (`host` column in `agents.*`, `host.name` resource attribute in OTel), and they join on the
session id (`SpanAttributes['session.id']` for Claude Code).
