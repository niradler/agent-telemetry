# macOS

See the [Go gateway](../gateway.md). Verified on macOS 15 (2026-12-20): build, `apply`, `install` as a LaunchAgent,
restart, a relay outage and history import, with the gateway forwarding to the Python client's relay
([With the Go gateway](../client.md#with-the-go-gateway)). Build it into `~/.config/agent-telemetry/bin` and keep its
JSON config outside `~/Documents`:

```bash
go build -trimpath -ldflags="-s -w" -o ~/.config/agent-telemetry/bin/agent-telemetry-gateway ./cmd/agent-telemetry
```

## Python client prerequisites

- Python 3.9+ (`python3 --version`; Xcode Command Line Tools provide it).
- For `--tunnel`: an ssh alias for the server that works without a prompt: `ssh -o BatchMode=yes HOST true`.

## What setup installs

| launchd agent | Runs |
|---|---|
| `io.agent-telemetry.import` | transcript shipper every 5 minutes (log `~/Library/Logs/agent-telemetry-import.log`) |
| `io.agent-telemetry.relay` | local relay on 127.0.0.1:14319, disk queue in `~/.config/agent-telemetry/relay/queue` (log `...-relay.log`) |
| `io.agent-telemetry.tunnel` | ssh tunnel, local 14318 / 18123 / 13001 to server 4318 / 8123 / 3001 (log `...-tunnel.log`) |

Check them with `launchctl list | grep agent-telemetry`.

## Typical setup

```bash
gh repo clone <owner>/agent-telemetry ~/Documents/projects/agent-telemetry   # or git pull
cd ~/Documents/projects/agent-telemetry/client
lsof -iTCP:14318 -iTCP:14319 -iTCP:18123 -iTCP:13001 -iTCP:3128 -sTCP:LISTEN   # should print nothing
./agent-telemetry setup --server-ssh HOST --server-dir PATH/TO/server --tunnel \
  --device mac --agents claude,codex --log-content [--force]
./agent-telemetry status
```

## Checks

1. `status` shows relay up, tunnel up, OTLP ok, ingest ok.
2. Outage test: `launchctl bootout gui/$(id -u)/io.agent-telemetry.tunnel`, run one agent prompt, wait a few minutes,
   `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/io.agent-telemetry.tunnel.plist`. The prompt's events
   reach the server with their original timestamps.
3. Start a new Claude Code session and send one prompt. On the server:
   `SELECT SpanName, count() FROM otel.otel_traces WHERE ResourceAttributes['host.name'] = 'mac' AND Timestamp > now() - INTERVAL 15 MINUTE GROUP BY 1`
   and the same on `otel.otel_metrics_sum` (`TimeUnix`).
4. With the gateway [proxy](../proxy.md): `grep upstream ~/.config/agent-telemetry/gateway/.gateway/proxy.log | tail`
   shows `"status":200`.
5. `./agent-telemetry import`, then on the server `SELECT max(ts) FROM agents.transcript_events WHERE host = 'mac'`.
6. Grafana at http://127.0.0.1:13001.

If the proxy cannot start, remove `proxy` from the gateway config and run `apply` right away: with `HTTPS_PROXY` set
and no proxy listening, Claude Code's non-Anthropic traffic fails.

## Known issues

- 2026-12-20, macOS 27.3, agent-telemetry v0.3.0, Claude Code 2.1.353, Codex 0.179: replaced mitmproxy with the
  gateway's `proxy` command (`client/agent-telemetry setup`, then gateway `apply` and `install`). A fresh
  `claude -p` session sent its pinned logs and metrics through the proxy (upstream `200` in `.gateway/proxy.log`), and
  the server received `user_prompt`, `api_request` and `claude_code.*` metrics with `host.name = mac` and no
  `user.email` or prompt text. Caveats:
  - Claude Code and Codex rewrite their own settings files (preferences, plugins), so `apply` and `restore` refuse with
    "changed since the last apply" afterwards. Codex 0.179 also dropped the gateway's `# BEGIN agent-telemetry gateway`
    markers and expanded `[otel]` into sub-tables, so `apply` refuses Codex until that block is removed by hand.
    Fixed in v0.3.1: `apply` and `restore` own keys by receiver key instead of a file fingerprint.
  - Claude Code processes started before the switch still trust only the old CA; restart them, or their pinned
    telemetry fails the TLS handshake (`client TLS handshake failed` in `.gateway/proxy.log`).

- 2026-12-20, macOS 27.3, mitmproxy 12.3.1 (Homebrew cask): after the OS update and reboot, Gatekeeper blocked the
  quarantined `mitmproxy.app` until someone clicked Open, so port 3128 stayed down and Claude Code's non-Anthropic
  traffic failed. The gateway's built-in `proxy` command replaces mitmproxy; `client/agent-telemetry setup` removes the
  old `io.agent-telemetry.proxy` job.

- 2026-12-20, macOS 15, agent-telemetry v0.1.0: copying a new gateway binary over the installed one with `cp` makes
  macOS kill it on every start (exit 137, SIGKILL) because the code-signature cache still points at the old file.
  Copy it next to the target and `mv -f` it into place, then `launchctl kickstart -k gui/$(id -u)/agent-telemetry-gateway`.
- 2026-12-19, macOS 15: launchd jobs cannot read files under `~/Documents`; a mitmproxy addon that lived in a repo
  clone there hung every proxied connection, and the importer never exited. Setup now runs copies from
  `~/.config/agent-telemetry/bin`.
- 2026-12-19, macOS 15, Claude Code 2.1.353, Codex 0.179, mitmproxy 12.3.1, otelcol-contrib 0.142.0: verified tunnel,
  relay, mitmproxy proxy and importer. Events produced while the tunnel was down for 3 minutes, and across a relay restart,
  arrived with `host.name = mac` once it came back.
- 2026-12-20, macOS 15, Go 1.27.5, Claude Code 2.1.353, Codex 0.179: gateway LaunchAgent verified end to end
  (`go test -race` passed; Codex logs, metrics and traces and Claude traces reached the server with
  `host.name = mac`; 9 batches queued during a relay outage drained once it came back). Caveats:
  - The LaunchAgent plist carries no environment, so a route with `tokenEnv` or `passwordEnv` fails validation under
    launchd and the job restarts in a loop. Send to the relay (`http://127.0.0.1:14319`), which holds the token.
  - `install` fails when the job is already loaded: `launchctl bootout gui/$(id -u)/agent-telemetry-gateway` first.
  - launchd cannot run a binary or read a config under `~/Documents`; use `~/.config/agent-telemetry`.
  - Organization-managed Claude Code settings that pin per-signal endpoints override the gateway for those signals.
- 2026-12-20, macOS 15, agent-telemetry v0.2.0, Claude Code desktop: with organization-pinned endpoints, the proxy's copy
  went through the relay straight to the server, unfiltered (prompts, `tool_parameters`, `user.email`). In gateway mode
  the copy now goes to the gateway's Claude receiver. Verified: after re-running `client/agent-telemetry setup`, Mac
  events on the server carry no prompt, `tool_parameters` or `user.email`, and an MCP call arrives as
  `mcp_server.name = ccd_turn`, `mcp_tool.name = update_plan` within a minute. The service name becomes `claude-code`.
  - `history` needs the gateway stopped: `launchctl bootout gui/$(id -u)/agent-telemetry-gateway`, then
    `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/agent-telemetry-gateway.plist`.
