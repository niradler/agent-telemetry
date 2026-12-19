# Client

`client/agent-telemetry` is a single stdlib Python 3 script. It works on Linux and macOS.

## Setup

```bash
./agent-telemetry setup --otlp-endpoint http://SERVER:4318 --otlp-token TOKEN --ingest-password PASS --device NAME
```

| Option | Meaning |
|---|---|
| `--otlp-endpoint` | collector OTLP/HTTP URL |
| `--otlp-token` | server `OTLP_TOKEN` |
| `--ingest-password` | server `CLICKHOUSE_INGEST_PASSWORD`; omit to send only live OTel, no transcripts |
| `--ingest-url` | ClickHouse HTTP URL (default: same host, port 8123) |
| `--device` | name for this device in the data (default: hostname) |
| `--agents` | `claude,codex,gemini,qwen` (default: whatever is installed) |
| `--log-content` | include prompt text and tool details in OTel data (off by default) |
| `--tee-hosts` | telemetry hosts to copy through the local tee proxy, see [tee-proxy.md](tee-proxy.md) |
| `--extra-root AGENT:PATH[:DEVICE]` | another transcript folder to ship, repeatable |
| `--force` | replace an existing Codex `[otel]` table that this tool did not write |
| `--dry-run` | show what would change |

Setup re-runs safely: it keeps earlier answers in `~/.config/agent-telemetry/config.json` and only changes what you pass.
Every edited file is backed up once as `<file>.bak-agent-telemetry`.

## Extra transcript folders

Ship transcripts copied from another machine (a backup, an rsync target) under that machine's name:

```bash
./agent-telemetry setup --extra-root claude:~/backups/laptop/.claude/projects:laptop   # every 5 minutes from now on
./agent-telemetry import --full --root codex:/mnt/old/.codex/sessions:old-mac           # one-off
```

Missing folders are skipped, so you can register a sync target before it exists.

## Status and uninstall

```bash
./agent-telemetry status      # config, OTLP and ingest checks, tee proxy state
./agent-telemetry uninstall   # removes agent config it added, timers, proxy; keeps ~/.config/agent-telemetry
```
