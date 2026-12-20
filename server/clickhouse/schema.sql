-- agent-telemetry schema. Idempotent: run on first start and by ./migrate.sh on upgrades.
CREATE DATABASE IF NOT EXISTS otel;
CREATE DATABASE IF NOT EXISTS agents;

CREATE TABLE IF NOT EXISTS agents.gateway_batches
(
    id String, received Int64, agent LowCardinality(String),
    signal LowCardinality(String), records UInt64, payload String
)
ENGINE = ReplacingMergeTree
ORDER BY (agent, signal, received, id)
TTL toDateTime(received) + INTERVAL 30 DAY;

-- One row per transcript line (Claude Code, Codex), from every device.
CREATE TABLE IF NOT EXISTS agents.transcript_events
(
    source        LowCardinality(String),
    host          LowCardinality(String),
    session_id    String,
    event_id      String,
    ts            DateTime64(3, 'UTC'),
    type          LowCardinality(String),
    subtype       LowCardinality(String),
    role          LowCardinality(String),
    model         LowCardinality(String),
    cwd           String,
    git_branch    String,
    tool_name     LowCardinality(String),
    is_sidechain  UInt8,
    input_tokens       UInt64,
    output_tokens      UInt64,
    cache_read_tokens  UInt64,
    cache_write_tokens UInt64,
    reasoning_tokens   UInt64,
    text          String CODEC(ZSTD(3)),
    raw           String CODEC(ZSTD(6)),
    file          String,
    line          UInt32,
    imported_at   DateTime DEFAULT now(),
    INDEX idx_text text TYPE tokenbf_v1(32768, 3, 0) GRANULARITY 4
)
ENGINE = ReplacingMergeTree(imported_at)
PARTITION BY toYYYYMM(ts)
ORDER BY (source, session_id, event_id);

ALTER TABLE agents.transcript_events ADD COLUMN IF NOT EXISTS host LowCardinality(String) AFTER source;

CREATE OR REPLACE VIEW agents.sessions AS
SELECT
    e.source AS source, e.session_id AS session_id,
    anyIf(e.host, e.host != '') AS host,
    min(e.ts) AS started_at, max(e.ts) AS ended_at,
    dateDiff('second', min(e.ts), max(e.ts)) AS duration_s,
    anyIf(e.cwd, e.cwd != '') AS cwd,
    anyIf(e.git_branch, e.git_branch != '') AS git_branch,
    groupUniqArrayIf(e.model, e.model != '' AND e.model != '<synthetic>') AS models,
    anyIf(JSONExtractString(e.raw, 'aiTitle'), e.type = 'ai-title') AS title,
    countIf(e.tool_name != '' AND e.subtype = 'tool_call') AS tool_calls,
    sum(e.input_tokens) AS input_tokens, sum(e.output_tokens) AS output_tokens,
    sum(e.cache_read_tokens) AS cache_read_tokens, sum(e.cache_write_tokens) AS cache_write_tokens,
    count() AS events
FROM agents.transcript_events AS e FINAL
GROUP BY e.source, e.session_id;

CREATE OR REPLACE VIEW agents.prompts AS
SELECT source, host, session_id, ts, cwd, git_branch, text
FROM agents.transcript_events FINAL
WHERE text != '' AND subtype NOT IN ('tool_result') AND is_sidechain = 0
  AND ((source = 'claude_code' AND type = 'user' AND role = 'user'
        AND NOT startsWith(text, '<') AND JSONExtractString(raw, 'promptSource') NOT IN ('system'))
    OR (source = 'codex' AND type = 'event_msg' AND subtype = 'item_completed'
        AND JSONExtractString(raw, 'payload', 'item', 'type') = 'UserMessage'));

CREATE OR REPLACE VIEW agents.skill_uses AS
SELECT source, host, session_id, ts, cwd, 'skill_tool' AS via, JSONExtractString(text, 'skill') AS skill
FROM agents.transcript_events FINAL WHERE tool_name = 'Skill'
UNION ALL
SELECT source, host, session_id, ts, cwd, 'invoked_skills' AS via, JSONExtractString(s, 'name') AS skill
FROM agents.transcript_events FINAL
ARRAY JOIN JSONExtractArrayRaw(raw, 'attachment', 'skills') AS s
WHERE type = 'attachment' AND JSONExtractString(raw, 'attachment', 'type') = 'invoked_skills'
UNION ALL
SELECT source, host, session_id, ts, cwd, 'orc_skill_read' AS via, s AS skill
FROM agents.transcript_events FINAL
ARRAY JOIN extractAll(text, 'skill_read[^}]{0,80}?name\\W{1,6}([A-Za-z0-9_:.-]+)') AS s
WHERE subtype = 'tool_call'
UNION ALL
SELECT source, host, session_id, ts, cwd, 'skill_md_read' AS via, s AS skill
FROM agents.transcript_events FINAL
ARRAY JOIN extractAll(text, '/skills/([A-Za-z0-9_:.-]+)/SKILL\\.md') AS s
WHERE subtype = 'tool_call'
UNION ALL
SELECT source, host, session_id, ts, cwd, 'slash_command' AS via, s AS skill
FROM agents.transcript_events FINAL
ARRAY JOIN extractAll(text, '<command-name>/?([A-Za-z0-9_:.-]+)</command-name>') AS s
WHERE type = 'user';

