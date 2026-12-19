# macOS

## Prerequisites

- Python 3.9+ (`python3 --version`; Xcode Command Line Tools provide it).
- For the tee proxy: `brew install mitmproxy`. On macOS the proxy runs natively, not in Docker, because Docker Desktop
  host networking is unreliable and the proxy must listen on the Mac's 127.0.0.1.
- For `--tunnel`: an ssh alias for the server that works without a prompt: `ssh -o BatchMode=yes HOST true`.

## What setup installs

| launchd agent | Runs |
|---|---|
| `io.agent-telemetry.import` | transcript shipper every 5 minutes (log `~/Library/Logs/agent-telemetry-import.log`) |
| `io.agent-telemetry.tunnel` | ssh tunnel, local 14318 / 18123 / 13001 to server 4318 / 8123 / 3001 (log `...-tunnel.log`) |
| `io.agent-telemetry.proxy` | tee proxy on 127.0.0.1:3128 (log `...-proxy.log`) |

Check them with `launchctl list | grep agent-telemetry`.

## Typical setup

```bash
gh repo clone <owner>/agent-telemetry ~/Documents/projects/agent-telemetry   # or git pull
cd ~/Documents/projects/agent-telemetry/client
lsof -iTCP:14318 -iTCP:18123 -iTCP:13001 -iTCP:3128 -sTCP:LISTEN   # should print nothing
./agent-telemetry setup --server-ssh HOST --server-dir PATH/TO/server --tunnel \
  --device mac --agents claude,codex --log-content [--tee-hosts host1,host2] [--force]
./agent-telemetry status
```

## Checks

1. `status` shows tunnel up, OTLP ok, ingest ok, and tee up if configured.
2. Start a new Claude Code session and send one prompt. On the server:
   `SELECT SpanName, count() FROM otel.otel_traces WHERE ResourceAttributes['host.name'] = 'mac' AND Timestamp > now() - INTERVAL 15 MINUTE GROUP BY 1`
   and the same on `otel.otel_metrics_sum` (`TimeUnix`).
3. With the tee proxy: `grep upstream ~/Library/Logs/agent-telemetry-proxy.log | tail` shows `-> 200`.
4. `./agent-telemetry import`, then on the server `SELECT max(ts) FROM agents.transcript_events WHERE host = 'mac'`.
5. Grafana at http://127.0.0.1:13001.

If the tee proxy cannot start, run `./agent-telemetry setup --tee-hosts ''` right away: with `HTTPS_PROXY` set and no
proxy listening, Claude Code's non-Anthropic traffic fails.

## Known issues

- None recorded yet. The macOS path (launchd, native proxy, tunnel) has not been verified on a Mac; the first device to
  do so should record results here.
