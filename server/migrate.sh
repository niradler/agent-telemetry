#!/usr/bin/env bash
# Apply the schema (idempotent). Safe to run after every upgrade.
set -euo pipefail
cd "$(dirname "$0")"
set -a; . ./.env; set +a
ch() { docker compose exec -T clickhouse clickhouse-client --user "$CLICKHOUSE_USER" --password "$CLICKHOUSE_PASSWORD" --multiquery "$@"; }
for i in $(seq 1 60); do ch -q "SELECT 1" >/dev/null 2>&1 && break; sleep 2; done
ch < clickhouse/schema.sql
if [ "$(ch -q "EXISTS TABLE otel.otel_traces")" = "1" ]; then
  ch < clickhouse/otel-views.sql
  for t in $(ch -q "SELECT name FROM system.tables WHERE database='otel' AND name LIKE 'otel_%' AND engine LIKE '%MergeTree'"); do
    col=$(ch -q "SELECT name FROM system.columns WHERE database='otel' AND table='$t' AND name IN ('Timestamp','TimeUnix') LIMIT 1")
    [ -n "$col" ] && ch -q "ALTER TABLE otel.$t MODIFY TTL toDateTime($col) + INTERVAL ${RETENTION_HOURS} HOUR"
  done
else
  echo "otel tables not created yet (no telemetry received); rerun ./migrate.sh later for the live views."
fi
echo "Schema applied."
