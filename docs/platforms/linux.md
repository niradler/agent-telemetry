# Linux

## Prerequisites

- Python 3.9+, systemd with user services (`systemctl --user`). For units to run without a login session, enable
  lingering: `loginctl enable-linger $USER`.
- For the tee proxy: Docker (preferred on Linux) or `mitmdump` (pipx install mitmproxy).
- For `--tunnel`: an ssh alias for the server that works without a prompt.

## What setup installs

| systemd user unit | Runs |
|---|---|
| `agent-telemetry-import.timer` | transcript shipper every 5 minutes (`journalctl --user -u agent-telemetry-import`) |
| `agent-telemetry-relay.service` | local relay on 127.0.0.1:14319, disk queue in `~/.config/agent-telemetry/relay/queue` |
| `agent-telemetry-tunnel.service` | ssh tunnel (with `--tunnel`) |
| `agent-telemetry-proxy.service` | tee proxy when run natively; with Docker it is the `agent-telemetry-proxy` compose project |

In a non-login shell, `systemctl --user` needs `XDG_RUNTIME_DIR=/run/user/$(id -u)`.

## Checks

Same as [macOS](macos.md#checks), with logs from `journalctl --user` or `docker logs agent-telemetry-proxy-otlp-tee-proxy-1`.

## Known issues

- 2026-12-19, Ubuntu 24.04: a shell started from inside an agent session inherits that session's variables; to test
  Claude Code telemetry from such a shell, unset `CLAUDE_CODE_*` session variables first.
- Verified on the server host itself (device on the same machine, no tunnel), Claude Code 2.1 and Codex 0.177.
