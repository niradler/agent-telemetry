# agent-telemetry

Collect metrics, traces and full session transcripts from your coding agents (Claude Code, Codex, Gemini CLI, Qwen Code)
on every device into one self-hosted stack: ClickHouse for storage, an OpenTelemetry Collector for ingest, Grafana for
dashboards, and read-only MCP access so agents can query their own history.

```
agents ─► local relay (disk queue) ─┐  OTLP (metrics, logs, traces, bearer token)
                                    ├──────────────────────────► OTel Collector ─┐
transcripts on disk ─► importer ────┘  insert-only user                          ├─► ClickHouse ─► Grafana, MCP
                                       ────────────────────────► ClickHouse HTTP ┘
```

- **server/**: run once on an always-on machine. `./setup.sh` generates secrets, starts the stack, applies the schema.
- **client/**: run on every device. `agent-telemetry setup` takes the server address and token, configures each agent,
  runs a local relay that queues live telemetry on disk while the server is unreachable, ships transcripts every 5 minutes, and can run a local tee proxy for agents whose telemetry is pinned elsewhere.

No secrets live in this repo. Server secrets are generated into `server/.env`; device settings go to
`~/.config/agent-telemetry/config.json` (mode 600).

## Quick start

On the server:

```bash
git clone <this repo> && cd agent-telemetry/server
./setup.sh                      # prints the values devices need
```

On each device, if you can ssh to the server (secrets are read over ssh, traffic goes through a managed tunnel):

```bash
cd agent-telemetry/client
./agent-telemetry setup --server-ssh SERVER --server-dir PATH/TO/agent-telemetry/server --tunnel --device laptop
./agent-telemetry status
```

Or pass `--otlp-endpoint`, `--otlp-token` and `--ingest-password` directly. Agents setting up a device: read
[AGENTS.md](AGENTS.md) first.

Open Grafana at `http://SERVER:3001` (dashboard "Coding agents").

## Docs

| Doc | What |
|---|---|
| [docs/architecture.md](docs/architecture.md) | Components, data flow, what each agent sends |
| [docs/server.md](docs/server.md) | Running the server, exposing it to devices safely, upgrades, retention |
| [docs/client.md](docs/client.md) | Device setup options, extra transcript folders, uninstall |
| [docs/platforms/](docs/platforms/) | macOS and Linux specifics, checks, known issues |
| [docs/agents.md](docs/agents.md) | Per-agent support and what gets configured |
| [docs/tee-proxy.md](docs/tee-proxy.md) | Keep a copy of telemetry that an organization policy sends elsewhere |
| [docs/data-model.md](docs/data-model.md) | Tables and views |
| [docs/queries.md](docs/queries.md) | Example queries and insights |
| [docs/mcp.md](docs/mcp.md) | ClickHouse and Grafana MCP servers for agents |
| [docs/security.md](docs/security.md) | What is collected, where secrets live, network exposure |
