#Requires -Version 7.4
# Shared helpers for the PowerShell 7 acceptance scripts (verify-*.ps1).
# Dot-source only. Every native command that exits nonzero throws, so a script
# stops at the first failed step and its finally block cleans up.
Set-StrictMode -Version 3.0
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $true

$GamRoot = Split-Path -Parent $PSScriptRoot
# Build-GamGuestImage, shared with build-guest.ps1 and build-desktop.ps1.
. (Join-Path $PSScriptRoot 'guest-image.ps1')

function Write-GamStep([string]$Message) {
    Write-Information "==> $Message" -InformationAction Continue
}

function Assert-GamCommand([string[]]$Names) {
    foreach ($name in $Names) {
        [void](Get-Command -Name $name -CommandType Application -ErrorAction Stop)
    }
}

function Save-GamEnvironment([string[]]$Names) {
    $saved = @{}
    foreach ($name in $Names) { $saved[$name] = [Environment]::GetEnvironmentVariable($name, 'Process') }
    return $saved
}

function Restore-GamEnvironment([hashtable]$Saved) {
    foreach ($name in $Saved.Keys) { [Environment]::SetEnvironmentVariable($name, $Saved[$name], 'Process') }
}

# A byte[] in a PowerShell pipeline is enumerated and formatted as decimal
# lines. Write directly to the child's stream instead, without a final newline.
function Invoke-GamNativeWithInput([string]$Command, [string[]]$Arguments, [byte[]]$InputBytes) {
    $info = [Diagnostics.ProcessStartInfo]::new()
    $info.FileName = (Get-Command -Name $Command -CommandType Application -ErrorAction Stop).Source
    $info.UseShellExecute = $false
    $info.RedirectStandardInput = $true
    $info.RedirectStandardOutput = $true
    $info.RedirectStandardError = $true
    $info.WorkingDirectory = (Get-Location).ProviderPath
    foreach ($argument in $Arguments) { $info.ArgumentList.Add($argument) }
    $process = [Diagnostics.Process]::new()
    $process.StartInfo = $info
    $started = $false
    try {
        $started = $process.Start()
        $stdout = $process.StandardOutput.ReadToEndAsync()
        $stderr = $process.StandardError.ReadToEndAsync()
        try { $process.StandardInput.BaseStream.Write($InputBytes, 0, $InputBytes.Length) }
        finally { $process.StandardInput.Close() }
        $process.WaitForExit()
        $output = $stdout.GetAwaiter().GetResult()
        $errorOutput = $stderr.GetAwaiter().GetResult()
        if ($process.ExitCode -ne 0) { throw "$Command failed with exit code $($process.ExitCode): $errorOutput" }
        if ($output) { return $output }
    } finally {
        if ($started -and -not $process.HasExited) { $process.Kill($true); $process.WaitForExit() }
        $process.Dispose()
    }
}

