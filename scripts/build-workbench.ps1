#Requires -Version 5.1
<# Build the independent MyGo workbench module. No dependencies are installed. #>
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$desktop = Join-Path $root 'desktop'
$goVersion = (& go env GOVERSION).Trim()
if ([version]($goVersion -replace '^go', '') -lt [version]'1.27.3') {
    throw "GAM workbench requires Go 1.27.3 or newer; found $goVersion"
}
Push-Location $desktop
try {
    Write-Host "Building desktop module with $goVersion (requires Go 1.27.3+)"
    New-Item -ItemType Directory -Force -Path (Join-Path $desktop 'bin') | Out-Null
    & go build -trimpath -o (Join-Path $desktop 'bin/gam-workbench.exe') ./cmd/gam-workbench
    if ($LASTEXITCODE -ne 0) { throw "go build failed with exit code $LASTEXITCODE" }
} finally {
    Pop-Location
}
