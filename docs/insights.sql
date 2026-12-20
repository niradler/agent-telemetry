-- Totals per agent
SELECT source, count() sessions, round(sum(active_seconds)/3600,1) active_h, round(sum(cost_usd_reported)) cost_usd,
       sum(prs) prs, sum(commits) commits, sum(lines_added) lines FROM agents.session_metrics GROUP BY source;
-- Weekly trend
SELECT toMonday(started_at) wk, count() sessions, round(sum(cost_usd_reported)) cost, round(sum(active_seconds)/3600,1) active_h, sum(prs) prs
FROM agents.session_metrics WHERE source='claude_code' GROUP BY wk ORDER BY wk;
-- Cost and PR yield by project
SELECT replaceRegexpOne(cwd,'^/(home|Users)/[^/]+/','') project, count() n, round(sum(cost_usd_reported)) cost,
       sum(prs) pr_count, round(sum(cost_usd_reported)/greatest(sum(prs),1)) cost_per_pr
FROM agents.session_metrics WHERE source='claude_code' GROUP BY project ORDER BY cost DESC LIMIT 15;
-- Most expensive sessions
SELECT started_at, title, cwd, round(cost_usd_reported) cost, round(active_seconds/60) active_min, prs
FROM agents.session_metrics ORDER BY cost_usd_reported DESC LIMIT 20;
-- Expensive sessions with no commit and no PR
SELECT title, round(cost_usd_reported) cost, round(active_seconds/60) min, tool_calls FROM agents.session_metrics
WHERE ifNull(prs,0)=0 AND ifNull(commits,0)=0 ORDER BY cost_usd_reported DESC LIMIT 20;
-- Prompt cache hit rate
SELECT round(sum(cache_read_tokens)/sum(input_tokens+cache_read_tokens+cache_write_tokens),3) cache_hit FROM agents.sessions WHERE source='claude_code';
-- When you work (UTC)
SELECT toHour(ts) h, count() prompts FROM agents.prompts GROUP BY h ORDER BY h;
-- Top skills, and sessions for one skill
SELECT skill, uniqExact(session_id) sessions FROM agents.skill_uses WHERE skill!='' GROUP BY skill ORDER BY sessions DESC;
-- Tool failure rates (live spans)
SELECT tool_name, count() runs, countIf(NOT success) errs FROM agents.claude_tool_runs GROUP BY tool_name ORDER BY errs DESC;
-- Claude Code's own OTel metrics (copied through the proxy)
SELECT MetricName, sum(Value) FROM otel.otel_metrics_sum WHERE ServiceName='claude-code' GROUP BY MetricName;