# New-GamPrivateDir creates a uniquely named temporary directory whose
# protected DACL grants only the current user, SYSTEM and Administrators, the
# rule gam applies to its token file and state directory. Files created below
# it inherit that DACL. It is never inside the repository.
function New-GamPrivateDir {
    [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSUseShouldProcessForStateChangingFunctions', '', Justification = 'Acceptance fixture creation is mandatory; callers do not expose WhatIf.')]
    param([string]$Prefix)
    $path = Join-Path ([IO.Path]::GetTempPath()) ($Prefix + [Guid]::NewGuid().ToString('N').Substring(0, 12))
    if ([IO.Path]::GetFullPath($path).StartsWith($GamRoot + [IO.Path]::DirectorySeparatorChar, [StringComparison]::OrdinalIgnoreCase)) {
        throw 'temporary directory must be outside the repository'
    }
    $user = [Security.Principal.WindowsIdentity]::GetCurrent().User
    $security = [Security.AccessControl.DirectorySecurity]::new()
    $security.SetAccessRuleProtection($true, $false)
    $inherit = [Security.AccessControl.InheritanceFlags]'ContainerInherit, ObjectInherit'
    foreach ($sid in @($user, [Security.Principal.SecurityIdentifier]'S-1-5-18', [Security.Principal.SecurityIdentifier]'S-1-5-32-544')) {
        $rule = [Security.AccessControl.FileSystemAccessRule]::new($sid, 'FullControl', $inherit, 'None', 'Allow')
        $security.AddAccessRule($rule)
    }
    [void][IO.FileSystemAclExtensions]::Create([IO.DirectoryInfo]::new($path), $security)
    $full = (Resolve-Path -LiteralPath $path).ProviderPath
    if ($full.StartsWith($GamRoot + [IO.Path]::DirectorySeparatorChar, [StringComparison]::OrdinalIgnoreCase)) {
        throw "temporary directory $full is inside the repository"
    }
    return $full
}

function Remove-GamDir {
    [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSUseShouldProcessForStateChangingFunctions', '', Justification = 'Always clean up the private temporary fixture, including after a failed acceptance step.')]
    param([string]$Path)
    if ($Path -and (Test-Path -LiteralPath $Path)) {
        # Late writers (a browser or a reaped workload) can briefly hold files.
        for ($i = 0; $i -lt 20; $i++) {
            try { Remove-Item -LiteralPath $Path -Recurse -Force; return } catch { Start-Sleep -Milliseconds 250 }
        }
        Write-Warning "could not remove $Path"
    }
}

# Initialize-GamDocker selects the Docker Engine the same way as the shell
# scripts (GAM_DOCKER_HOST, DOCKER_HOST, then the current context) and
# returns the engine architecture as a Go GOARCH.
function Initialize-GamDocker {
    Assert-GamCommand @('docker', 'go')
    $hostAddress = $env:GAM_DOCKER_HOST
    if (-not $hostAddress) { $hostAddress = $env:DOCKER_HOST }
    if (-not $hostAddress) { $hostAddress = (docker context inspect --format '{{.Endpoints.docker.Host}}').Trim() }
    $env:DOCKER_HOST = $hostAddress
    $env:GAM_DOCKER_HOST = $hostAddress
    if ((docker info --format '{{.OSType}}').Trim() -ne 'linux') { throw 'acceptance requires a Linux Docker Engine' }
    $arch = (docker info --format '{{.Architecture}}').Trim()
    switch ($arch) {
        { $_ -in 'aarch64', 'arm64' } { return 'arm64' }
        { $_ -in 'x86_64', 'amd64' } { return 'amd64' }
        default { throw "unsupported Docker architecture $arch" }
    }
}

# Invoke-GamWithEnv runs a script block with temporary environment values
# and restores the previous values afterwards.
function Invoke-GamWithEnv([hashtable]$Environment, [scriptblock]$Script) {
    $saved = @{}
    try {
        foreach ($k in $Environment.Keys) {
            $saved[$k] = [Environment]::GetEnvironmentVariable($k, 'Process')
            [Environment]::SetEnvironmentVariable($k, $Environment[$k], 'Process')
        }
        & $Script
    } finally {
        Restore-GamEnvironment $saved
    }
}

function Remove-GamImage {
    [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSUseShouldProcessForStateChangingFunctions', '', Justification = 'Always clean up the uniquely tagged image created by the acceptance run.')]
    param([string]$Tag)
    if ($Tag) {
        try { docker image rm $Tag *> $null } catch { Write-Warning "could not remove image $Tag" }
    }
}

# Test-GamRace reports whether the race detector works here. It needs cgo
# and a C compiler (for example llvm-mingw on PATH).
function Test-GamRace {
    try {
        Invoke-GamWithEnv @{ CGO_ENABLED = '1' } { go test -race -count=1 -run '^$' ./internal/platform *> $null }
        Write-GamStep 'race detector available (CGO_ENABLED=1)'
        return $true
    } catch {
        if ($env:GAM_QUALITY_REPORT_DIR) {
            throw 'quality acceptance requires -race with cgo and an available C compiler (gcc or clang on PATH)'
        }
        Write-Warning 'SKIPPING -race: it needs cgo and a C compiler (gcc or clang on PATH); tests run without the race detector'
        return $false
    }
}

# Quality runs capture native stdout verbatim; stderr remains on the console.
# Exit inside the script block still runs the environment and caller cleanup.
function Invoke-GamGoTest([bool]$Race, [string[]]$Arguments, [string]$ReportName) {
    if ($env:GAM_QUALITY_REPORT_DIR -and $ReportName) {
        if (-not $Race) { throw 'quality acceptance requires -race' }
        $report = Join-Path $env:GAM_QUALITY_REPORT_DIR $ReportName
        Invoke-GamWithEnv @{ CGO_ENABLED = '1' } {
            $PSNativeCommandUseErrorActionPreference = $false
            go test -race -json @Arguments > $report
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        }
        return
    }
    if ($Race) {
        Invoke-GamWithEnv @{ CGO_ENABLED = '1' } { go test -race @Arguments }
    } else {
        go test @Arguments
    }
}

function ConvertFrom-GamChunk($Chunk) {
    if (-not $Chunk.data) { return '' }
    return [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($Chunk.data))
}

# Wait-GamOperation polls a query script block until the receipt is terminal
# or unknown and returns it.
function Wait-GamOperation([scriptblock]$Query, [int]$TimeoutSeconds = 60) {
    $deadline = [DateTime]::UtcNow.AddSeconds($TimeoutSeconds)
    while ([DateTime]::UtcNow -lt $deadline) {
        $r = & $Query | ConvertFrom-Json
        if ($r.state -in 'succeeded', 'failed', 'cancelled', 'unknown') { return $r }
        Start-Sleep -Milliseconds 100
    }
    throw 'operation did not finish'
}

# New-GamToken returns 32 random bytes as hex, like the shell scripts'
# openssl rand -hex 32.
function New-GamToken {
    [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSUseShouldProcessForStateChangingFunctions', '', Justification = 'Returns random text without changing persistent state.')]
    param()
    return [Convert]::ToHexString([Security.Cryptography.RandomNumberGenerator]::GetBytes(32)).ToLowerInvariant()
}

function Assert-Gam([bool]$Condition, [string]$Message) {
    if (-not $Condition) { throw "assertion failed: $Message" }
}

# Windows PowerShell is present on every Windows 10/11 host, so local
# workloads use it rather than a POSIX shell.
function Get-GamPowerShell([string]$Script) {
    return @('powershell.exe', '-NoLogo', '-NoProfile', '-NonInteractive', '-Command', $Script)
}
