# Gateway V1

The Go gateway and existing Python client coexist. The Go command owns authenticated OTLP intake, selection, enrichment, privacy filtering and disk-backed delivery. Existing Python workflows still cover tunnels, tee and raw transcript imports. The Go history command imports counters only for Claude Code, Codex and OpenCode. See docs/gateway.md.

## Evidence
- Windows amd64 foreground sessions on all three agents. Logs and spans on all three plus native metrics for Claude Code and Codex. OpenCode provided LLM.stream timing.
- All four routes drained. SQLite and DuckDB burst test, HTTP load run, failure and replay tests, Windows race detector and Linux amd64 Go suite passed.
- Compose schema and migration ran on an existing local volume. Grafana live and history dashboards tested by datasource queries. Rendered and inspected local historical reports. Personal data and reports remain outside version control.
- Compare history in an isolated fresh stack with examples/history.json. Run .claude/scripts/compare_history.py from the database directory with Python 3.12, duckdb and CLICKHOUSE_RO_PASSWORD provided privately. The independent .claude/scripts/history_snapshot.py reads default home locations to count distinct session IDs.

## Remaining release checks
- Verify macOS build, startup and service restart behavior on target OSes. Windows foreground tests do not prove scheduled login.
- Confirm longer outage and capacity behavior in deployment. A shared queue at capacity rejects new traffic. History scan memory scales with source record count.
- Choose a license before public distribution. No production deployment is authorized.
- Next action is review of the private PR and validation of the remaining platform gates.
