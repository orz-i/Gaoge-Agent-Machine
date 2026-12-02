#Requires -Version 7.4
# M4 acceptance on a native Windows host: the PowerShell 7 equivalent of
# verify-v03.sh. It deliberately requires an actual browser and desktop guest.
#   $env:GAM_BROWSER_EXECUTABLE = 'C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe'
#   pwsh -File scripts/verify-v03.ps1
# GAM_DOCKER_DESKTOP_IMAGE selects a prebuilt desktop guest; without it a
# uniquely tagged one is built from Dockerfile.desktop and removed afterwards.
[CmdletBinding()]
param()
. (Join-Path $PSScriptRoot 'verify-common.ps1')

if (-not $env:GAM_BROWSER_EXECUTABLE) {
    throw 'Set GAM_BROWSER_EXECUTABLE to an explicitly installed Chrome or Edge executable (msedge.exe or chrome.exe)'
}
if (-not (Test-Path -LiteralPath $env:GAM_BROWSER_EXECUTABLE -PathType Leaf) -or [IO.Path]::GetExtension($env:GAM_BROWSER_EXECUTABLE) -ne '.exe') {
    throw "GAM_BROWSER_EXECUTABLE is not an existing .exe file: $env:GAM_BROWSER_EXECUTABLE"
}
$savedEnvironment = Save-GamEnvironment @('DOCKER_HOST', 'GAM_DOCKER_HOST', 'GAM_DOCKER_DESKTOP_IMAGE', 'GAM_BROWSER_EXECUTABLE')
# Resolve before changing directory so a caller-relative browser path stays valid.
$env:GAM_BROWSER_EXECUTABLE = (Resolve-Path -LiteralPath $env:GAM_BROWSER_EXECUTABLE).ProviderPath
Push-Location $GamRoot
$built = $null
try {
    $arch = Initialize-GamDocker
    if (-not $env:GAM_DOCKER_DESKTOP_IMAGE) {
        $base = if ($env:GAM_DESKTOP_BASE) { $env:GAM_DESKTOP_BASE } else { 'node:24-bookworm-slim' }
        $built = 'gaoge-agent-machine:verify-v03-desktop-' + [Guid]::NewGuid().ToString('N').Substring(0, 12)
        Write-GamStep "build desktop guest image $built"
        Build-GamGuestImage -Tag $built -Base $base -Arch $arch -Dockerfile 'Dockerfile.desktop'
        $env:GAM_DOCKER_DESKTOP_IMAGE = $built
    }
    $label = docker image inspect $env:GAM_DOCKER_DESKTOP_IMAGE --format '{{index .Config.Labels "org.gaoge.gam.desktop"}}'
    Assert-Gam ($label.Trim() -eq '1') "$env:GAM_DOCKER_DESKTOP_IMAGE is not a GAM desktop guest"
    # Reuse the established full service verification. It builds the standard
    # guest and runs optional real Browser/Desktop tests with these variables.
    $powerShell = Join-Path $PSHOME 'pwsh.exe'
    Invoke-GamNative $powerShell @('-NoLogo', '-NoProfile', '-NonInteractive', '-File', (Join-Path $PSScriptRoot 'verify-v02.ps1'))
    Invoke-GamNative $powerShell @('-NoLogo', '-NoProfile', '-NonInteractive', '-File', (Join-Path $PSScriptRoot 'verify-remote-node.ps1'))
    Write-Information "`nv0.3 computer capability and Docker node fixture PASS; optional physical two-device follow-up is documented in docs/REMOTE_ACCEPTANCE.md" -InformationAction Continue
} finally {
    if ($built) {
        Remove-GamImage $built
    }
    Pop-Location
    Restore-GamEnvironment $savedEnvironment
}