CREATE OR REPLACE VIEW agents.claude_session_cost AS
SELECT session_id,
       argMax(JSONExtractFloat(raw, 'totalCostUSD'), ts) AS cost_usd,
       argMax(JSONExtractUInt(raw, 'totalLinesAdded'), ts) AS lines_added,
       argMax(JSONExtractUInt(raw, 'totalLinesRemoved'), ts) AS lines_removed,
       argMax(JSONExtractUInt(raw, 'totalAPIDuration'), ts) / 1000 AS api_seconds,
       argMax(JSONExtractUInt(raw, 'totalToolDuration'), ts) / 1000 AS tool_seconds,
       argMax(JSONExtractRaw(raw, 'modelUsage'), ts) AS model_usage,
       max(ts) AS last_ts
FROM agents.transcript_events FINAL
WHERE source = 'claude_code' AND type = 'cost-state'
GROUP BY session_id;

CREATE OR REPLACE VIEW agents.code_edits AS
SELECT source, host, session_id, ts, cwd,
       JSONExtractString(raw, 'toolUseResult', 'filePath') AS file_path,
       if(JSONExtractString(raw, 'toolUseResult', 'type') = 'create', 'create', 'edit') AS kind,
       arraySum(h -> length(arrayFilter(l -> startsWith(l, '+'), JSONExtract(h, 'lines', 'Array(String)'))),
                JSONExtractArrayRaw(raw, 'toolUseResult', 'structuredPatch'))
         + if(JSONExtractString(raw, 'toolUseResult', 'type') = 'create'
                AND length(JSONExtractArrayRaw(raw, 'toolUseResult', 'structuredPatch')) = 0,
              length(splitByChar('\n', JSONExtractString(raw, 'toolUseResult', 'content'))), 0) AS lines_added,
       arraySum(h -> length(arrayFilter(l -> startsWith(l, '-'), JSONExtract(h, 'lines', 'Array(String)'))),
                JSONExtractArrayRaw(raw, 'toolUseResult', 'structuredPatch')) AS lines_removed
FROM agents.transcript_events FINAL
WHERE source = 'claude_code' AND subtype = 'tool_result' AND JSONHas(raw, 'toolUseResult', 'filePath')
  AND (JSONHas(raw, 'toolUseResult', 'structuredPatch') OR JSONExtractString(raw, 'toolUseResult', 'type') = 'create');

CREATE OR REPLACE VIEW agents.commits AS
SELECT source, host, session_id, ts, cwd, substring(text, 1, 500) AS command
FROM agents.transcript_events FINAL
WHERE subtype = 'tool_call' AND match(text, 'git\\s+(-C\\s+\\S+\\s+)?commit\\b') AND NOT match(text, '--dry-run');

CREATE OR REPLACE VIEW agents.pull_requests AS
SELECT source, session_id, min(ts) AS ts,
       JSONExtractString(raw, 'prUrl') AS pr_url, any(JSONExtractString(raw, 'prRepository')) AS repo
FROM agents.transcript_events FINAL
WHERE type = 'pr-link' GROUP BY source, session_id, pr_url
UNION ALL
SELECT source, session_id, min(ts) AS ts, arrayJoin(extractAll(text, 'https://github\\.com/[^/\\s"]+/[^/\\s"]+/pull/\\d+')) AS pr_url,
       extract(pr_url, 'github\\.com/([^/]+/[^/]+)/') AS repo
FROM agents.transcript_events FINAL
WHERE source = 'codex' AND subtype = 'tool_result' AND text LIKE '%/pull/%' GROUP BY source, session_id, pr_url;

CREATE OR REPLACE VIEW agents.session_active_time AS
SELECT source, session_id,
       arraySum(arrayMap((a, b) -> if(b - a < 300, b - a, 0), arrayPopBack(t), arrayPopFront(t))) AS active_seconds
FROM (SELECT source, session_id, arraySort(groupArray(toUnixTimestamp(ts))) AS t
      FROM agents.transcript_events FINAL WHERE is_sidechain = 0 GROUP BY source, session_id);

