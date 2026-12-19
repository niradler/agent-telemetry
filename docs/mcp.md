# MCP for agents (read-only)

Let your agents query their own history with the official MCP servers.

| Name | Server | Credentials |
|---|---|---|
| ClickHouse | [`mcp-clickhouse`](https://github.com/ClickHouse/mcp-clickhouse) (official, via `uvx`) | `telemetry_ro` / `CLICKHOUSE_RO_PASSWORD` |
| Grafana | [`grafana/mcp-grafana`](https://github.com/grafana/mcp-grafana) (official image) | a Viewer service-account token |

## ClickHouse

Create `~/.config/agent-telemetry/clickhouse-mcp.sh` (mode 700):

```sh
#!/bin/sh
export CLICKHOUSE_HOST=SERVER CLICKHOUSE_PORT=8123 CLICKHOUSE_SECURE=false \
       CLICKHOUSE_USER=telemetry_ro CLICKHOUSE_PASSWORD='<CLICKHOUSE_RO_PASSWORD>' CLICKHOUSE_DATABASE=agents
exec uvx --quiet mcp-clickhouse
```

## Grafana

In Grafana: Administration > Service accounts > add (role Viewer) > add token. Save it in
`~/.config/agent-telemetry/grafana-mcp.env` (mode 600):

```
GRAFANA_URL=http://SERVER:3001
GRAFANA_SERVICE_ACCOUNT_TOKEN=<token>
```

and create `~/.config/agent-telemetry/grafana-mcp.sh`:

```sh
#!/bin/sh
exec docker run --rm -i --network host --env-file "$HOME/.config/agent-telemetry/grafana-mcp.env" \
  grafana/mcp-grafana:latest -t stdio -disable-write -usage-stats disabled
```

`-usage-stats disabled` stops the image's anonymous reporting to Grafana Labs.

## Register

```bash
claude mcp add -s user agent-clickhouse -- ~/.config/agent-telemetry/clickhouse-mcp.sh
claude mcp add -s user agent-grafana -- ~/.config/agent-telemetry/grafana-mcp.sh
```

Codex (`~/.codex/config.toml`):

```toml
[mcp_servers.agent-clickhouse]
command = "/home/YOU/.config/agent-telemetry/clickhouse-mcp.sh"
startup_timeout_sec = 60
```
