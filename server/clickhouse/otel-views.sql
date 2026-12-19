-- Views over live OTel data. Run by ./migrate.sh once the collector has created the otel tables.
CREATE OR REPLACE VIEW agents.claude_llm_requests AS
SELECT Timestamp AS ts, ResourceAttributes['host.name'] AS host, SpanAttributes['session.id'] AS session_id,
       SpanAttributes['model'] AS model,
       toUInt64OrZero(SpanAttributes['input_tokens']) AS input_tokens,
       toUInt64OrZero(SpanAttributes['output_tokens']) AS output_tokens,
       toUInt64OrZero(SpanAttributes['cache_read_tokens']) AS cache_read_tokens,
       toUInt64OrZero(SpanAttributes['cache_creation_tokens']) AS cache_write_tokens,
       toFloat64OrZero(SpanAttributes['cost_usd']) AS cost_usd,
       toFloat64OrZero(SpanAttributes['ttft_ms']) AS ttft_ms,
       toFloat64OrZero(SpanAttributes['duration_ms']) AS duration_ms,
       SpanAttributes['success'] = 'true' AS success
FROM otel.otel_traces WHERE ServiceName = 'claude-code' AND SpanName = 'claude_code.llm_request';

CREATE OR REPLACE VIEW agents.claude_tool_runs AS
SELECT Timestamp AS ts, ResourceAttributes['host.name'] AS host, SpanAttributes['session.id'] AS session_id,
       SpanAttributes['tool_name'] AS tool_name,
       toFloat64OrZero(SpanAttributes['duration_ms']) AS duration_ms,
       SpanAttributes['success'] = 'true' AS success, SpanAttributes['error_class'] AS error_class
FROM otel.otel_traces WHERE ServiceName = 'claude-code' AND SpanName = 'claude_code.tool.execution';
