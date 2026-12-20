# Windows local history. The only writer publishes a closed, checkpointed file.
param([switch]$IfChanged)

$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath $PSScriptRoot
$lock = [IO.File]::Open("$PSScriptRoot\refresh.lock", 'OpenOrCreate', 'ReadWrite', 'None')
try {
    $config = Get-Content -LiteralPath .\agent-telemetry.json -Raw | ConvertFrom-Json
    $dest = @($config.destinations)
    if ($dest.Count -ne 1 -or $dest[0].type -ne 'duckdb' -or $dest[0].name -ne 'analytics' -or
        $dest[0].path -ne 'staging.duckdb') {
        throw 'Expected only the local analytics destination at staging.duckdb'
    }
    $db = "$PSScriptRoot\data\history.duckdb"
    $stage = "$PSScriptRoot\staging.duckdb"
    if ((Test-Path -LiteralPath "$stage.wal") -or (Test-Path -LiteralPath "$db.wal")) {
        throw 'Unexpected WAL. Check the previous writer before publishing.'
    }
    # Capture source changes before scanning so writes during import trigger the next run.
    $codex = $env:CODEX_HOME ?? "$HOME\.codex"
    $claude = $env:CLAUDE_CONFIG_DIR ?? "$HOME\.claude"
    $xdg = $env:XDG_DATA_HOME ?? "$HOME\.local\share"
    $sources = foreach ($folder in "$codex\sessions", "$codex\archived_sessions", "$claude\projects") {
        if (Test-Path -LiteralPath $folder) {
            Get-ChildItem -LiteralPath $folder -File -Filter '*.jsonl' -Recurse
        }
    }
    $inputs = @($sources) + @(Get-Item -LiteralPath .\agent-telemetry.json, .\agent-telemetry.exe)
    foreach ($file in "$xdg\opencode\opencode.db", "$xdg\opencode\opencode.db-wal") {
        if (Test-Path -LiteralPath $file) { $inputs += Get-Item -LiteralPath $file }
    }
    $stamps = $inputs | ForEach-Object { "$($_.FullName)|$($_.Length)|$($_.LastWriteTimeUtc.Ticks)" }
    $hash = [Convert]::ToHexString([Security.Cryptography.SHA256]::HashData([Text.Encoding]::UTF8.GetBytes(($stamps -join "|"))))
    if ($IfChanged -and (Test-Path -LiteralPath $db) -and (Test-Path .\last-input.sha256) -and
        $hash -eq (Get-Content .\last-input.sha256)) {
        return
    }
    if (Test-Path -LiteralPath $db) {
        [IO.File]::Copy($db, $stage, $true)
    }
    $result = & .\agent-telemetry.exe history --details --to analytics
    if ($LASTEXITCODE -ne 0 -or !(Test-Path -LiteralPath $stage) -or (Test-Path -LiteralPath "$stage.wal")) {
        throw 'Import failed. Previous snapshot remains available.'
    }
    if (Test-Path -LiteralPath $db) {
        [IO.File]::Replace($stage, $db, "$PSScriptRoot\previous.duckdb")
    } else {
        [IO.File]::Move($stage, $db)
    }
    $hash | Set-Content -LiteralPath .\last-input.sha256
    @([DateTime]::UtcNow.ToString('o')) + $result | Set-Content -LiteralPath .\last-refresh.log
} finally {
    $lock.Dispose()
}
