# Linux

See the [Go gateway](../gateway.md). The Go integration suite passed in Linux amd64 Docker. User login and agent sessions on Linux still need verification.

## Python client prerequisites

- Python 3.9+, systemd with user services (`systemctl --user`). For units to run without a login session, enable
  lingering: `loginctl enable-linger $USER`.
- For `--tunnel`: an ssh alias for the server that works without a prompt.

## What setup installs

| systemd user unit | Runs |
|---|---|
| `agent-telemetry-import.timer` | transcript shipper every 5 minutes (`journalctl --user -u agent-telemetry-import`) |
| `agent-telemetry-relay.service` | local relay on 127.0.0.1:14319, disk queue in `~/.config/agent-telemetry/relay/queue` |
| `agent-telemetry-tunnel.service` | ssh tunnel (with `--tunnel`) |

In a non-login shell, `systemctl --user` needs `XDG_RUNTIME_DIR=/run/user/$(id -u)`.

## Checks

Same as [macOS](macos.md#checks), with logs from `journalctl --user`. The gateway's [proxy](../proxy.md) runs as
`agent-telemetry-proxy.service`.

## Known issues

- 2026-12-20, Ubuntu 24.04 (server host), agent-telemetry v0.3.0 (linux-amd64), Claude Code 2.1.346: replaced the
  Docker mitmproxy with the gateway's `proxy` command, running as `agent-telemetry-proxy.service`. A fresh `claude -p`
  session sent its pinned logs and metrics through it (upstream `200`), and the server received its `user_prompt`, 58
  log events and 4 `claude_code.*` metrics with `host.name = box` and no `user.email`.

- 2026-12-19, Ubuntu 24.04: a shell started from inside an agent session inherits that session's variables; to test
  Claude Code telemetry from such a shell, unset `CLAUDE_CODE_*` session variables first.
- Verified on the server host itself (device on the same machine, no tunnel), Claude Code 2.1 and Codex 0.177.
- 2026-12-19, Ubuntu 24.04, otelcol-contrib 0.142.0 (linux_amd64), Claude Code 2.1.353, Codex 0.177.4: verified the
  local relay as a systemd user unit (download and checksum, `validate`, `enable --now`), the Docker mitmproxy
  proxy recreated with the relay as its target, and a live Codex prompt arriving with `host.name = box`. Disk queue check:
  data sent to a relay whose upstream was down survived a relay shutdown and arrived after restart, with `host.name`
  added by the relay.
- 2026-12-20, Ubuntu 24.04 (server host), agent-telemetry v0.1.0 release binary (linux-amd64), Claude Code 2.1, Codex
  0.177: replaced the direct-to-relay setup with the gateway. `setup --gateway`, then gateway `apply` and `install`
  (systemd user unit `agent-telemetry-gateway.service`) with routes `local` (SQLite) and `box` (OTLP to the relay on
  127.0.0.1:14319). A Codex prompt delivered 950 batches (860 spans, 20 logs, 65 metric points with `host.name = box`),
  Claude Code traces went through the gateway, and history import wrote 130,513 records with the service stopped.
  Claude Code logs and metrics still arrive through the proxy because organization-managed settings pin their
  endpoints.
