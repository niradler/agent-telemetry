# Agents

## Go gateway

| Agent | Windows version tested | macOS version tested | Live observations |
|---|---|---|---|
| Claude Code | 2.1.152 | 2.1.353 (pinned logs and metrics through the [proxy](proxy.md)) | Logs, metrics, traces |
| Codex CLI | 0.174.0 | 0.179 | Logs, metrics, traces |
| OpenCode | 2.3.0 (shared service and standalone) | not tested | Logs and traces, model duration derived from LLM.stream |

On macOS 15 (2026-12-20) Claude Code under organization-managed settings that pin the logs and metrics endpoints sent
only traces to the gateway; logs and metrics went to the pinned endpoints and reached the server through the proxy.
With v0.3.0 (2026-12-20) the gateway's own `proxy` command does this on macOS 27.3 and Ubuntu 24.04.

See [gateway setup](gateway.md) for agent configuration and privacy defaults. `apply` configures the shared OpenCode service through `~/.config/opencode/service.json`; the standalone `agent-telemetry opencode` launcher remains available for isolated runs. [Upstream export documentation](https://opencode.ai/docs/troubleshooting/#export-telemetry).

## Python client


| Agent | Live OTel | Transcripts | What setup changes | Tested |
|---|---|---|---|---|
| Claude Code | metrics, events, traces (beta) | `~/.claude/projects/**/*.jsonl` | `env` block in `~/.claude/settings.json` | yes |
| Codex CLI | metrics, events, traces | `~/.codex/sessions/**/*.jsonl` | managed `[otel]` block in `~/.codex/config.toml` | yes |
| Gemini CLI | metrics, events, traces | not yet | `telemetry` in `~/.gemini/settings.json`, pointed at the local relay | no |
| Qwen Code | same as Gemini CLI | not yet | `telemetry` in `~/.qwen/settings.json` | no |
| Others with standard OTel env (e.g. GitHub Copilot CLI) | varies | no | none; `source ~/.config/agent-telemetry/env.sh` (relay endpoint and device name) | no |

## Claude Code

Setup sets `CLAUDE_CODE_ENABLE_TELEMETRY`, `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA` (traces), the three OTLP exporters,
endpoint, auth header and `host.name`. With `--log-content` it adds `OTEL_LOG_USER_PROMPTS` and `OTEL_LOG_TOOL_DETAILS`.

Organization-managed settings override user settings. If your organization pins the metrics or logs endpoint, Claude
Code sends those signals there and only traces reach you; use the [proxy](proxy.md) to keep a copy. To check,
look for `OTEL_EXPORTER_OTLP_*` keys in `~/.claude/remote-settings.json` or the managed settings file.

## Codex

Setup writes `exporter`, `trace_exporter` and `metrics_exporter` (OTLP/HTTP with the auth header), `environment`
(the device name) and `log_user_prompt` between marker comments. An `[otel]` table you wrote yourself is replaced only
with `--force`. If `codex exec` hangs when run from a script, close stdin (`< /dev/null`).

## Gemini CLI and Qwen Code

They send to the local relay, which adds the auth header, so their settings need no token. Not tested yet:
check `agent-telemetry status` and the dashboard after first use.
