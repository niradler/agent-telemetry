# Local history in Grafana

This optional profile uses one Grafana container and a local DuckDB file. The Windows importer runs on demand or on a schedule. It reads existing Claude Code, Codex and OpenCode history. It doesn't change agent settings or start an OTLP receiver.

Use a private folder outside the checkout. Anyone who can read the database can see timestamps, stable session hashes, project basenames, skill, tool and server names and command categories. A folder or tool name can itself be sensitive. Don't publish the database, generated reports or screenshots.

## Set up on Windows x64

Use PowerShell 7.4+, Docker Desktop with Linux containers, Python 3.9+ and the [Go build prerequisites](../../docs/gateway.md). Run from the repo root. This example assumes a new directory. To upgrade, keep the existing config, password, database and task.

```powershell
$ErrorActionPreference = 'Stop'
$root = Join-Path $env:LOCALAPPDATA 'agent-telemetry-local'
New-Item -ItemType Directory -Path $root, "$root/data" | Out-Null
Copy-Item server/duckdb/compose.yaml, server/duckdb/*.ps1, server/duckdb/provisioning $root -Recurse
Copy-Item server/duckdb/history.example.json "$root/agent-telemetry.json"
go build -trimpath -o "$root/agent-telemetry.exe" ./cmd/agent-telemetry
if ($LASTEXITCODE) { throw 'Build failed' }
python scripts/duckdb_dashboards.py "$root/dashboards"
if ($LASTEXITCODE) { throw 'Dashboard generation failed' }
Set-Location $root
.\agent-telemetry.exe history --details --dry-run --to analytics
if ($LASTEXITCODE) { throw 'Check the source files before continuing' }
```

Confirm the preview covers the expected agents. The [MotherDuck data source](https://github.com/motherduckdb/grafana-duckdb-datasource/releases/tag/v0.5.0) is unsigned. The profile permits this specific plugin, pins its archive digest, disables DuckDB external access and mounts history read-only. Use only on a trusted single-user machine. Grafana admins can execute SQL.

```powershell
$url = 'https://github.com/motherduckdb/grafana-duckdb-datasource/releases/download/v0.5.0/motherduck-duckdb-datasource-0.5.0.zip'
Invoke-WebRequest $url -OutFile plugin.zip -TimeoutSec 180
if ((Get-FileHash plugin.zip).Hash -ne '780c2d028c5fa718b2f0efbffefd83f1cb13c7a36e65b03a1e9382ca1265a0f7') {
    throw 'Unexpected data source archive'
}
Expand-Archive plugin.zip plugin
.\refresh.ps1
```

Create `admin.secret` here with only a unique random password from a password manager, stored as plain UTF-8 without a BOM. Keep the file private. Set `GRAFANA_PORT` in `.env` if 3001 is occupied. Start Grafana with `docker compose -p agent-history up -d`. Sign in as admin at [Coding agents](http://127.0.0.1:3001/d/agents/coding-agents?from=now-2y&to=now). Compare the sessions to `last-refresh.log` over a range covering the imported history. Use the top links for operations, work patterns and session history. Pick a time zone on Work patterns.

## Refresh and recovery

Run `.\schedule.ps1` once from a stable PowerShell installation to register **Agent Telemetry DuckDB** for the current user. The task runs immediately and checks for changed inputs every 15 minutes while signed in. Enable Docker Desktop at login for Grafana to return after a reboot. Grafana uses the Docker restart policy `unless-stopped`. Run `Get-ScheduledTaskInfo 'Agent Telemetry DuckDB'` to check the latest result. A successful run returns zero. The log timestamp changes only when data is published.

Each update copies the database, imports the full history into staging, closes the writer, then replaces the published file atomically. Budget disk space for three copies during a refresh. Grafana reopens the file on its next query. The previous successful database is retained as `previous.duckdb`. A failed import leaves the published copy in place. If a WAL remains after a crash, stop other writers and recover that database with a compatible DuckDB client before retrying. Never discard a WAL to force a refresh.

Use `.\refresh.ps1` for a forced scan after changes to skills, source roots or metadata that file timestamps do not capture. Imports upsert existing IDs. Deleting a transcript does not erase imported rows. Keep backups and manage retention separately. See [metric definitions](../../docs/gateway-reference.md#history) for interpretation.
