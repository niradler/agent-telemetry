# Client

`client/agent-telemetry` is a single stdlib Python 3 script. It works on Linux and macOS; see [platforms/](platforms/) for per-OS details.

## Setup

With ssh access to the server (no secrets to copy):

```bash
./agent-telemetry setup --server-ssh HOST --server-dir PATH/TO/server --tunnel --device NAME
```

Or with explicit values:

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
| `--gateway` | leave Claude Code and Codex OTLP settings to the [Go gateway](gateway.md); keeps the relay, tunnel, importer and tee proxy (`--no-gateway` reverts) |
| `--server-ssh HOST` | ssh alias of the server |
| `--server-dir DIR` | the server's `server/` folder; token and ingest password are read from its `.env` over ssh |
| `--tunnel` | keep a persistent ssh tunnel (launchd or systemd) to `--server-ssh` and send through it (local ports 14318, 18123, 13001) |
| `--dry-run` | show what would change |

Setup re-runs safely: it keeps earlier answers in `~/.config/agent-telemetry/config.json` and only changes what you pass.
Every edited file is backed up once as `<file>.bak-agent-telemetry`.

## Local relay

Setup runs an OpenTelemetry Collector (`otelcol-contrib`, the server's version) on `127.0.0.1:14319` and points every
agent and the tee proxy at it. It forwards to `--otlp-endpoint` with the token, retries forever, and keeps unsent data
in a disk queue (`~/.config/agent-telemetry/relay/queue`), so a server outage, a dropped tunnel or a reboot of either
side only delays live telemetry. Agent config files no longer hold the token. The relay also sets `host.name` to the device name on any data that
lacks it (Gemini CLI, Qwen Code, tee copies).

Setup uses `otelcol-contrib` from `PATH` if it is the pinned version; otherwise it downloads the official release for the OS and
CPU from GitHub, checks it against the release checksums, and installs it to `~/.config/agent-telemetry/bin`.
`status` shows whether the relay is up and the queue's size on disk.

## macOS

launchd jobs cannot read files under `~/Documents`, `~/Desktop` or `~/Downloads` (macOS privacy protection), so a job
started from a repo clone there hangs silently. On macOS, setup copies `import_transcripts.py` and `proxy/tee_otlp.py`
to `~/.config/agent-telemetry/bin` and the launchd jobs run those copies. Re-run `agent-telemetry setup` after
`git pull` to refresh them. For the same reason, keep `--extra-root` folders outside those three locations.

## With the Go gateway

Run the Python client in gateway mode first, then let the gateway configure the agents and forward to the relay:

```bash
./agent-telemetry setup --gateway          # removes its own Claude OTLP keys and Codex [otel] block, keeps tee env
agent-telemetry-gateway apply --config ~/.config/agent-telemetry/gateway/agent-telemetry.json
```

Gateway route `{"name": "box", "type": "otlp", "endpoint": "http://127.0.0.1:14319"}` sends to the relay, which adds
the token, queues on disk and forwards through the tunnel, so the gateway needs no credential in its environment.
Live prompt text and tool details stop (the gateway strips them); the transcript importer still ships full sessions.
Re-running Python setup keeps the gateway's keys, but it rewrites `settings.json`, so `agent-telemetry-gateway restore`
then refuses until you review the file.

## Extra transcript folders

Ship transcripts copied from another machine (a backup, an rsync target) under that machine's name:

```bash
./agent-telemetry setup --extra-root claude:~/backups/laptop/.claude/projects:laptop   # every 5 minutes from now on
./agent-telemetry import --full --root codex:/mnt/old/.codex/sessions:old-mac           # one-off
```

Missing folders are skipped, so you can register a sync target before it exists.

## Status and uninstall

```bash
./agent-telemetry status      # config, relay, OTLP and ingest checks, tee proxy state
./agent-telemetry uninstall   # removes agent config it added, timers, proxy; keeps ~/.config/agent-telemetry
```
