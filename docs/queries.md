# Queries

Run in Grafana Explore, at http://SERVER:8123/play (user `telemetry_ro`), with `spec call --spec agent-clickhouse run_query`,
or through the `agent-clickhouse` MCP. More in [insights.sql](insights.sql).

```sql
-- top skills
SELECT skill, uniqExact(session_id) sessions, count() uses, groupUniqArray(via) via
FROM agents.skill_uses WHERE skill != '' GROUP BY skill ORDER BY sessions DESC LIMIT 20;

-- sessions where a skill was used
SELECT s.source, s.session_id, s.title, s.cwd, min(u.ts) first_use
FROM agents.skill_uses u JOIN agents.sessions s USING (source, session_id)
WHERE u.skill = 'my-skill' GROUP BY s.source, s.session_id, s.title, s.cwd ORDER BY first_use DESC;

-- top tools
SELECT source, tool_name, count() c FROM agents.transcript_events FINAL
WHERE subtype = 'tool_call' GROUP BY source, tool_name ORDER BY c DESC LIMIT 20;

-- cost and PR yield by project
SELECT replaceRegexpOne(cwd, '^/(home|Users)/[^/]+/', '') project, count() n,
       round(sum(cost_usd_reported)) cost, sum(prs) pr_count, round(sum(cost_usd_reported) / greatest(sum(prs), 1)) cost_per_pr
FROM agents.session_metrics WHERE source = 'claude_code' GROUP BY project ORDER BY cost DESC LIMIT 15;

-- full-text search across everything said or run
SELECT source, session_id, ts, type, tool_name, substring(text, 1, 200)
FROM agents.transcript_events WHERE hasToken(text, 'clickhouse') ORDER BY ts DESC LIMIT 50;

-- live Claude spans joined to transcript sessions
SELECT s.title, t.SpanName, count(), avg(t.Duration) / 1e6 AS avg_ms
FROM otel.otel_traces t JOIN agents.sessions s ON s.session_id = t.SpanAttributes['session.id']
WHERE t.ServiceName = 'claude-code' GROUP BY s.title, t.SpanName;

-- Claude Code's own OTel metrics
SELECT MetricName, sum(Value) FROM otel.otel_metrics_sum WHERE ServiceName = 'claude-code' GROUP BY MetricName;

-- sessions and cost per device
SELECT host, source, count() sessions, round(sum(cost_usd_reported)) cost FROM agents.session_metrics GROUP BY host, source;
```
