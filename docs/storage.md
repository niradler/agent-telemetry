# Choosing local storage

| Goal | Choice | Reason |
|---|---|---|
| Live SQL from another process | SQLite | WAL allows readers while the gateway writes. Index or export for heavier historical work |
| Heavy local analytics | DuckDB | Analytical SQL and Parquet support. Use the built-in report while the gateway owns the file |
| Central dashboard | OpenTelemetry Collector and ClickHouse | Standard signal tables and the supplied Grafana dashboards |
| Archive directly in ClickHouse | clickhouse destination | Sanitized OTLP batches, deduplicated on reads with FINAL |

Start with SQLite. Use [WAL on local disks](https://sqlite.org/wal.html). Review [DuckDB concurrency](https://duckdb.org/docs/current/connect/concurrency) before using external tools. For offline analysis use DuckDB SQL to export selected views to Parquet. The exporter does not create Parquet files automatically.

## Additional OTLP candidates

These options are research findings. They have not passed the integration suite.

- [GreptimeDB](https://docs.greptime.com/reference/http-endpoints/) offers SQL and PromQL with a [local dashboard](https://docs.greptime.com/getting-started/installation/greptimedb-dashboard/). Try a standalone process with an OTLP base of http://127.0.0.1:4000/v1/otlp.
- [VictoriaMetrics](https://docs.victoriametrics.com/victoriametrics/url-examples/) is a metrics-only option. Restrict signals to metrics and test counter temporality. It needs a separate process.
- [chDB](https://github.com/chdb-io/chdb-go) is worth considering for ClickHouse SQL over exported files. Native Windows distribution complicates embedding. [DataFusion](https://github.com/apache/datafusion) offers query execution over Arrow and Parquet. We would need a separate ingest and retention design.
- [libSQL](https://github.com/tursodatabase/go-libsql) and [Turso](https://github.com/tursodatabase/turso) are candidates if offline sync becomes a requirement. [LanceDB](https://github.com/lancedb/lancedb-go) is more relevant to vector search over consented transcripts. Neither sync nor embedding is enabled by the gateway.