CREATE OR REPLACE VIEW agents.session_metrics AS
SELECT source, session_id, s.host AS host, s.started_at AS started_at, s.ended_at AS ended_at, s.duration_s AS duration_s,
       s.cwd AS cwd, s.git_branch AS git_branch, s.models AS models, s.title AS title, s.tool_calls AS tool_calls,
       s.input_tokens AS input_tokens, s.output_tokens AS output_tokens, s.cache_read_tokens AS cache_read_tokens,
       s.cache_write_tokens AS cache_write_tokens, s.events AS events, a.active_seconds AS active_seconds,
       c.cost_usd AS cost_usd_reported,
       e.lines_added AS lines_added, e.lines_removed AS lines_removed, e.files_touched AS files_touched,
       cm.commits AS commits, pr.prs AS prs
FROM agents.sessions s
LEFT JOIN agents.session_active_time a USING (source, session_id)
LEFT JOIN (SELECT 'claude_code' AS source, session_id, cost_usd FROM agents.claude_session_cost) c USING (source, session_id)
LEFT JOIN (SELECT source, session_id, sum(lines_added) lines_added, sum(lines_removed) lines_removed, uniqExact(file_path) files_touched
           FROM agents.code_edits GROUP BY source, session_id) e USING (source, session_id)
LEFT JOIN (SELECT source, session_id, count() commits FROM agents.commits GROUP BY source, session_id) cm USING (source, session_id)
LEFT JOIN (SELECT source, session_id, uniqExact(pr_url) prs FROM agents.pull_requests GROUP BY source, session_id) pr USING (source, session_id);

-- Content-free historical activity, separate from sensitive transcript imports.
CREATE TABLE IF NOT EXISTS agents.history_events
(
    agent LowCardinality(String),
    session_key String,
    event_id String,
    ts Int64,
    kind LowCardinality(String),
    input_tokens UInt64,
    output_tokens UInt64,
    cache_read UInt64,
    cache_write UInt64,
    tools UInt64,
    prompts UInt64,
    imported_at DateTime64(3) DEFAULT now64(3)
)
ENGINE = ReplacingMergeTree(imported_at)
ORDER BY (agent, session_key, event_id);

-- Make deployments with either importer usable from the same dashboard.
-- A transcript has richer dimensions, so it wins for overlapping sessions.
CREATE OR REPLACE VIEW agents.dashboard_activity AS
WITH transcript_keys AS
(
    SELECT DISTINCT lower(hex(substring(SHA256(concat(if(source='claude_code','claude',source),char(0),session_id)),1,16))) AS k
    FROM agents.transcript_events
)
SELECT if(agent='claude','claude_code',agent) AS source, 'Imported history' AS host,
       session_key, toDateTime64(ts,3,'UTC') AS ts, input_tokens, output_tokens,
       cache_read, cache_write, tools, prompts
FROM agents.history_events FINAL
WHERE session_key NOT IN (SELECT k FROM transcript_keys)
UNION ALL
SELECT source, if(host='', 'Unspecified',host) AS host,
       lower(hex(substring(SHA256(concat(if(source='claude_code','claude',source),char(0),session_id)),1,16))) AS session_key,
       ts, input_tokens, output_tokens, cache_read_tokens AS cache_read, cache_write_tokens AS cache_write,
       toUInt64(subtype='tool_call') AS tools,
       toUInt64(is_sidechain=0 AND text!='' AND subtype!='tool_result' AND
          ((source='claude_code' AND type='user' AND role='user' AND NOT startsWith(text,'<')
            AND JSONExtractString(raw,'promptSource')!='system')
          OR (source='codex' AND type='event_msg' AND subtype='item_completed'
            AND JSONExtractString(raw,'payload','item','type')='UserMessage'))) AS prompts
FROM agents.transcript_events FINAL;

-- Optional structured observations from history --details. No arguments or result bodies.
CREATE TABLE IF NOT EXISTS agents.history_observations
(
    agent LowCardinality(String), session_key String, event_id String,
    ordinal UInt32, ts Int64, kind LowCardinality(String), label LowCardinality(String),
    request_input UInt64, context_limit UInt64, server LowCardinality(String),
    method LowCardinality(String), status LowCardinality(String), duration_ms UInt64,
    imported_at DateTime64(3) DEFAULT now64(3)
)
ENGINE = ReplacingMergeTree(imported_at)
ORDER BY (agent, session_key, event_id, ordinal);

ALTER TABLE agents.history_observations ADD COLUMN IF NOT EXISTS skill_bytes UInt64 DEFAULT 0;

CREATE OR REPLACE VIEW agents.observations AS
SELECT if(agent='claude','claude_code',agent) AS source, 'Imported history' AS host,
       session_key, event_id, ordinal, toDateTime(ts,'UTC') AS ts, kind, label,
       request_input, context_limit, server, method, status, duration_ms, skill_bytes
FROM agents.history_observations FINAL;
