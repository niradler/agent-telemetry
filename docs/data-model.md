# Data model

## `agents` database (from transcripts)

| Object | What |
|---|---|
| `transcript_events` | One row per transcript line, both tools. Parsed fields (source, host, session_id, ts, type, role, model, cwd, git_branch, tool_name, tokens, text) plus the full `raw` JSON. Query with `FINAL` to dedupe. |
| `sessions` (view) | One row per session: start, end, cwd, branch, models, title, tool calls, tokens |
| `prompts` (view) | Prompts a human typed |
| `skill_uses` (view) | Every skill use, with `via`: `skill_tool`, `invoked_skills`, `orc_skill_read`, `skill_md_read`, `slash_command` |
| `claude_session_cost` (view) | Claude Code's own cumulative counters per session (`cost-state` lines): cost, lines, API and tool time, usage per model |
| `code_edits` (view) | Each Edit/Write with exact lines added and removed from the diff |
| `commits` (view) | `git commit` commands the agent ran |
| `pull_requests` (view) | PRs the agent opened (`pr-link` lines, GitHub PR URLs in Codex output) |
| `session_active_time` (view) | Active seconds per session (gaps over 5 minutes count as idle) |
| `session_metrics` (view) | One row per session joining all of the above |
| `claude_llm_requests` (view) | Claude Code LLM calls from live spans: tokens, cost_usd, ttft_ms, duration_ms |
| `claude_tool_runs` (view) | Claude Code tool executions from live spans: success, duration, error class |

## `otel` database (live, standard ClickHouse exporter schema)

| Table | What |
|---|---|
| `otel_traces` | Spans. Claude: `SpanAttributes['session.id']`. Codex: `SpanAttributes['thread.id']` |
| `otel_logs` | Events. Claude event name in `LogAttributes['event.name']` |
| `otel_metrics_sum`, `_gauge`, `_histogram`, `_exponential_histogram`, `_summary` | Metrics. Claude: `claude_code.token.usage`, `cost.usage`, `active_time.total`, `session.count`, ... |

Every OTel row carries the device in `ResourceAttributes['host.name']` (Claude Code sets it from the client;
for Codex the collector copies Codex's `env`, which the client sets to the device name). Transcripts use the `host`
column with the same values.

Join live data to transcripts on `session_id = SpanAttributes['session.id']`.

## Counting notes

- Claude Code writes one transcript line per content block, each repeating the message usage. The importer counts usage
  once per API message id.
- Codex token counts come from `token_usage_record`; cached input is split out of `input_tokens`.
- The same session copied to two folders or two devices is stored once: the key is (source, session_id, event_id).
- `host` is the device name given at setup, or the device of an extra root.
