# agent-telemetry

[![Go Version](https://img.shields.io/github/go-mod/go-version/niradler/agent-telemetry)](https://go.dev/) [![License](https://img.shields.io/github/license/niradler/agent-telemetry)](./LICENSE) [![CI](https://img.shields.io/github/actions/workflow/status/niradler/agent-telemetry/ci.yml?branch=main)](https://github.com/niradler/agent-telemetry/actions/workflows/ci.yml)

Collect telemetry from Claude Code, Codex CLI and OpenCode on the machine where they run, strip anything private, and keep it locally, forward it to your observability stack, or both. An optional self-hosted server adds ClickHouse, an OpenTelemetry Collector and prebuilt Grafana dashboards.

```mermaid
flowchart LR
  A[Claude Code<br/>Codex CLI<br/>OpenCode] -- OTLP/HTTP<br/>loopback + key --> G[agent-telemetry serve<br/>privacy filter<br/>disk queue]
  G --> L[(SQLite / DuckDB)]
  G -- OTLP/HTTP --> C[OTel Collector]
  G -- HTTP --> K[(ClickHouse)]
  C --> K --> D[Grafana]
  H[existing sessions on disk] -- agent-telemetry history --> L & K
```

## Getting started

Build from source with Go 1.27.5 or newer, CGO enabled and a C compiler (DuckDB is linked statically; Windows needs UCRT MinGW-w64, see [Windows](docs/platforms/windows.md)).

```bash
git clone https://github.com/niradler/agent-telemetry && cd agent-telemetry
make build        # or: go build -o agent-telemetry ./cmd/agent-telemetry
```

For a [small SQLite-only build and live SQL queries](docs/gateway.md#small-local-installation), use the local setup guide.

Put the binary on PATH, then work from a private directory outside the repository:

```bash
agent-telemetry init              # writes agent-telemetry.json
agent-telemetry apply --dry-run   # shows the Claude Code / Codex settings it will change
agent-telemetry apply
agent-telemetry serve             # or: agent-telemetry install, to start at login
```

Start a fresh Claude Code, Codex CLI or OpenCode session (plain `opencode` after `apply`), then:

```bash
agent-telemetry status            # per-route delivered, pending, failures
agent-telemetry report            # local history and model request summary
```

Already have sessions on disk? Import their counters once: `agent-telemetry history --dry-run`, then `agent-telemetry history --to local`.

## Features

| Agent | Logs | Traces | Native metrics |
|---|---|---|---|
| Claude Code | Yes | Yes | Yes |
| Codex CLI | Yes | Yes | Yes |
| OpenCode | Yes | Yes | Derived from span counts and durations |

- **Private by default.** Log bodies, span events, links and incoming resource attributes are dropped; prompt, input, output, argument and identity attributes are dropped, and emails, IPs, home paths and tokens are scrubbed from the rest. [Choose what is sent](docs/customize.md) shows how to keep or remove more. Per-route `redact` removes more. Details: [privacy and failure behavior](docs/gateway.md#privacy-and-failure-behavior).
- **Durable delivery.** Each request is filtered, then committed to a SQLite queue for every selected route before the agent gets a 200. Per-route workers retry with backoff and resume after a restart.
- **Routes.** SQLite for live SQL, DuckDB for analytics, OTLP/HTTP for any collector, direct ClickHouse. Each route can select agents, signals and named events, and add or redact attributes.
- **History import.** Claude Code projects, Codex sessions and OpenCode's database become usage rows (tokens, tools, prompts) with hashed session ids and no conversation text.
- **Background service.** `install` registers a macOS LaunchAgent, a Linux systemd user unit or a Windows logon task under the current user.
- **Reversible agent config.** `apply` changes only the keys it owns, marked by its receiver key; `restore` removes them and keeps every other change, including the agents' own.

Configuration reference: [docs/gateway.md](docs/gateway.md) · [local example](examples/local.json) · [hybrid example](examples/hybrid.json) · [JSON Schema](examples/schema.json) · [storage choices](docs/storage.md)

### Optional server

On a Docker host with Bash and OpenSSL:

```bash
cd server && ./setup.sh     # generates server/.env, starts the stack, applies the schema
```

Point a gateway route at the collector with `OTLP_TOKEN` from `server/.env` (see the [hybrid example](examples/hybrid.json)) and open Grafana on port 3001. Running and exposing the server: [docs/server.md](docs/server.md).

### Python client (tunnels and full transcripts)

`client/agent-telemetry` is the original device CLI. It manages an ssh tunnel to the server, a local relay with a disk queue, a transcript shipper for full session text (Claude Code, Codex, Gemini CLI, Qwen Code) It can run next to the Go gateway on the same device: `setup --gateway` leaves agent OTLP settings to the gateway and keeps the relay, tunnel and transcripts ([details](docs/client.md#with-the-go-gateway)). See [docs/client.md](docs/client.md) and, for agents setting up a device, [AGENTS.md](AGENTS.md).

### Docs

| Doc | What |
|---|---|
| [docs/gateway.md](docs/gateway.md) | Go gateway setup, configuration, privacy, local SQL, verification |
| [docs/architecture.md](docs/architecture.md) | Components, data flow, what each agent sends |
| [docs/server.md](docs/server.md) | Running the server, exposing it safely, upgrades, retention |
| [docs/client.md](docs/client.md) | Python client setup, transcript folders, uninstall |
| [docs/platforms/](docs/platforms/) | macOS, Linux and Windows specifics and known issues |
| [docs/agents.md](docs/agents.md) | Per-agent support and what gets configured |
| [docs/data-model.md](docs/data-model.md) · [docs/queries.md](docs/queries.md) | Tables, views and example queries |
| [docs/mcp.md](docs/mcp.md) | Read-only ClickHouse and Grafana MCP access for agents |
| [docs/security.md](docs/security.md) | What is collected, where secrets live, network exposure |
| [docs/proxy.md](docs/proxy.md) | Keep a copy of telemetry an organization policy sends elsewhere |

## Contributing

```bash
make ci        # what CI runs: golangci-lint, go test -race, govulncheck, Python 3.9 compile
make e2e       # live test against a running server, see docs/gateway.md#verification
gh workflow run ci.yml --ref BRANCH   # GitHub Actions on Linux, macOS, Windows plus e2e; manual only
scripts/release.sh --version vX.Y.Z  # all five release binaries on a macOS arm64 host with Docker
```

Layout: `cmd/agent-telemetry` is the CLI; `internal/` holds `config`, `pipeline` (privacy filter), `gateway` (receiver and queue), `sink`, `history`, `agentconfig`, `service`, `report`, `store`, `state`; `e2e/` is the live test; `server/` is the Docker stack; `client/` is the Python CLI. Platform-specific behavior is documented in `docs/platforms/` under "Known issues", with the date and version it was seen on. Never commit secrets, hostnames or personal paths.

## License

[MIT](LICENSE)
