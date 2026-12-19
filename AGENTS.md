# agent-telemetry: guide for agents

This repo sets up coding-agent telemetry on any device and runs the central server. Devices differ by OS, so the repo
is where setup knowledge lives: when you set up a device and hit something OS-specific, fix it here, not in a one-off
prompt or a local script.

## Set up a device

1. Read `README.md`, `docs/client.md` and your OS page in `docs/platforms/`.
2. If the server is reachable over ssh (the usual case), run setup with the server's ssh alias. Secrets are read from
   the server and never shown:
   `client/agent-telemetry setup --server-ssh HOST --server-dir PATH/TO/server --tunnel --device NAME`
   plus `--tee-hosts ...` if an organization pins the agent's telemetry (see `docs/tee-proxy.md`).
3. Prove it works, using the checks in your platform page: `status`, a fresh agent session's spans and metrics on the
   server with `host.name = NAME`, fresh transcript rows with `host = NAME`.

## Rules

- **No private data in git:** no tokens, passwords, hostnames of a specific organization, personal paths, emails.
  Org-specific values (tee hosts, ssh aliases, server paths) are command-line inputs; they end up only in
  `~/.config/agent-telemetry/config.json` on the device. Run `git diff --cached` and look before every commit.
- **Never print secrets** to chat or logs. Read them into variables, check lengths only.
- **OS-specific behaviour goes in code paths keyed on the platform** (`IS_MAC` in `client/agent-telemetry`) and is
  written down in `docs/platforms/<os>.md` under "Known issues", with the date and the version you saw it on.
- **Test on the OS you changed.** Update the "Tested" column in `docs/agents.md` and the platform page when you confirm
  something works.
- Keep the client stdlib-only Python 3.9+, and keep `setup` re-runnable (it merges with the saved config).
- Server changes must stay idempotent: schema changes go in `server/clickhouse/schema.sql` with `IF NOT EXISTS` /
  `OR REPLACE`, and `./migrate.sh` must keep working on an existing volume.
- Commit messages say which OS and what was verified, e.g. `client(macos): ... (verified on macOS 26, Claude Code 2.x)`.

## Layout

| Path | What |
|---|---|
| `cmd/agent-telemetry/` | Go gateway CLI entry point |
| `internal/` | Go gateway packages: config, pipeline (privacy filter), gateway (receiver, queue), sink, history, agentconfig, service |
| `e2e/` | live end-to-end test against a running server (`make e2e`) |
| `server/` | Docker stack, schema, migrations, Grafana provisioning |
| `client/agent-telemetry` | device CLI: setup, status, import, uninstall |
| `client/import_transcripts.py` | transcript shipper |
| `client/proxy/` | tee proxy addon (and a Linux Docker runner) |
| `docs/platforms/` | per-OS notes: prerequisites, services used, checks, known issues |
