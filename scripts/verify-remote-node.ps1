#Requires -Version 7.4
# Opt-in cross-network fixture on a native Windows host: the PowerShell 7
# equivalent of verify-remote-node.sh. The Windows Go Client connects through
# a loopback-only published port to a Linux mTLS node inside a disposable
# Docker Desktop container. It requires a preloaded image and no other
# device; it is not two-device acceptance (see docs/REMOTE_ACCEPTANCE.md).
#   pwsh -File scripts/verify-remote-node.ps1
[CmdletBinding()]
param()
. (Join-Path $PSScriptRoot 'verify-common.ps1')

$savedEnvironment = Save-GamEnvironment @('DOCKER_HOST', 'GAM_DOCKER_HOST', 'GAM_REMOTE_DOCKER_IMAGE', 'GAM_REMOTE_LINUX_BINARY')
Push-Location $GamRoot
$tmp = $null
try {
    $arch = Initialize-GamDocker
    $env:GAM_REMOTE_DOCKER_IMAGE = if ($env:GAM_REMOTE_DOCKER_IMAGE) { $env:GAM_REMOTE_DOCKER_IMAGE } else { 'node:24-bookworm-slim' }
    docker image inspect $env:GAM_REMOTE_DOCKER_IMAGE *> $null
    $tmp = New-GamPrivateDir 'gam-verify-node-'
    $env:GAM_REMOTE_LINUX_BINARY = Join-Path $tmp 'gam-linux'
    Invoke-GamWithEnv @{ CGO_ENABLED = '0'; GOOS = 'linux'; GOARCH = $arch } {
        go build -trimpath -o $env:GAM_REMOTE_LINUX_BINARY ./cmd/gam
    }
    $race = Test-GamRace
    Invoke-GamGoTest $race @('-v', '-count=1', '-timeout', '120s', '-run', '^TestRemoteDockerNode$', './integration') -ReportName 'remote-node-tests.jsonl'
    Write-Information "`nremote node fixture PASS" -InformationAction Continue
} finally {
    Pop-Location
    Remove-GamDir $tmp
    Restore-GamEnvironment $savedEnvironment
}
