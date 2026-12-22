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
Push-Location $workbench
try {
    & go run ./cmd/portable -stage -arch $Arch
    if ($LASTEXITCODE -ne 0) { throw "GAM candidate verification failed: $LASTEXITCODE" }
    & go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.9 build -platform "windows/$Arch" -skip-installer -o bin/portable
    if ($LASTEXITCODE -ne 0) { throw "MyGo portable build failed: $LASTEXITCODE" }
    & go run ./cmd/portable -arch $Arch
    if ($LASTEXITCODE -ne 0) { throw "Portable validation/archive failed: $LASTEXITCODE" }
} finally { Pop-Location }
