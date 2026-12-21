# Windows

The Go gateway supports Claude Code, Codex CLI and OpenCode. See the [setup and configuration guide](../gateway.md). The Python service installer targets Linux and macOS.

## Build and verify

Use Go 1.27.5 or a newer patched version. For a SQLite installation, build a CLI and a separate background executable that starts without a console window.

```powershell
go build -tags sqlite_only -trimpath -ldflags "-s -w" -o agent-telemetry.exe ./cmd/agent-telemetry
go build -tags sqlite_only -trimpath -ldflags "-H windowsgui -s -w" -o gateway-background.exe ./cmd/agent-telemetry
```

Run `gateway-background.exe install` to register the background executable at logon. Use `agent-telemetry.exe` for commands that print output.

For DuckDB and the full test suite, enable CGO and put UCRT MinGW-w64 x64 first on PATH.

```powershell
go test -race ./...
go build -ldflags "-s -w" -o agent-telemetry.exe ./cmd/agent-telemetry
```

Use a private installation directory under LocalAppData and check the inherited ACL. Run apply under your normal user. Confirm a new session appears in report and the selected routes drain in status. `install` uses a logon task under your account. Keep the executable and configuration under that account.
