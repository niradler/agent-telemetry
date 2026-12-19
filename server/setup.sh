#!/usr/bin/env bash
# Create .env with random secrets (first run only), start the stack, apply the schema.
set -euo pipefail
cd "$(dirname "$0")"
if [ ! -f .env ]; then
  cp .env.example .env
  for k in CLICKHOUSE_PASSWORD CLICKHOUSE_RO_PASSWORD CLICKHOUSE_INGEST_PASSWORD OTLP_TOKEN GRAFANA_ADMIN_PASSWORD; do
    v=$(openssl rand -hex 24)
    sed -i.bak "s|^$k=.*|$k=$v|" .env && rm -f .env.bak
  done
  chmod 600 .env
  echo "Created .env with random secrets."
fi
docker compose up -d
./migrate.sh
set -a; . ./.env; set +a
cat <<MSG

Server is up. Give each device these values (client/agent-telemetry setup):
  --otlp-endpoint   http://<this-host>:4318
  --otlp-token      $OTLP_TOKEN
  --ingest-url      http://<this-host>:8123
  --ingest-password $CLICKHOUSE_INGEST_PASSWORD
Grafana: http://${GRAFANA_BIND_ADDR}:${GRAFANA_PORT}  (admin / see .env)
MSG
