# Choose what is sent

The gateway forwards the agents' own OpenTelemetry: the same event names and attributes Claude Code, Codex and OpenCode emit. Every record passes the same filter on its way to each route, live or [backfilled from history](gateway.md#import-existing-sessions). Edit `agent-telemetry.json`, run `agent-telemetry validate`, and restart the gateway. New rules apply to new records only. Queued and already delivered data keep the old shape.

## Default behaviour

| Part of a record | Default |
|---|---|
| Log bodies, span events, links, exemplars, status messages, incoming resource and scope metadata | Dropped |
| Scalar attributes (string, int, double, bool) up to 256 characters | Kept |
| Attributes whose last name segment (after `.` or `_`, ignoring a trailing index like `.0`) is a content word: `prompt`, `messages`, `instructions`, `input`, `output`, `response`, `result`, `args`, `arguments`, `parameters`, `text`, `content`, `command`, `body`, `message`, `error`, `toolCalls`, `object`, `reasoning`, `value`, `values`, `context`, `preview`, `reason`, `origin`, `query`, `url`, `address`, `path`, `cwd`, `stdout`, `stderr`, `argv`, `stacktrace`, `email` | Dropped. Examples: `prompt_text`, `system_prompt_preview`, `ai.response.toolCalls`, `input.value`, `file_path`, `server.address` |
| Identity: anything under `user.`, `enduser.` or `organization.`, and names ending in `account_id` or `account_uuid` | Dropped |
| Names that look like credentials (`password`, `secret`, `token`, `api_key`, `authorization`, `cookie`, ...) | Always dropped, even when listed in `keep` |
| `tool_parameters` | Dropped. `mcp_server_name`, `mcp_tool_name`, `skill_name` and `subagent_type` inside it are kept as `mcp_server.name`, `mcp_tool.name`, `skill.name` and `agent_type` |
| Values that match a PII filter, and span names | Replaced with `[pii:<filter>]` |
| `vcs.ref.head.name` (git branch) | Kept. Add it to `redact` if branch names can carry customer or ticket names |
| `service.name`, `host.name` | Set by the gateway. `host.name` is `device` from the config, never the real hostname |

The rule lives in [pipeline.go](../internal/pipeline/pipeline.go). The [live e2e test](../e2e/) fails if a log body or `user.email` reaches the server.

## Settings

| Key | Where | Effect |
|---|---|---|
| `events` | top level, route | Forward only these event or span names. Omit for all |
| `redact` | top level, route | Drop these attribute keys. Wins over everything else |
| `keep` | top level | Bring back a key the default rule drops, for example `prompt` for a private archive. Credential-like names stay dropped |
| `pii.off` | top level | Turn off built-in value filters: `email`, `ip` (IPv4 and IPv6), `home` (`/Users/<name>`, `/home/<name>`, `C:\Users\<name>`), `token` (`sk-`, `sk_live_`, `ghp_`, `github_pat_`, `glpat-`, `xoxb-`, `AKIA`, `AIza`, `npm_`, `Bearer ...`, JWTs, private key headers). A custom pattern that matches empty text is rejected |
| `pii.patterns` | top level | Add named regular expressions ([RE2 syntax](https://github.com/google/re2/wiki/Syntax)). A match becomes `[pii:<name>]` |
| `agents`, `signals` | route | Send a route only some agents or signals |
| `attributes` | top level, route | Add your own `custom.*` labels |
| `rules` | top level | Add labels to matching agents and events |

Route settings add to the top level ones: a route can redact more, never less.

## Examples

Keep tool timings but no MCP detail on the shared server, while a local archive keeps everything the default allows:

```json
{
  "redact": ["vcs.ref.head.name"],
  "pii": {"patterns": {"ticket": "[A-Z]{2,6}-[0-9]+", "customer": "cust_[a-z0-9]{8,}"}},
  "destinations": [
    {"name": "local", "type": "sqlite", "path": "events.sqlite"},
    {"name": "server", "type": "otlp", "endpoint": "https://otel.example.com", "tokenEnv": "OTLP_TOKEN",
     "redact": ["mcp_server.name", "mcp_tool.name", "skill.name"]}
  ]
}
```

Send only usage and cost, nothing about tools:

```json
{"events": ["api_request", "codex.sse_event", "claude_code.llm_request"]}
```

Keep prompt text in a local-only database, never on the server:

```json
{
  "keep": ["prompt"],
  "destinations": [
    {"name": "local", "type": "duckdb", "path": "events.duckdb"},
    {"name": "server", "type": "otlp", "endpoint": "https://otel.example.com", "redact": ["prompt"]}
  ]
}
```

## Check what leaves

```sh
agent-telemetry validate
agent-telemetry report
```

`report` reads the local route, which stores the exact filtered payloads. Inspect a few with the [local SQL queries](gateway.md#local-sql) before adding a remote route. Filters are a best effort, not a secret scanner: review new agent versions, since they can add attributes the default rule keeps.
