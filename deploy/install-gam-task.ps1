#Requires -Version 5.1
# Register `gam serve` as a Scheduled Task of the current user that starts at
# logon. Windows counterpart of deploy/gam.service: no administrator rights,
# no Windows service. The task runs only while the user is logged on, with the
# user's normal (non-elevated) token. By default the task passes
# --detach-console so no console window lingers after startup; stop it with
# Stop-ScheduledTask. Use -ShowConsole to keep the console window open; Ctrl+C
# or closing that window shuts the service down gracefully.
#
#   .\deploy\install-gam-task.ps1 -WhatIf      # show the command, register nothing
#   .\deploy\install-gam-task.ps1              # register (replaces an existing task)
#   .\deploy\install-gam-task.ps1 -Unregister  # remove the task
#
# The token file must already exist and be private (see README). Add Docker,
# Browser or TLS flags with -ExtraArguments, for example
#   -ExtraArguments '--docker-scope', 'personal', '--image', 'gaoge-agent-machine:dev'
# Works with Windows PowerShell 5.1 and PowerShell 7.
[CmdletBinding(SupportsShouldProcess)]
param(
    [string]$Gam = (Join-Path $env:LOCALAPPDATA 'Programs\gam\gam.exe'),
    [string]$TokenFile = (Join-Path $env:APPDATA 'gam\token'),
    [string]$Workspace = (Join-Path $env:USERPROFILE 'gam-workspace'),
    [string]$StateDir = (Join-Path $env:LOCALAPPDATA 'gam\operations'),
    [string]$Listen = '127.0.0.1:8787',
    [string[]]$ExtraArguments = @(),
    [string]$TaskName = 'Gaoge Agent Machine',
    [switch]$Unregister,
    [switch]$ShowConsole
)
$ErrorActionPreference = 'Stop'

# Quote one argument for CommandLineToArgvW, which Go uses to split the
# command line: backslashes are literal except before a double quote.
function Format-GamArgument([string]$Value) {
    if ($Value -and $Value -notmatch '[\s"]') { return $Value }
    $out = '"'
    $slashes = 0
    foreach ($c in $Value.ToCharArray()) {
        if ($c -eq '\') { $slashes++; continue }
        if ($c -eq '"') { $out += ('\' * (2 * $slashes + 1)) + '"' } else { $out += ('\' * $slashes) + $c }
        $slashes = 0
    }
    $out + ('\' * (2 * $slashes)) + '"'
}

$user = [Security.Principal.WindowsIdentity]::GetCurrent().Name
if ($Unregister) {
    if ($PSCmdlet.ShouldProcess($TaskName, 'Unregister scheduled task')) {
        Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false
    }
    return
}

foreach ($file in @($Gam, $TokenFile)) {
    if (-not (Test-Path -LiteralPath $file -PathType Leaf)) { throw "not found: $file" }
}
if (-not (Test-Path -LiteralPath $Workspace -PathType Container)) { throw "workspace not found: $Workspace" }
$Gam = (Resolve-Path -LiteralPath $Gam).ProviderPath
$detachArguments = @()
if (-not $ShowConsole) { $detachArguments = @('--detach-console') }
$serveArgs = @('serve') + $detachArguments + @('--listen', $Listen, '--token-file', $TokenFile, '--workspace', $Workspace, '--state-dir', $StateDir) + $ExtraArguments
$line = ($serveArgs | ForEach-Object { Format-GamArgument $_ }) -join ' '

$action = New-ScheduledTaskAction -Execute $Gam -Argument $line -WorkingDirectory (Split-Path -Parent $Gam)
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $user
$principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Limited
# No execution time limit; restart after a crash. Durable Operation workers
# are detached from the service and are not cancelled by stopping it.
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew `
    -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
$task = New-ScheduledTask -Action $action -Trigger $trigger -Principal $principal -Settings $settings `
    -Description 'Gaoge Agent Machine (local operator service)'

if ($PSCmdlet.ShouldProcess("$TaskName for $user", "Register scheduled task at logon: `"$Gam`" $line")) {
    Register-ScheduledTask -TaskName $TaskName -InputObject $task -Force | Out-Null
    Write-Output "registered '$TaskName'; start it now with: Start-ScheduledTask -TaskName '$TaskName'"
}
