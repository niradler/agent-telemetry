"""Render the shared Grafana layouts with DuckDB-native SQL for local history."""

import json
import sys
from pathlib import Path

SOURCE = Path(__file__).resolve().parents[1] / "server" / "grafana" / "dashboards"
LAYOUTS = Path(__file__).resolve().parents[1] / "server" / "duckdb" / "layouts"
DS = {"type": "motherduck-duckdb-datasource", "uid": "duckdb"}
TIME = "ts BETWEEN ceil(cast(${__from} AS BIGINT)/1000) AND floor(cast(${__to} AS BIGINT)/1000)"
FILTER = "if(agent='claude','claude_code',agent) IN (${source:sqlstring})"
AGENT = "CASE agent WHEN 'claude' THEN 'Claude Code' WHEN 'codex' THEN 'Codex' ELSE 'OpenCode' END"
EVENTS = f"FROM history_events WHERE {TIME} AND {FILTER}"
OBS = f"FROM history_observations WHERE {TIME} AND {FILTER}"
MCP = OBS + " AND kind='mcp' AND server IN (${server:sqlstring})"
SESSIONS = "count(distinct session_key)"
SHARE = "100*sum(cache_read)::BIGINT/nullif(sum(cache_read+cache_write+input_tokens)::BIGINT,0)"
FAIL = "countif(status IN ('failed','error'))::BIGINT"
RATE = f"""100*{FAIL}/nullif(countif(status IN ('completed','failed','error'))::BIGINT,0) AS "Fail %" """
P95 = "quantile_disc(duration_ms,0.95) FILTER (WHERE duration_ms>0)"
DATE = "cast(to_timestamp(ts) AS DATE)"
DAY = f"""FROM (SELECT {DATE} AS day,sum(cache_read)::BIGINT AS reads,sum(cache_write)::BIGINT AS writes,
    sum(input_tokens)::BIGINT AS fresh {EVENTS} GROUP BY day HAVING reads+writes+fresh>0
    ORDER BY day DESC LIMIT 14) AS daily ORDER BY daily.day"""
ROLLUP = f"""SELECT session_key,agent,min(ts) AS started,max(ts) AS ended,
    sum(tools)::BIGINT AS calls,sum(prompts)::BIGINT AS users,sum(output_tokens)::BIGINT AS generated,
    sum(input_tokens)::BIGINT AS fresh,sum(if(gap BETWEEN 0 AND 300,gap,0))::BIGINT AS active_seconds
    FROM (SELECT *,ts-lag(ts) OVER (PARTITION BY session_key ORDER BY ts) AS gap {EVENTS})
    GROUP BY session_key,agent"""
FOLDERS = f"""FROM ({ROLLUP}) LEFT JOIN
    (SELECT session_key,arg_min(label,ts) AS folder FROM history_observations
    WHERE kind='project' GROUP BY session_key) USING(session_key)"""
SKILLS = f"{OBS} AND kind IN ('skill','skill_file')"
USES = f"""label AS Skill,countif(kind='skill')::BIGINT AS Invoked,
    countif(kind='skill_file')::BIGINT AS Refs,{SESSIONS} AS Sessions"""
ZONE = "timezone(${zone:sqlstring},to_timestamp(ts))"
HOURS = f"""FROM range(24) AS hours(hr) LEFT JOIN (
    SELECT hour({ZONE}) AS hr,count(distinct ts//300) AS slots,
    count(distinct cast({ZONE} AS DATE)) AS days,sum(tools)::BIGINT AS calls,sum(prompts)::BIGINT AS users
    {EVENTS} GROUP BY hr) USING(hr)"""
