# Shared helpers for the PowerShell 7 acceptance scripts (verify-*.ps1).
# Dot-source only. Every native command that exits nonzero throws, so a script
# stops at the first failed step and its finally block cleans up.
Set-StrictMode -Version 3.0
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $true

$GamRoot = Split-Path -Parent $PSScriptRoot

function Write-GamStep([string]$Message) {
    Write-Host "==> $Message"
}

# New-GamPrivateDir creates a uniquely named temporary directory whose
# protected DACL grants only the current user, SYSTEM and Administrators, the
# rule gam applies to its token file and state directory. Files created below
# it inherit that DACL. It is never inside the repository.
function New-GamPrivateDir([string]$Prefix) {
    $path = Join-Path ([IO.Path]::GetTempPath()) ($Prefix + [Guid]::NewGuid().ToString('N').Substring(0, 12))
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

function Remove-GamDir([string]$Path) {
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
    $hostAddress = $env:GAM_DOCKER_HOST
    if (-not $hostAddress) { $hostAddress = $env:DOCKER_HOST }
    if (-not $hostAddress) { $hostAddress = (docker context inspect --format '{{.Endpoints.docker.Host}}').Trim() }
    $env:DOCKER_HOST = $hostAddress
    $env:GAM_DOCKER_HOST = $hostAddress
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
    foreach ($k in $Environment.Keys) {
        $saved[$k] = [Environment]::GetEnvironmentVariable($k)
        [Environment]::SetEnvironmentVariable($k, $Environment[$k])
    }
    try { & $Script } finally {
        foreach ($k in $saved.Keys) { [Environment]::SetEnvironmentVariable($k, $saved[$k]) }
    }
}

# Build-GamGuestImage is scripts/build-guest.sh and build-desktop.sh: a
# static Linux gam for the engine architecture in a context holding only it.
function Build-GamGuestImage([string]$Tag, [string]$Base, [string]$Arch, [string]$Dockerfile) {
    $context = New-GamPrivateDir 'gam-image-'
    try {
        Invoke-GamWithEnv @{ CGO_ENABLED = '0'; GOOS = 'linux'; GOARCH = $Arch } {
            go build -trimpath -o (Join-Path $context 'gam') ./cmd/gam
        }
        docker build --platform "linux/$Arch" --build-arg "BASE_IMAGE=$Base" -f (Join-Path $GamRoot $Dockerfile) -t $Tag $context
    } finally {
        Remove-GamDir $context
    }
}

function Remove-GamImage([string]$Tag) {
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
        Write-Warning 'SKIPPING -race: it needs cgo and a C compiler (gcc or clang on PATH); tests run without the race detector'
        return $false
    }
}

# Invoke-GamGoTest runs go test, with -race and cgo when $Race is set.
function Invoke-GamGoTest([bool]$Race, [string[]]$Arguments) {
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

function Assert-Gam([bool]$Condition, [string]$Message) {
    if (-not $Condition) { throw "assertion failed: $Message" }
}

# Windows PowerShell is present on every Windows 10/11 host, so local
# workloads use it rather than a POSIX shell.
function Get-GamPowerShell([string]$Script) {
    return @('powershell.exe', '-NoLogo', '-NoProfile', '-NonInteractive', '-Command', $Script)
}
