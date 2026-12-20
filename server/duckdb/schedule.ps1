# Install as the current, interactive user. No credentials or elevated privileges.
$ErrorActionPreference = 'Stop'
$name = 'Agent Telemetry DuckDB'
$exe = Join-Path $PSHOME 'pwsh.exe'
$script = Join-Path $PSScriptRoot 'refresh.ps1'
$action = New-ScheduledTaskAction -Execute $exe -WorkingDirectory $PSScriptRoot -Argument (
    '-NoProfile -NonInteractive -WindowStyle Hidden -File "' + $script + '" -IfChanged')
$trigger = New-ScheduledTaskTrigger -Once -At (Get-Date).AddMinutes(15) -RepetitionInterval (New-TimeSpan -Minutes 15)
$options = New-ScheduledTaskSettingsSet -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -MultipleInstances IgnoreNew -ExecutionTimeLimit (New-TimeSpan -Minutes 10)
$user = [Security.Principal.WindowsIdentity]::GetCurrent().Name
$principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Limited
Register-ScheduledTask -TaskName $name -Action $action -Trigger $trigger -Settings $options -Principal $principal | Out-Null
Start-ScheduledTask -TaskName $name
