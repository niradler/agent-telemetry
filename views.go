package main

import "database/sql"

// Both engines support json_each and ->>. Leave the original sanitized OTLP
// envelope in gateway_batches for analyses that need the full histogram.
func views(db *sql.DB) error {
	_, err := db.Exec(`CREATE VIEW IF NOT EXISTS gateway_events AS
 SELECT b.id,b.agent,b.received,b.signal,
 coalesce(nullif(r.value ->> '$.eventName',''),(SELECT a.value ->> '$.value.stringValue' FROM json_each(r.value,'$.attributes') a WHERE (a.value ->> '$.key') IN ('event.name','event_name') LIMIT 1)) AS name,
 r.value AS details
 FROM gateway_batches b, json_each(b.payload,'$.resourceLogs') g,
 json_each(g.value,'$.scopeLogs') s,json_each(s.value,'$.logRecords') r WHERE b.signal='logs';
 CREATE VIEW IF NOT EXISTS gateway_spans AS
 SELECT b.id,b.agent,b.received,r.value ->> '$.name' AS name,
 r.value ->> '$.traceId' AS trace_id,
 (CAST(r.value ->> '$.endTimeUnixNano' AS BIGINT)-CAST(r.value ->> '$.startTimeUnixNano' AS BIGINT))/1000000.0 AS duration_ms,
 r.value AS details
 FROM gateway_batches b, json_each(b.payload,'$.resourceSpans') g,
 json_each(g.value,'$.scopeSpans') s,json_each(s.value,'$.spans') r WHERE b.signal='traces';
 CREATE VIEW IF NOT EXISTS gateway_samples AS
 SELECT b.id,b.agent,b.received,m.value ->> '$.name' AS name,
 kind.key AS aggregation,p.value ->> '$.timeUnixNano' AS time_ns,
 CAST(coalesce(p.value ->> '$.asInt',p.value ->> '$.asDouble') AS DOUBLE) AS sample,p.value AS details
 FROM gateway_batches b, json_each(b.payload,'$.resourceMetrics') g,
 json_each(g.value,'$.scopeMetrics') s,json_each(s.value,'$.metrics') m,
 json_each(m.value) kind,json_each(CASE WHEN kind.key IN ('sum','gauge','histogram','exponentialHistogram','summary') THEN kind.value ELSE '{}' END,'$.dataPoints') p
 WHERE b.signal='metrics';
 CREATE VIEW IF NOT EXISTS gateway_inference AS
 SELECT agent,received,name,duration_ms,trace_id FROM gateway_spans
 WHERE (agent='opencode' AND name='LLM.stream') OR (agent='claude' AND name='claude_code.llm_request');`)
	return err
}
