#Requires -Version 5.1
# Build the dedicated desktop guest image from a Windows PowerShell host.
# Equivalent of scripts/build-desktop.sh; the ordinary guest remains lean.
#
#   .\scripts\build-desktop.ps1 [-Tag gaoge-agent-machine:desktop-dev]
#
# GAM_DESKTOP_BASE overrides the base image; GAM_DESKTOP_ARCH overrides the
# architecture (default: the Docker server architecture).
param([string]$Tag = 'gaoge-agent-machine:desktop-dev')
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'guest-image.ps1')
$base = if ($env:GAM_DESKTOP_BASE) { $env:GAM_DESKTOP_BASE } else { 'node:24-bookworm-slim' }
Build-GamGuestImage -Tag $Tag -Base $base -Arch $env:GAM_DESKTOP_ARCH -Dockerfile 'Dockerfile.desktop'
