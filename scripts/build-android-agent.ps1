#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$OutFile = '.cache/android-agent/gam-android-agent.jar',
    [string]$SdkDir,
    [int]$ApiLevel = 0,
    [string]$BuildTools
)

$ErrorActionPreference = 'Stop'

$root = Split-Path -Parent $PSScriptRoot

function Get-AbsolutePath([string]$Path) {
    if ([IO.Path]::IsPathRooted($Path)) {
        return [IO.Path]::GetFullPath($Path)
    }
    return [IO.Path]::GetFullPath((Join-Path $root $Path))
}

function Find-Javac {
    if ($env:JAVA_HOME) {
        $candidate = Join-Path $env:JAVA_HOME 'bin\javac.exe'
        if (Test-Path -LiteralPath $candidate -PathType Leaf) {
            return $candidate
        }
    }
    $command = Get-Command javac.exe -ErrorAction SilentlyContinue
    if ($command) {
        return $command.Source
    }
    $command = Get-Command javac -ErrorAction SilentlyContinue
    if ($command) {
        return $command.Source
    }
    throw 'javac was not found; set JAVA_HOME or add javac to PATH'
}

function Get-HighestApiDirectory([string]$PlatformsPath, [int]$Requested) {
    if ($Requested -ne 0) {
        if ($Requested -lt 29) {
            throw 'ApiLevel must be 29 or higher'
        }
        $requestedPath = Join-Path $PlatformsPath "android-$Requested"
        if (-not (Test-Path -LiteralPath $requestedPath -PathType Container)) {
            throw "Android platform android-$Requested was not found under $PlatformsPath"
        }
        return $requestedPath
    }
    $candidates = @()
    foreach ($directory in Get-ChildItem -LiteralPath $PlatformsPath -Directory -ErrorAction SilentlyContinue) {
        if ($directory.Name -match '^android-(\d+)$') {
            $level = [int]$Matches[1]
            if ($level -ge 29) {
                $candidates += [PSCustomObject]@{ Level = $level; Path = $directory.FullName }
            }
        }
    }
    $selected = $candidates | Sort-Object Level -Descending | Select-Object -First 1
    if (-not $selected) {
        throw "no installed Android platform >= 29 was found under $PlatformsPath"
    }
    return $selected.Path
}

function Get-HighestBuildToolsDirectory([string]$BuildToolsPath, [string]$Requested) {
    if ($Requested) {
        try {
            $requestedVersion = [Version]$Requested
        } catch {
            throw "invalid BuildTools version: $Requested"
        }
        if ($requestedVersion -lt [Version]'30.0.0') {
            throw 'BuildTools must be 30.0.0 or higher'
        }
        $requestedPath = Join-Path $BuildToolsPath $Requested
        if (-not (Test-Path -LiteralPath $requestedPath -PathType Container)) {
            throw "Android build-tools $Requested was not found under $BuildToolsPath"
        }
        return $requestedPath
    }
    $candidates = @()
    foreach ($directory in Get-ChildItem -LiteralPath $BuildToolsPath -Directory -ErrorAction SilentlyContinue) {
        $version = $null
        try {
            $version = [Version]$directory.Name
        } catch {
            continue
        }
        if ($version -ge [Version]'30.0.0') {
            $candidates += [PSCustomObject]@{ Version = $version; Path = $directory.FullName }
        }
    }
    $selected = $candidates | Sort-Object Version -Descending | Select-Object -First 1
    if (-not $selected) {
        throw "no installed Android build-tools >= 30 was found under $BuildToolsPath"
    }
    return $selected.Path
}

$resolvedSdk = $SdkDir
if (-not $resolvedSdk) { $resolvedSdk = $env:ANDROID_HOME }
if (-not $resolvedSdk) { $resolvedSdk = $env:ANDROID_SDK_ROOT }
if (-not $resolvedSdk) { $resolvedSdk = Join-Path $env:LOCALAPPDATA 'Android\Sdk' }
if (-not $resolvedSdk -or -not (Test-Path -LiteralPath $resolvedSdk -PathType Container)) {
    throw 'Android SDK was not found; set -SdkDir, ANDROID_HOME, or ANDROID_SDK_ROOT'
}
$resolvedSdk = [IO.Path]::GetFullPath($resolvedSdk)

