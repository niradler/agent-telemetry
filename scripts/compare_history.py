"""Compare local history databases created by the Go gateway. Requires duckdb."""

import http.client
import json
import os
import sqlite3
import statistics
import time
from pathlib import Path

import duckdb

queries = {
    "overview": "SELECT agent,count(*),count(distinct session_key),sum(input_tokens),sum(output_tokens),sum(cache_read),sum(cache_write),sum(tools),sum(prompts) FROM {} GROUP BY agent ORDER BY agent",
    "daily": "SELECT agent,cast(floor(ts/86400.0) AS BIGINT) AS day_number,count(distinct session_key),sum(output_tokens),sum(tools) FROM {} GROUP BY agent,day_number ORDER BY agent,day_number",
    "sessions": "SELECT agent,session_key,min(ts),max(ts),sum(output_tokens),sum(tools) FROM {} GROUP BY agent,session_key ORDER BY agent,session_key",
}
sqlite = sqlite3.connect("file:history.sqlite?mode=ro", uri=True)
duck = duckdb.connect("history.duckdb", read_only=True)
ch = http.client.HTTPConnection("127.0.0.1", 8123, timeout=20)


def remote(query):
    ch.request(
        "POST",
        "/",
        body=query
        + " SETTINGS output_format_json_quote_64bit_integers=0 FORMAT JSONCompactEachRow",
        headers={
            "X-ClickHouse-User": "telemetry_ro",
            "X-ClickHouse-Key": os.environ["CLICKHOUSE_RO_PASSWORD"],
        },
    )
    response = ch.getresponse()
    data = response.read()
    if response.status != 200:
        raise RuntimeError(response.status)
    return [tuple(json.loads(r)) for r in data.splitlines()]


results = {}
for name, query in queries.items():
    baseline = None
    for engine, db in [("SQLite", sqlite), ("DuckDB", duck), ("ClickHouse", None)]:
        sql = query.format("history_events" if db else "agents.history_events FINAL")
        timings = []
        for _ in range(12):
            start = time.perf_counter()
            rows = db.execute(sql).fetchall() if db else remote(sql)
            timings.append((time.perf_counter() - start) * 1000)
            if baseline is None:
                baseline = rows
            if baseline != rows:
                raise ValueError("mismatched " + name + " on " + engine)
        median = round(statistics.median(timings[1:]), 2)
        results.setdefault(engine, {})[name] = median
        print(name, engine, len(rows), median)
for name, ext in [("DuckDB", "duckdb"), ("SQLite", "sqlite")]:
    results[name]["bytes"] = Path("history." + ext).stat().st_size
results["ClickHouse"]["bytes"] = remote(
    "SELECT sum(bytes_on_disk) FROM system.parts WHERE active AND database='agents' AND table='history_events'"
)[0][0]
print(results)
