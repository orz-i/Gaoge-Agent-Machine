#Requires -Version 5.1
# Cross-build the six standalone CLI release binaries from a Windows host.
# Equivalent to scripts/build-release.sh; does not create a Git tag or upload.
#   .\scripts\build-release.ps1 [-OutputDirectory dist/v0.4.0]
param([string]$OutputDirectory)
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'guest-image.ps1')

$root = Split-Path -Parent $PSScriptRoot
Push-Location $root
$saved = @{ CGO_ENABLED = $env:CGO_ENABLED; GOOS = $env:GOOS; GOARCH = $env:GOARCH; GOTOOLCHAIN = $env:GOTOOLCHAIN }
$out = $null
$created = $false
$success = $false
try {
    $env:GOTOOLCHAIN = Get-GamGoToolchain
    $version = (Invoke-GamNative go @('run', './cmd/gam', 'version')).Trim()
    if (-not $version -or $version -notmatch '^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?$') {
        throw "unexpected GAM version: $version"
    }
    $nativeArch = (Invoke-GamNative go @('env', 'GOHOSTARCH')).Trim()
    if (-not $OutputDirectory) { $OutputDirectory = Join-Path 'dist' "v$version" }
    $out = if ([IO.Path]::IsPathRooted($OutputDirectory)) {
        [IO.Path]::GetFullPath($OutputDirectory)
    } else {
        [IO.Path]::GetFullPath((Join-Path $root $OutputDirectory))
    }
    if (Test-Path -LiteralPath $out) { throw "refusing to overwrite existing output directory: $out" }
    New-Item -ItemType Directory -Path $out -Force | Out-Null
    $created = $true

    foreach ($target in @(
            @{ OS = 'darwin'; Arch = 'arm64'; Ext = '' },
            @{ OS = 'darwin'; Arch = 'amd64'; Ext = '' },
            @{ OS = 'linux'; Arch = 'arm64'; Ext = '' },
            @{ OS = 'linux'; Arch = 'amd64'; Ext = '' },
            @{ OS = 'windows'; Arch = 'amd64'; Ext = '.exe' },
            @{ OS = 'windows'; Arch = 'arm64'; Ext = '.exe' }
        )) {
        $env:CGO_ENABLED = '0'
        $env:GOOS = $target.OS
        $env:GOARCH = $target.Arch
        $name = "gam-$($target.OS)-$($target.Arch)$($target.Ext)"
        Write-Information "Building $name" -InformationAction Continue
        Invoke-GamNative go @('build', '-trimpath', '-o', (Join-Path $out $name), './cmd/gam')
    }

    $native = Join-Path $out "gam-windows-$nativeArch.exe"
    if (Test-Path -LiteralPath $native) {
        $reported = (& $native version).Trim()
        if ($LASTEXITCODE -ne 0 -or $reported -ne $version) {
            throw "native artifact version check failed: expected $version, got $reported"
        }
    }
    $artifacts = @(Get-ChildItem -LiteralPath $out -File -Filter 'gam-*' | Sort-Object Name)
    if ($artifacts.Count -ne 6) { throw "expected six artifacts; found $($artifacts.Count)" }
    $buildInfo = Invoke-GamNative go (@('version', '-m') + @($artifacts | ForEach-Object FullName))
    Set-Content -LiteralPath (Join-Path $out 'BUILDINFO.txt') -Value $buildInfo -Encoding UTF8
    $manifest = $artifacts | ForEach-Object {
        "$( (Get-FileHash -LiteralPath $_.FullName -Algorithm SHA256).Hash.ToLowerInvariant() )  $($_.Name)"
    }
    if (@($manifest).Count -ne 6) { throw "expected six artifacts; found $(@($manifest).Count)" }
    Set-Content -LiteralPath (Join-Path $out 'SHA256SUMS') -Value $manifest -Encoding ascii
    $success = $true
    Write-Information "Built GAM $version release artifacts: $out" -InformationAction Continue
} finally {
    foreach ($key in @($saved.Keys)) {
        if ($null -eq $saved[$key]) { Remove-Item "env:$key" -ErrorAction SilentlyContinue }
        else { Set-Item "env:$key" -Value $saved[$key] }
    }
    Pop-Location
    if ($created -and -not $success) { Remove-Item -LiteralPath $out -Recurse -Force -ErrorAction SilentlyContinue }
}