HOUR = "lpad(hr::varchar,2,'0')"
ALL = f"FROM history_events WHERE {TIME}"
BUCKET = "date_trunc(if(cast(${__to} AS BIGINT)-cast(${__from} AS BIGINT)<=3888000000,'day','week'),to_timestamp(ts))"
QUERIES = {
    "agents": {
        101: f"SELECT {SESSIONS} AS total {EVENTS}",
        102: f"SELECT {SHARE} AS total {EVENTS}",
        103: f"SELECT sum(cache_read)::BIGINT AS total {EVENTS}",
        104: f"SELECT sum(cache_write)::BIGINT AS total {EVENTS}",
        105: f"SELECT sum(input_tokens)::BIGINT AS total {EVENTS}",
        106: f"SELECT sum(output_tokens)::BIGINT AS total {EVENTS}",
        107: f"SELECT strftime(day,'%d %b') AS Day,reads AS Cached,fresh AS Uncached,writes AS Writes {DAY}",
        108: f"SELECT {AGENT} AS Agent,{SHARE} AS share {EVENTS} GROUP BY agent HAVING share IS NOT NULL ORDER BY share DESC",
        109: f"""SELECT concat({AGENT},' / ',round(100*sum(input_tokens)::BIGINT/
            nullif(sum(sum(input_tokens)) OVER (),0),1),'% in one session') AS total
            {EVENTS} GROUP BY agent,session_key ORDER BY sum(input_tokens)::BIGINT DESC LIMIT 1""",
        110: f"""SELECT {AGENT} AS Agent,{SESSIONS} AS Sessions,sum(tools)::BIGINT AS Tools,
            round(sum(tools)::BIGINT/{SESSIONS},1) AS "Tools / session",sum(output_tokens)::BIGINT AS Output,
            sum(input_tokens)::BIGINT AS Uncached,sum(cache_read)::BIGINT AS Reads,sum(cache_write)::BIGINT AS Writes,
            {SHARE} AS "Read share" {EVENTS} GROUP BY agent ORDER BY Uncached DESC""",
        111: f"""SELECT strftime(day,'%d %b') AS Day,100*reads/(reads+writes+fresh) AS Cached,
            100*fresh/(reads+writes+fresh) AS Uncached,100*writes/(reads+writes+fresh) AS Writes {DAY}""",
        112: f"""SELECT ({DATE})::varchar AS Date,{SESSIONS} AS Sessions,sum(input_tokens)::BIGINT AS Uncached,
            {SHARE} AS "Read share" {EVENTS} GROUP BY 1 HAVING Uncached>0 ORDER BY Uncached DESC LIMIT 10""",
        113: f"""SELECT {AGENT} AS Agent,left(session_key,10) AS Session,
            strftime(to_timestamp(min(ts)),'%Y-%m-%d %H:%M') AS "First seen UTC",
            sum(input_tokens)::BIGINT AS Uncached,100*sum(input_tokens)::BIGINT/nullif(sum(sum(input_tokens)) OVER (),0) AS "Share of total",
            sum(cache_read)::BIGINT AS Reads,{SHARE} AS "Read share",sum(output_tokens)::BIGINT AS Output
            {EVENTS} GROUP BY agent,session_key HAVING Uncached>0 ORDER BY Uncached DESC LIMIT 25""",
    },
    "operations": {
        1: f"SELECT count(*) AS total {MCP}",
        2: f"SELECT count(distinct server) AS total {MCP}",
        3: f"SELECT count(distinct (server,label)) AS total {MCP}",
        4: f"SELECT {FAIL} AS total {MCP}",
        5: f"SELECT {RATE} {MCP}",
        6: f"SELECT {P95} AS total {MCP}",
        7: f"""SELECT server AS Server,count(*) AS Calls,count(distinct label) AS Tools,
            {FAIL} AS Failed,{RATE} {MCP} GROUP BY server ORDER BY Calls DESC""",
        8: f"""SELECT concat(server,' / ',label) AS Tool,{FAIL} AS Failed,countif(status!='')::BIGINT AS Known,
            {RATE} {MCP} GROUP BY server,label HAVING Failed>0 ORDER BY Failed DESC LIMIT 20""",
        9: f"""SELECT server AS Server,label AS Tool,count(*) AS Calls,{SESSIONS} AS Sessions,
            {FAIL} AS Failed,countif(status='')::BIGINT AS Unknown,{RATE},countif(duration_ms>0)::BIGINT AS Timed,
            {P95} AS "p95 ms" {MCP} GROUP BY server,label ORDER BY Calls DESC""",
        10: f"""SELECT {AGENT} AS Agent,label AS Tool,count(*) AS Calls,{SESSIONS} AS Sessions
            {OBS} AND kind='tool' GROUP BY agent,label ORDER BY Calls DESC LIMIT 40""",
        11: f"SELECT {USES} {SKILLS} GROUP BY label ORDER BY Invoked DESC,Refs DESC LIMIT 50",
        12: f"""SELECT {AGENT} AS Agent,countif(kind='request')::BIGINT AS Samples,
            median(request_input) FILTER (WHERE kind='request') AS Median,
            quantile_disc(request_input,0.95) FILTER (WHERE kind='request') AS p95,
            max(request_input) AS Peak,countif(context_limit>0)::BIGINT AS "Known limit",
            if(countif(context_limit>0)::BIGINT>0,countif(context_limit>0 AND request_input>=context_limit*0.8)::BIGINT,NULL)
            AS "Above 80%",countif(kind='compaction')::BIGINT AS Compactions
            {OBS} AND kind IN ('request','compaction') GROUP BY agent ORDER BY p95 DESC""",
        13: f"""SELECT {AGENT} AS Agent,left(session_key,10) AS Session,
            strftime(to_timestamp(started),'%Y-%m-%d') AS Started,(ended-started)/60 AS "Elapsed min",
            active_seconds/60 AS "Active min",calls AS Tools,generated AS Output,
            peak AS "Peak input",peak_share AS "Window %",compacted AS Compactions
            FROM ({ROLLUP}) LEFT JOIN (SELECT session_key,max(request_input) AS peak,
            max(100*request_input/nullif(context_limit,0)) AS peak_share,countif(kind='compaction')::BIGINT AS compacted
            {OBS} AND kind IN ('request','compaction') GROUP BY session_key) USING(session_key)
            ORDER BY "Active min" DESC LIMIT 60""",
    },
    "patterns": {
        1: f"SELECT {HOUR}||':00' AS total {HOURS} WHERE slots>0 ORDER BY slots DESC,hr LIMIT 1",
        2: f"SELECT {HOUR}||':00' AS total {HOURS} ORDER BY coalesce(slots,0),hr LIMIT 1",
        3: f"SELECT count(distinct cast({ZONE} AS DATE)) AS total {EVENTS}",
        4: f"SELECT count(distinct folder) AS total {FOLDERS}",
        5: f"SELECT count(*) AS total {OBS} AND kind='command'",
        6: f"SELECT {FAIL} AS total {OBS} AND kind='command'",
        7: f"SELECT {HOUR} AS Hour,coalesce(slots,0) AS Activity {HOURS} ORDER BY hr",
        8: f"""SELECT {HOUR}||':00' AS Hour,days AS Days,calls AS Tools,users AS Users
            {HOURS} WHERE slots>0 ORDER BY slots DESC,hr LIMIT 8""",
        9: f"""SELECT coalesce(folder,'Unknown') AS Folder,count(*) AS Sessions,sum(users)::BIGINT AS Users,
            sum(calls)::BIGINT AS Tools,round(sum(active_seconds)::BIGINT/3600,1) AS "Session hours",
            sum(generated)::BIGINT AS Output,sum(fresh)::BIGINT AS Uncached {FOLDERS}
            GROUP BY 1 ORDER BY Sessions DESC,Tools DESC LIMIT 50""",
        10: f"""SELECT method AS Shell,count(*) AS Runs,{FAIL} AS Failed,countif(status='')::BIGINT AS Unknown,
            {RATE} {OBS} AND kind='command' GROUP BY method ORDER BY Runs DESC""",
        11: f"""SELECT label AS Program,count(*) AS Runs,{SESSIONS} AS Sessions,{FAIL} AS Failed,
            {RATE} {OBS} AND kind='command' GROUP BY label ORDER BY Runs DESC LIMIT 30""",
        12: f"""SELECT label AS Skill,max(skill_bytes) AS "File size",{SESSIONS} AS Sessions,
            countif(kind='skill')::BIGINT AS Invocations,countif(kind='skill_file')::BIGINT AS "File references",
            max(skill_bytes)*{SESSIONS} AS "Estimated total"
            {SKILLS} GROUP BY label HAVING max(skill_bytes)>0 AND Sessions>=2
            ORDER BY max(skill_bytes)*{SESSIONS} DESC LIMIT 25""",
        13: f"""SELECT label AS Skill,{SESSIONS} AS Sessions,round(median(active_seconds)/60) AS "Median min",
            sum(calls)::BIGINT AS Tools FROM (SELECT DISTINCT label,session_key {SKILLS})
            JOIN ({ROLLUP}) USING(session_key) WHERE active_seconds>=1800
            GROUP BY label ORDER BY Sessions DESC LIMIT 20""",
        14: f"""SELECT label AS Tool,{FAIL} AS Failed,countif(status IN ('completed','failed','error'))::BIGINT AS Known,
            {RATE} {OBS} AND kind='tool' GROUP BY label HAVING Failed>0 ORDER BY Failed DESC LIMIT 30""",
    },
    "history": {
        1: f"SELECT {SESSIONS} AS total {ALL}",
        2: f"SELECT sum(tools)::BIGINT AS total {ALL}",
        3: f"SELECT sum(output_tokens)::BIGINT AS total {ALL}",
        4: f"SELECT sum(cache_read)::BIGINT AS total {ALL}",
        5: f"SELECT {BUCKET} AS time,{AGENT} AS agent,{SESSIONS} AS value {ALL} GROUP BY 1,2 ORDER BY 1",
        6: f"SELECT {BUCKET} AS time,{AGENT} AS agent,sum(output_tokens)::BIGINT AS value {ALL} GROUP BY 1,2 ORDER BY 1",
        7: f"""SELECT {AGENT} AS Agent,{SESSIONS} AS Sessions,sum(prompts)::BIGINT AS "User records",
            sum(tools)::BIGINT AS "Tool calls",sum(input_tokens)::BIGINT AS "Uncached input",sum(output_tokens)::BIGINT AS Output,
            sum(cache_read)::BIGINT AS "Cache reads",sum(cache_write)::BIGINT AS "Cache writes"
            {ALL} GROUP BY agent ORDER BY Sessions DESC""",
        8: f"""SELECT strftime(to_timestamp(ts),'%Y-%m') AS Month,{SESSIONS} AS Sessions,
            count(distinct {DATE}) AS "Active days",sum(prompts)::BIGINT AS "User records",sum(tools)::BIGINT AS "Tool calls",
            sum(output_tokens)::BIGINT AS Output,sum(cache_read)::BIGINT AS "Cache reads"
            {ALL} GROUP BY 1 ORDER BY 1 DESC""",
    },
}


