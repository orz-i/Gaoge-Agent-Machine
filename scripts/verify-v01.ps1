#Requires -Version 7.4
# Local v0.1 acceptance on a native Windows host: the PowerShell 7 equivalent
# of verify-v01.sh. Uses only uniquely named disposable resources and Docker
# Desktop's Linux engine. Run from any directory:
#   pwsh -File scripts/verify-v01.ps1
[CmdletBinding()]
param()
. (Join-Path $PSScriptRoot 'verify-common.ps1')

$savedEnvironment = Save-GamEnvironment @('DOCKER_HOST', 'GAM_DOCKER_HOST', 'GAM_DOCKER_IMAGE', 'GAM_DOCKER_VOLUME_IMAGE', 'GAM_DOCKER_GUEST_IMAGE')
$base = if ($env:GAM_DOCKER_IMAGE) { $env:GAM_DOCKER_IMAGE } else { 'node:24-bookworm-slim' }
$volumeImage = if ($env:GAM_DOCKER_VOLUME_IMAGE) { $env:GAM_DOCKER_VOLUME_IMAGE } else { 'postgres:16-alpine' }
Push-Location $GamRoot
$tmp = $null; $tag = $null; $gam = $null; $mid = $null; $ws = $null
try {
    Assert-GamCommand @('powershell.exe')
    $arch = Initialize-GamDocker
    $env:GAM_DOCKER_IMAGE = $base
    $env:GAM_DOCKER_VOLUME_IMAGE = $volumeImage
    docker image inspect $base $volumeImage *> $null
    $tmp = New-GamPrivateDir 'gam-verify-v01-'
    $tag = 'gaoge-agent-machine:verify-' + (Split-Path -Leaf $tmp).ToLowerInvariant()
    Write-GamStep "build guest image $tag"
    Build-GamGuestImage -Tag $tag -Base $base -Arch $arch -Dockerfile 'Dockerfile.guest'
    $env:GAM_DOCKER_GUEST_IMAGE = $tag
    $race = Test-GamRace
    Write-GamStep 'go vet'
    go vet ./...
    Write-GamStep 'go test ./... (Windows host, Docker Desktop guest)'
    Invoke-GamGoTest $race @('-count=1', '-timeout', '300s', './...')
    $gam = Join-Path $tmp 'gam.exe'
    go build -o $gam ./cmd/gam
    & $gam version
    Write-GamStep 'Linux machine and CLI tests inside a disposable container'
    Invoke-GamWithEnv @{ CGO_ENABLED = '0'; GOOS = 'linux'; GOARCH = $arch } {
        go test -c -o (Join-Path $tmp 'machine.test') ./machine
        go test -c -o (Join-Path $tmp 'cli.test') ./cmd/gam
    }
    docker run --rm --network none --read-only --mount "type=bind,source=$tmp,target=/test,readonly" --tmpfs '/tmp:rw,exec,size=128m' $base `
        /bin/sh -c '/test/machine.test -test.v -test.timeout=45s && /test/cli.test -test.v -test.timeout=45s'

    # CLI path: actual separate invocations, no in-memory operation registry.
    Write-GamStep 'local CLI durable operations'
    $workspace = Join-Path $tmp 'workspace'
    $state = Join-Path $tmp 'state'
    New-Item -ItemType Directory -Path $workspace | Out-Null
    function local_op([string]$Action, [string]$Id, [string[]]$Rest) {
        & $gam operation $Action --state-dir $state --workspace $workspace --id $Id @Rest
    }
    local_op submit cli (@('--') + (Get-GamPowerShell "[Console]::Out.Write('local-cli')")) | Out-Null
    $r = Wait-GamOperation { local_op query cli }
    Assert-Gam ($r.state -eq 'succeeded' -and $r.exit_code -eq 0) "local operation: $($r | ConvertTo-Json -Compress)"
    $out = ConvertFrom-GamChunk (local_op output cli | ConvertFrom-Json)
    Assert-Gam ($out -eq 'local-cli') "local output: $out"

    # Reconnect: every CLI call is a new process. The worker keeps running
    # after the submitting process exits; output resumes from an offset.
    $reconnect = @('--') + (Get-GamPowerShell ("Add-Content -NoNewline -Path count -Value x; [Console]::Out.Write('first'); " +
            "Start-Sleep 3; [Console]::Out.Write('second'); [Console]::Error.Write('error'); exit 7"))
    $accepted = local_op submit reconnect $reconnect | ConvertFrom-Json
    $deadline = [DateTime]::UtcNow.AddSeconds(30)
    do {
        Start-Sleep -Milliseconds 100
        $chunk = local_op output reconnect @('--offset', '0', '--limit', '5') | ConvertFrom-Json
    } while ((ConvertFrom-GamChunk $chunk) -ne 'first' -and [DateTime]::UtcNow -lt $deadline)
    Assert-Gam ((ConvertFrom-GamChunk $chunk) -eq 'first' -and $chunk.next_offset -eq 5) "first output: $($chunk | ConvertTo-Json -Compress)"
    $running = local_op query reconnect | ConvertFrom-Json
    Assert-Gam ($running.state -eq 'running') "query from a new process: $($running.state)"
    $r = Wait-GamOperation { local_op query reconnect }
    Assert-Gam ($r.state -eq 'failed' -and $r.exit_code -eq 7) "reconnect receipt: $($r | ConvertTo-Json -Compress)"
    $rest = local_op output reconnect @('--offset', '5') | ConvertFrom-Json
    Assert-Gam ((ConvertFrom-GamChunk $rest) -eq 'second' -and $rest.complete) "resumed output: $(ConvertFrom-GamChunk $rest)"
    $err = ConvertFrom-GamChunk (local_op output reconnect @('--stream', 'stderr') | ConvertFrom-Json)
    Assert-Gam ($err -eq 'error') "stderr: $err"
    $again = local_op submit reconnect $reconnect | ConvertFrom-Json
    Assert-Gam ($again.accepted_at -eq $accepted.accepted_at -and $again.state -eq 'failed') 'identical submission is deduplicated'
    $conflict = $false
    try { local_op submit reconnect (@('--') + (Get-GamPowerShell 'exit 0')) 2>$null | Out-Null } catch { $conflict = $true }
    Assert-Gam $conflict 'a different request with the same ID is rejected'
    Assert-Gam ((Get-Content -Raw (Join-Path $workspace 'count')) -eq 'x') 'side effect ran exactly once'

    $long = @('--') + (Get-GamPowerShell "[Console]::Out.Write('ready'); Start-Sleep 30; Set-Content -NoNewline -Path late -Value late")
    local_op submit cancel $long | Out-Null
    $deadline = [DateTime]::UtcNow.AddSeconds(30)
    do {
        Start-Sleep -Milliseconds 100
        $ready = ConvertFrom-GamChunk (local_op output cancel | ConvertFrom-Json)
    } while ($ready -ne 'ready' -and [DateTime]::UtcNow -lt $deadline)
    Assert-Gam ($ready -eq 'ready') 'cancel workload started'
    $cancelled = local_op cancel cancel | ConvertFrom-Json
    Assert-Gam ($cancelled.state -eq 'cancelled' -and $cancelled.exit_code -eq -1) "cancel: $($cancelled | ConvertTo-Json -Compress)"
    Assert-Gam (-not (Test-Path (Join-Path $workspace 'late'))) 'cancelled workload left no late side effect'

    Write-GamStep 'Docker container Machine through the CLI'
    $ws = (& $gam container workspace-create).Trim()
    $info = & $gam container create --image $tag --workspace $ws | ConvertFrom-Json
    $mid = $info.id
    & $gam container start --id $mid
    Invoke-GamNativeWithInput $gam @('container', 'write', '--id', $mid, 'result') ([Text.Encoding]::UTF8.GetBytes('persistent'))
    function container_op([string]$Action, [string[]]$Rest) {
        & $gam container "op-$Action" --id $mid --operation-id cli @Rest
    }
    container_op submit @('--', '/bin/sh', '-c', 'cat result; printf guest') | Out-Null
    $r = Wait-GamOperation { container_op query }
    Assert-Gam ($r.state -eq 'succeeded') "container operation: $($r | ConvertTo-Json -Compress)"
    $out = ConvertFrom-GamChunk (container_op output | ConvertFrom-Json)
    Assert-Gam ($out -eq 'persistentguest') "container output: $out"
    & $gam container stop --id $mid
    & $gam container start --id $mid
    $r = Wait-GamOperation { container_op query }
    Assert-Gam ($r.state -eq 'succeeded') 'container receipt after restart'
    $read = (& $gam container read --id $mid result) -join "`n"
    Assert-Gam ($read -eq 'persistent') "workspace after restart: $read"
    & $gam container stop --id $mid
    & $gam container rm --id $mid
    $mid = $null
    & $gam container workspace-rm --workspace $ws
    $ws = $null
    Write-Information "`nv0.1 local acceptance PASS" -InformationAction Continue
} finally {
    if ($gam -and (Test-Path $gam)) {
        if (Test-Path -LiteralPath (Join-Path $tmp 'state')) {
            foreach ($operation in @('cli', 'reconnect', 'cancel')) {
                try { local_op cancel $operation *> $null } catch { Write-Verbose "cleanup could not cancel operation $operation" }
            }
        }
        if ($mid) {
            try { & $gam container stop --id $mid *> $null } catch { Write-Verbose "cleanup could not stop container $mid" }
            try { & $gam container rm --id $mid *> $null } catch { Write-Verbose "cleanup could not remove container $mid" }
        }
        if ($ws) { try { & $gam container workspace-rm --workspace $ws *> $null } catch { Write-Verbose "cleanup could not remove workspace $ws" } }
    }
    Remove-GamImage $tag
    Pop-Location
    Remove-GamDir $tmp
    Restore-GamEnvironment $savedEnvironment
}
