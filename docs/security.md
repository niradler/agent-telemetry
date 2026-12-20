# Security and privacy

## What is collected

- Live OTel: token counts, cost, model, latency, tool names and outcomes, events. Prompt text and tool arguments only
  with `--log-content` (and only if the agent's own policy allows it).
- Transcripts: everything in the agent's session files, including prompts, tool inputs and outputs, and file contents
  the agent read. Treat the server like the transcript folders themselves.

## Secrets

| Secret | Where |
|---|---|
| Server passwords and OTLP token | `server/.env` (generated, mode 600, gitignored) |
| Device config (endpoint, token, ingest password) | `~/.config/agent-telemetry/config.json` (mode 600) |
| Token for live telemetry | also `~/.config/agent-telemetry/relay/config.yaml` (mode 600); agent config files hold none |
| Agent auth header | the agent's own config (`~/.claude/settings.json`, `~/.codex/config.toml`) |
| Proxy CA key | `.gateway/proxy-ca.key` next to the gateway config (mode 600), see [proxy.md](proxy.md) |

Devices get only the OTLP token and the insert-only ingest password. They cannot read the data back.

## Network

All ports bind to 127.0.0.1 by default. Expose them only on a private network (Tailscale, WireGuard, SSH tunnel) or
behind TLS. See [server.md](server.md).
