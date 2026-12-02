#Requires -Version 5.1
# Shared helper for build-guest.ps1 and build-desktop.ps1. Dot-source only.
# Works with Windows PowerShell 5.1 and PowerShell 7.

function Get-GamGoToolchain {
    $root = Split-Path -Parent $PSScriptRoot
    $content = [IO.File]::ReadAllText((Join-Path $root 'go.mod'))
    $toolchain = [regex]::Match($content, '(?m)^toolchain[ \t]+(go\d+\.\d+\.\d+)[ \t]*\r?$')
    if (-not $toolchain.Success) { throw 'go.mod must declare an exact Go toolchain' }
    return $toolchain.Groups[1].Value
}

function Invoke-GamNative {
    param([string]$Command, [string[]]$Arguments)
    # Docker writes build progress to stderr. Windows PowerShell 5.1 turns
    # redirected native stderr into error records, which 'Stop' would make
    # fatal; rely on the exit code instead.
    $ErrorActionPreference = 'Continue'
    & $Command @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "$Command $($Arguments -join ' ') failed with exit code $LASTEXITCODE"
    }
}

function Build-GamGuestImage {
    param([string]$Tag, [string]$Base, [string]$Arch, [string]$Dockerfile)
    $root = Split-Path -Parent $PSScriptRoot
    if (-not $Arch) {
        # The guest binary must match the Linux engine (Docker Desktop runs a
        # Linux VM whose architecture can differ from the Windows host).
        $Arch = (& docker version --format '{{.Server.Arch}}')
        if ($LASTEXITCODE -ne 0 -or -not $Arch) { throw 'cannot determine the Docker server architecture' }
        $Arch = $Arch.Trim()
    }
    $tmp = Join-Path ([IO.Path]::GetTempPath()) ('gam-image-' + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    $saved = @{ CGO_ENABLED = $env:CGO_ENABLED; GOOS = $env:GOOS; GOARCH = $env:GOARCH; GOTOOLCHAIN = $env:GOTOOLCHAIN }
    Push-Location $root
    try {
        $env:GOTOOLCHAIN = Get-GamGoToolchain
        $env:CGO_ENABLED = '0'; $env:GOOS = 'linux'; $env:GOARCH = $Arch
        # The output has no .exe suffix: it is the Linux /usr/local/bin/gam.
        Invoke-GamNative go @('build', '-trimpath', '-o', (Join-Path $tmp 'gam'), './cmd/gam')
        Invoke-GamNative docker @('build', '--platform', "linux/$Arch", '--build-arg', "BASE_IMAGE=$Base",
            '-f', (Join-Path $root $Dockerfile), '-t', $Tag, $tmp)
    } finally {
        foreach ($k in @($saved.Keys)) {
            if ($null -eq $saved[$k]) { Remove-Item "env:$k" -ErrorAction SilentlyContinue } else { Set-Item "env:$k" -Value $saved[$k] }
        }
        Pop-Location
        Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }
}