def render(output):
    output.mkdir(parents=True, exist_ok=True)
    for name, queries in QUERIES.items():
        layout = LAYOUTS / f"{name}.json"
        dashboard = json.loads((layout if layout.exists() else SOURCE / f"{name}.json").read_text(encoding="utf-8"))
        dashboard["panels"] = [p for p in dashboard["panels"] if p["type"] != "row"]
        if {p["id"] for p in dashboard["panels"]} != queries.keys():
            raise ValueError(f"Missing DuckDB panel mapping in {name}")
        for panel in dashboard["panels"]:
            panel["datasource"] = DS
            if panel["type"] == "stat":
                panel["options"]["reduceOptions"]["fields"] = "/.*/"
            panel["targets"] = [{
                "datasource": DS, "refId": "A", "rawSql": queries[panel["id"]],
                "format": 0 if panel["type"] == "timeseries" else 1, "editorMode": "code",
            }]
        variables = dashboard.get("templating", {}).get("list", [])
        variables[:] = [v for v in variables if v["name"] in ("server", "zone", "source")]
        for var in variables:
            if var["name"] == "server":
                var["datasource"] = DS
                var["query"] = f"SELECT DISTINCT server {OBS} AND kind='mcp' UNION SELECT 'unclassified' ORDER BY server"
        dashboard["description"] = "Local DuckDB - Imported history from agent-telemetry history --details"
        (output / f"{name}.json").write_text(json.dumps(dashboard, indent=2), encoding="utf-8")


if __name__ == "__main__":
    render(Path(sys.argv[1]))
