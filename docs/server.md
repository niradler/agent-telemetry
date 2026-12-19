# Server

## Install

```bash
cd server
./setup.sh
```

`setup.sh` copies `.env.example` to `.env` with random secrets (first run only), runs `docker compose up -d`, and
applies the schema with `./migrate.sh`. It keeps credentials in server/.env. Provision secrets through SSH or your credential manager.

## Accepting other devices

By default every port binds to 127.0.0.1. To accept devices, set `BIND_ADDR` in `.env`, then `docker compose up -d`:

- **Private network (recommended):** set `BIND_ADDR` to the machine's Tailscale/WireGuard IP. Traffic stays on the VPN.
- **SSH tunnel:** keep 127.0.0.1 and run `ssh -N -L 4318:localhost:4318 -L 8123:localhost:8123 SERVER` on the device.
- **Public:** only behind a TLS reverse proxy. The OTLP token and ClickHouse passwords travel in headers; do not send
  them over plain HTTP on the internet.

## Upgrades

```bash
git pull
docker compose up -d
./migrate.sh      # idempotent: creates new columns and views, sets retention
```

`clickhouse/schema.sql` runs automatically only on a fresh volume, so always run `./migrate.sh` after pulling.

## Retention and disk

| Data | Kept |
|---|---|
| `otel.*` | `RETENTION_HOURS` (default 90 days) |
| ClickHouse system logs | 3 days, warnings only |
| Container logs | 10 MB x 3 per service |
| `agents.transcript_events` | forever (compressed, roughly 70-150 MB per busy month) |

The dashboard's Storage row shows disk use and size per table.

## Backup

Data lives in the Docker volumes `agent-telemetry_ch-data` and `agent-telemetry_grafana-data`. Transcripts can always be
rebuilt from the devices with `agent-telemetry import --full`.
