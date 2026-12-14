#Requires -Version 7.4
# Real service, client, scoped Docker and Linux process acceptance on a native
# Windows host: the PowerShell 7 equivalent of verify-v02.sh, plus a forced
# service termination (what Stop-ScheduledTask does) and restart.
#   pwsh -File scripts/verify-v02.ps1
[CmdletBinding()]
param()
. (Join-Path $PSScriptRoot 'verify-common.ps1')

$savedEnvironment = Save-GamEnvironment @('DOCKER_HOST', 'GAM_DOCKER_HOST', 'GAM_DOCKER_IMAGE', 'GAM_DOCKER_VOLUME_IMAGE', 'GAM_DOCKER_GUEST_IMAGE', 'GAM_SERVER_BINARY')
$base = if ($env:GAM_DOCKER_IMAGE) { $env:GAM_DOCKER_IMAGE } else { 'node:24-bookworm-slim' }
$volumeImage = if ($env:GAM_DOCKER_VOLUME_IMAGE) { $env:GAM_DOCKER_VOLUME_IMAGE } else { 'postgres:16-alpine' }

# Start-GamServe starts gam serve as an ordinary child process and returns it
# with its loopback URL, read from the first line of its standard output.
function Start-GamServe {
    [Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSUseShouldProcessForStateChangingFunctions', '', Justification = 'The acceptance fixture must start a private child server; callers do not expose WhatIf.')]
    param([string]$Gam, [string]$Dir, [string[]]$Arguments, [int]$Attempt)
    $out = Join-Path $Dir "serve-$Attempt.out"
    $err = Join-Path $Dir "serve-$Attempt.err"
    # Start-Process joins arguments with spaces; quote paths that contain one.
    $list = (@('serve', '--listen', '127.0.0.1:0') + $Arguments) | ForEach-Object { if ($_ -match '\s') { '"' + $_ + '"' } else { $_ } }
    $p = Start-Process -FilePath $Gam -ArgumentList $list `
        -RedirectStandardOutput $out -RedirectStandardError $err -NoNewWindow -PassThru
    try {
        $deadline = [DateTime]::UtcNow.AddSeconds(15)
        while ([DateTime]::UtcNow -lt $deadline) {
            $line = if (Test-Path $out) { Get-Content -LiteralPath $out -TotalCount 1 } else { $null }
            if ($p.HasExited) { throw "gam serve exited: $(Get-Content -Raw -LiteralPath $err)" }
            if ($line) { return @{ Process = $p; Url = $line.Trim() } }
            Start-Sleep -Milliseconds 100
        }
        throw 'gam serve did not report its address'
    } catch {
        if (-not $p.HasExited) { $p.Kill($true); $p.WaitForExit() }
        $p.Dispose()
        throw
    }
}

Push-Location $GamRoot
$tmp = $null; $tag = $null; $serve = $null
try {
    Assert-GamCommand @('powershell.exe')
    $arch = Initialize-GamDocker
    $env:GAM_DOCKER_IMAGE = $base
    $env:GAM_DOCKER_VOLUME_IMAGE = $volumeImage
    docker image inspect $base $volumeImage *> $null
    $tmp = New-GamPrivateDir 'gam-verify-v02-'
    $tag = 'gaoge-agent-machine:verify-v02-' + (Split-Path -Leaf $tmp).ToLowerInvariant()
    Write-GamStep "build guest image $tag"
    Build-GamGuestImage -Tag $tag -Base $base -Arch $arch -Dockerfile 'Dockerfile.guest'
    $env:GAM_DOCKER_GUEST_IMAGE = $tag
    $gam = Join-Path $tmp 'gam.exe'
    go build -trimpath -o $gam ./cmd/gam
    $env:GAM_SERVER_BINARY = $gam
    $race = Test-GamRace
    Write-GamStep 'go vet'
    go vet ./...
    Write-GamStep 'go test ./... with the real Windows gam serve and Docker Desktop guest'
    # External devices and the separate verify-remote-node phase have their own entry points.
    $skipTests = '^TestRemote(Acceptance|DesktopAcceptance|DockerNode)$'
    if ($env:GAM_DOCKER_DESKTOP_IMAGE) {
        $driver = '^TestDockerDesktop(Worker.*|Strict.*)$'
        $service = '^TestStrictDesktop(Service|LegacyServer)$'
        $remote = '^TestRemoteDesktopAcceptanceFixture$'
        $parallel = '^TestDockerDesktopIsolationParallel$'
        $skipTests = "$skipTests|$driver|$service|$remote|$parallel"
    }
    Invoke-GamGoTest $race @('-count=1', '-timeout', '400s', '-skip', $skipTests, './...') -ReportName 'capabilities-tests.jsonl'
    if ($env:GAM_DOCKER_DESKTOP_IMAGE) {
        if ($env:GAM_QUALITY_REPORT_DIR) {
            go run ./tools/quality desktop-fixture
        } else {
            Invoke-GamGoTest $race @('-count=1', '-timeout', '400s', '-run', $driver, './machine')
            Invoke-GamGoTest $race @('-count=1', '-timeout', '400s', '-run', $service, './integration')
            Invoke-GamGoTest $race @('-count=1', '-timeout', '180s', '-run', $remote, './integration')
            Invoke-GamGoTest $race @('-count=1', '-timeout', '400s', '-run', $parallel, './machine')
        }
    }
    & $gam version

    Write-GamStep 'Linux service integration tests inside a disposable container'
    Invoke-GamWithEnv @{ CGO_ENABLED = '0'; GOOS = 'linux'; GOARCH = $arch } {
        go build -trimpath -o (Join-Path $tmp 'gam-linux') ./cmd/gam
        go test -c -o (Join-Path $tmp 'integration.test') ./integration
    }
    # Match the package working directory used by go test, so checks for
    # private files outside the repository resolve a dedicated fixture root.
    New-Item -ItemType Directory -Path (Join-Path $tmp 'repo/integration') | Out-Null
    docker run --rm --network none --read-only --mount "type=bind,source=$tmp,target=/test,readonly" --tmpfs '/tmp:rw,exec,size=128m' `
        --workdir /test/repo/integration -e GAM_SERVER_BINARY=/test/gam-linux $base /test/integration.test '-test.v' '-test.timeout=90s' "-test.skip=$skipTests"

    # A Scheduled Task stop terminates gam serve without a console event. The
    # detached worker must keep the operation running, and the restarted
    # service must report it, deduplicate it and never replay it.
    Write-GamStep 'durable operation across a forced service termination'
    $workspace = Join-Path $tmp 'workspace'
    New-Item -ItemType Directory -Path $workspace | Out-Null
    $tokenFile = Join-Path $tmp 'token'
    $token = New-GamToken
    [IO.File]::WriteAllText($tokenFile, $token)
    $serveArgs = @('--token-file', $tokenFile, '--workspace', $workspace, '--state-dir', (Join-Path $tmp 'state'))
    $headers = @{ Authorization = "Bearer $token" }
    $serve = Start-GamServe $gam $tmp $serveArgs 1
    $op = "$($serve.Url)/v1/machines/local/operations/forced-restart"
    $request = @{ command = @{ Args = Get-GamPowerShell ("Add-Content -NoNewline -Path count -Value x; [Console]::Out.Write('first'); " +
                "Start-Sleep 4; [Console]::Out.Write('second'); exit 7") } } | ConvertTo-Json -Depth 4
    $accepted = Invoke-RestMethod -Method Put -Uri $op -Headers $headers -ContentType 'application/json' -Body $request
    $deadline = [DateTime]::UtcNow.AddSeconds(30)
    do {
        Start-Sleep -Milliseconds 100
        $first = ConvertFrom-GamChunk (Invoke-RestMethod -Uri "$op/output?stream=stdout&offset=0" -Headers $headers)
    } while ($first -ne 'first' -and [DateTime]::UtcNow -lt $deadline)
    Assert-Gam ($first -eq 'first') 'operation produced output before termination'
    Stop-Process -Id $serve.Process.Id -Force
    $serve.Process.WaitForExit()
    $serve.Process.Dispose()
    $serve = $null
    $serve = Start-GamServe $gam $tmp $serveArgs 2
    $op = "$($serve.Url)/v1/machines/local/operations/forced-restart"
    $running = Invoke-RestMethod -Uri $op -Headers $headers
    Assert-Gam ($running.state -eq 'running' -and $running.accepted_at -eq $accepted.accepted_at) "after forced restart: $($running | ConvertTo-Json -Compress)"
    $again = Invoke-RestMethod -Method Put -Uri $op -Headers $headers -ContentType 'application/json' -Body $request
    Assert-Gam ($again.accepted_at -eq $accepted.accepted_at) 'identical submission after restart is deduplicated'
    $r = Wait-GamOperation { Invoke-RestMethod -Uri $op -Headers $headers | ConvertTo-Json -Depth 4 }
    Assert-Gam ($r.state -eq 'failed' -and $r.exit_code -eq 7) "final receipt: $($r | ConvertTo-Json -Compress)"
    $all = ConvertFrom-GamChunk (Invoke-RestMethod -Uri "$op/output?stream=stdout&offset=0" -Headers $headers)
    Assert-Gam ($all -eq 'firstsecond') "output after restart: $all"
    Assert-Gam ((Get-Content -Raw (Join-Path $workspace 'count')) -eq 'x') 'side effect ran exactly once'
    Write-Information "`nv0.2 service acceptance PASS" -InformationAction Continue
} finally {
    if ($serve) {
        try {
            if (-not $serve.Process.HasExited) { $serve.Process.Kill($true); $serve.Process.WaitForExit() }
        } catch { Write-Warning 'could not stop the acceptance service' }
        finally { $serve.Process.Dispose() }
    }
    Remove-GamImage $tag
    Pop-Location
    Remove-GamDir $tmp
    Restore-GamEnvironment $savedEnvironment
}