$platformsPath = Join-Path $resolvedSdk 'platforms'
$platformPath = Get-HighestApiDirectory $platformsPath $ApiLevel
$androidJar = Join-Path $platformPath 'android.jar'
if (-not (Test-Path -LiteralPath $androidJar -PathType Leaf)) {
    throw "android.jar was not found: $androidJar"
}

$buildToolsPath = Join-Path $resolvedSdk 'build-tools'
$buildToolsDirectory = Get-HighestBuildToolsDirectory $buildToolsPath $BuildTools
$d8 = Join-Path $buildToolsDirectory 'd8.bat'
if (-not (Test-Path -LiteralPath $d8 -PathType Leaf)) {
    throw "d8.bat was not found: $d8"
}

$javac = Find-Javac
$sourceDirectory = Join-Path $root 'tools\android-agent\src'
$sources = @(Get-ChildItem -LiteralPath $sourceDirectory -Recurse -File -Filter '*.java' | Sort-Object FullName)
if ($sources.Count -eq 0) {
    throw "no Android agent Java sources were found under $sourceDirectory"
}

$absoluteOutFile = Get-AbsolutePath $OutFile
$outDirectory = Split-Path -Parent $absoluteOutFile
New-Item -ItemType Directory -Path $outDirectory -Force | Out-Null

$temporaryDirectory = Join-Path ([IO.Path]::GetTempPath()) ("gam-android-agent-" + [Guid]::NewGuid().ToString('N'))
$classesDirectory = Join-Path $temporaryDirectory 'classes'
$inputJar = Join-Path $temporaryDirectory 'classes.jar'
New-Item -ItemType Directory -Path $classesDirectory -Force | Out-Null

try {
    $sourceArguments = @($sources | ForEach-Object { $_.FullName })
    & $javac '--release' '11' '-encoding' 'UTF-8' '-classpath' $androidJar '-d' $classesDirectory @sourceArguments
    if ($LASTEXITCODE -ne 0) {
        throw "javac failed with exit code $LASTEXITCODE"
    }

    $jar = Join-Path (Split-Path -Parent $javac) 'jar.exe'
    if (-not (Test-Path -LiteralPath $jar -PathType Leaf)) {
        $jarCommand = Get-Command jar.exe -ErrorAction SilentlyContinue
        if ($jarCommand) {
            $jar = $jarCommand.Source
        }
    }
    if (-not (Test-Path -LiteralPath $jar -PathType Leaf)) {
        throw 'jar was not found next to javac or on PATH'
    }
    & $jar '--create' '--file' $inputJar '-C' $classesDirectory '.'
    if ($LASTEXITCODE -ne 0) {
        throw "jar failed with exit code $LASTEXITCODE"
    }

    if (Test-Path -LiteralPath $absoluteOutFile -PathType Leaf) {
        Remove-Item -LiteralPath $absoluteOutFile -Force
    }
    & $d8 '--min-api' '29' '--output' $absoluteOutFile $inputJar
    if ($LASTEXITCODE -ne 0) {
        throw "d8 failed with exit code $LASTEXITCODE"
    }

    $hash = (Get-FileHash -LiteralPath $absoluteOutFile -Algorithm SHA256).Hash.ToLowerInvariant()
    $hashLine = "sha256:$hash"
    Set-Content -LiteralPath ($absoluteOutFile + '.sha256') -Value $hashLine -NoNewline -Encoding ascii
    Write-Output $hashLine
} finally {
    if (Test-Path -LiteralPath $temporaryDirectory) {
        Remove-Item -LiteralPath $temporaryDirectory -Recurse -Force -ErrorAction SilentlyContinue
    }
}
