#Requires -Version 5.1
<# Local portable Windows build. Downloads Go modules and MyGo's verified DLL only. #>
param([ValidateSet('amd64', 'arm64')][string]$Arch = 'amd64')
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$workbench = Join-Path $root 'workbench'
$goVersion = (& go env GOVERSION).Trim()
if ([version]($goVersion -replace '^go', '') -lt [version]'1.27.3') {
    throw "GAM workbench requires Go 1.27.3 or newer; found $goVersion"
}
$oldGOOS = $env:GOOS
$oldGOARCH = $env:GOARCH
try {
    Write-Information "Building matching GAM CLI and native MyGo beta.9 UI for windows/$Arch" -InformationAction Continue
    New-Item -ItemType Directory -Force -Path (Join-Path $workbench 'bin') | Out-Null
    Push-Location $root
    try {
        $env:GOOS = 'windows'
        $env:GOARCH = $Arch
        & go build -mod=readonly -trimpath -o (Join-Path $workbench 'bin/gam.exe') ./cmd/gam
        if ($LASTEXITCODE -ne 0) { throw "GAM build failed: $LASTEXITCODE" }
    } finally { Pop-Location }
    if ($null -eq $oldGOOS) { Remove-Item Env:GOOS -ErrorAction SilentlyContinue } else { $env:GOOS = $oldGOOS }
    if ($null -eq $oldGOARCH) { Remove-Item Env:GOARCH -ErrorAction SilentlyContinue } else { $env:GOARCH = $oldGOARCH }
    Push-Location $workbench
    try {
        & go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.9 build -platform "windows/$Arch" -skip-installer -o bin/portable
        if ($LASTEXITCODE -ne 0) { throw "MyGo portable build failed: $LASTEXITCODE" }
        & go run ./cmd/portable -arch $Arch
        if ($LASTEXITCODE -ne 0) { throw "Portable validation/archive failed: $LASTEXITCODE" }
    } finally { Pop-Location }
} finally {
    if ($null -eq $oldGOOS) { Remove-Item Env:GOOS -ErrorAction SilentlyContinue } else { $env:GOOS = $oldGOOS }
    if ($null -eq $oldGOARCH) { Remove-Item Env:GOARCH -ErrorAction SilentlyContinue } else { $env:GOARCH = $oldGOARCH }
}
