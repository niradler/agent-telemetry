# Windows

The Go gateway supports Claude Code, Codex CLI and OpenCode. See the [setup and configuration guide](../gateway.md). The Python service installer targets Linux and macOS.

## Build and verify

Use Go 1.27.5 or newer patched Go, CGO enabled, and UCRT MinGW-w64 x64 first on PATH.

```powershell
go test -race ./...
go build -ldflags "-s -w" -o agent-telemetry.exe ./cmd/agent-telemetry
```

Use a private installation directory under LocalAppData and check the inherited ACL. Run apply under your normal user. Confirm a new session appears in report and the selected routes drain in status. `install` uses a logon task under your account. Keep the executable and configuration under that account.

## Tested and known issues

- 2026-12-19, Windows amd64, Go 1.27.5. The default GCC 15.2 MSVCRT build failed to link the DuckDB static library. WinLibs UCRT 16.2 linked and passed the storage tests.
- Claude Code 2.1.152 and Codex CLI 0.174.0 sent all three signals with isolated config directories. OpenCode 2.3.0 sent logs and traces through the standalone launcher. Its LLM.stream span identified the model. No native OpenCode metrics observed.
- A separate process cannot open DuckDB while the gateway owns it. Use report, or select SQLite for concurrent SQL access.
- 2026-12-21, Windows amd64, Go 1.27.5. Verified the SQLite-only build with CGO disabled, concurrent SQL reads, user task startup, and OpenCode 2.3.0 shared service logs and traces after restart. A SYSTEM task cannot be managed from a normal shell. Use a user task for a user-owned installation. Full reboot and multi-user operation remain untested.
