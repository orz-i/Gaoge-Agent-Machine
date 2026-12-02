#Requires -Version 5.1
# Build the ordinary guest image from a Windows PowerShell host.
# Equivalent of scripts/build-guest.sh: cross-compile a static Linux gam
# binary for the Docker server architecture and build Dockerfile.guest with a
# context that contains only that binary. Docker daemon selection follows the
# caller's Docker CLI (DOCKER_HOST or the current context).
#
#   .\scripts\build-guest.ps1 [-Tag gaoge-agent-machine:dev]
#
# GAM_GUEST_BASE overrides the base image; GAM_GUEST_ARCH overrides the
# architecture (default: the Docker server architecture).
param([string]$Tag = 'gaoge-agent-machine:dev')
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'guest-image.ps1')
$base = if ($env:GAM_GUEST_BASE) { $env:GAM_GUEST_BASE } else { 'debian:bookworm-slim' }
Build-GamGuestImage -Tag $Tag -Base $base -Arch $env:GAM_GUEST_ARCH -Dockerfile 'Dockerfile.guest'
