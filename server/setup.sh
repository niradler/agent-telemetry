#!/usr/bin/env bash
# Create .env with random secrets (first run only), start the stack, apply the schema.
set -euo pipefail
cd "$(dirname "$0")"
if [ ! -f .env ]; then
  umask 077
  for k in CLICKHOUSE_PASSWORD CLICKHOUSE_RO_PASSWORD CLICKHOUSE_INGEST_PASSWORD OTLP_TOKEN GRAFANA_ADMIN_PASSWORD; do
    v=$(openssl rand -hex 24)
    export "$k=$v"
  done
  awk -F= '/^(CLICKHOUSE_PASSWORD|CLICKHOUSE_RO_PASSWORD|CLICKHOUSE_INGEST_PASSWORD|OTLP_TOKEN|GRAFANA_ADMIN_PASSWORD)=/ {print $1 "=" ENVIRON[$1]; next} {print}' .env.example > .env
  chmod 600 .env
  echo "Created .env with random secrets."
fi
docker compose up -d
./migrate.sh
set -a; . ./.env; set +a
cat <<MSG

Server is up. Use SSH setup or provision credentials securely from server/.env.
Grafana: http://${GRAFANA_BIND_ADDR}:${GRAFANA_PORT}  (admin / see .env)
MSG
