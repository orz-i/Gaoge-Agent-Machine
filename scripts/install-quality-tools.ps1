#Requires -Version 7.4
# Install only the manifest's pinned versions into a repository-local directory.
# Examples: -Tools shfmt,shellcheck,PSScriptAnalyzer or -Tool actionlint
[CmdletBinding()]
param(
    [Alias('Tool')]
    [string[]]$Tools,
    [Alias('BinDir', 'Destination')]
    [string]$BinDirectory = (Join-Path (Split-Path -Parent $PSScriptRoot) '.cache/quality/bin')
)
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
$root = Split-Path -Parent $PSScriptRoot
$savedEnvironment = @{ GOTOOLCHAIN = $env:GOTOOLCHAIN; GOBIN = $env:GOBIN; PATH = $env:PATH }
$staging = $null

function Invoke-QualityDownload([string]$Uri, [string]$Path, [string]$SHA256) {
    if ($SHA256 -notmatch '^[a-fA-F0-9]{64}$') { throw "missing or invalid SHA256 for $Uri" }
    Invoke-WebRequest -Uri $Uri -OutFile $Path
    $actualHash = (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash
    if ($actualHash -ne $SHA256) { throw "SHA256 mismatch for $Uri; expected $SHA256, got $actualHash" }
}

try {
    $BinDirectory = [IO.Path]::GetFullPath($BinDirectory, $root)
    $manifest = Get-Content -LiteralPath (Join-Path $root '.quality-tools.json') -Raw | ConvertFrom-Json -AsHashtable
    $availableTools = @($manifest.goTools.Keys) + @('shellcheck', 'PSScriptAnalyzer', 'jscpd')
    if (-not $Tools) { $Tools = $availableTools }
    foreach ($tool in $Tools) {
        if ($tool -notin $availableTools) { throw "unknown tool '$tool'; choose $($availableTools -join ', ')" }
    }
    $platform = if ($IsWindows) { 'windows' } elseif ($IsLinux) { 'linux' } elseif ($IsMacOS) { 'darwin' } else { throw 'unsupported operating system' }
    $architecture = switch ([Runtime.InteropServices.RuntimeInformation]::ProcessArchitecture.ToString()) {
        'X64' { 'amd64' }
        'Arm64' { 'arm64' }
        default { throw 'quality tools require an amd64 or arm64 host' }
    }
    $runtime = "$platform-$architecture"
    $extension = if ($IsWindows) { '.exe' } else { '' }
    New-Item -ItemType Directory -Path $BinDirectory -Force | Out-Null
    $staging = Join-Path $BinDirectory ('.install-' + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $staging | Out-Null
    # Process-scoped only: never run go env -w or change the user's Go settings.
    $env:GOTOOLCHAIN = $manifest.go
    $env:GOBIN = $BinDirectory
    Push-Location $root
    try {
        $goExecutable = $null
        if (@($Tools | Where-Object { $manifest.goTools.Contains($_) }).Count) {
            $goRoot = & go env GOROOT
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            $goBin = Join-Path (($goRoot -join "`n").Trim()) 'bin'
            $goExecutable = Join-Path $goBin ('go' + $extension)
            if (-not (Test-Path -LiteralPath $goExecutable -PathType Leaf)) { throw "selected Go executable not found: $goExecutable" }
            # Driver probes with GO111MODULE=off must resolve the same compiler.
            $env:PATH = $goBin + [IO.Path]::PathSeparator + $env:PATH
        }
        foreach ($tool in $Tools) {
            Write-Information "Installing $tool into $BinDirectory" -InformationAction Continue
            if ($manifest.goTools.Contains($tool)) {
                $config = $manifest.goTools[$tool]
                & $goExecutable install "$($config.module)@$($config.version)"
                if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
                continue
            }
            if ($tool -eq 'PSScriptAnalyzer') {
                $moduleDirectory = Join-Path $BinDirectory 'Modules'
                New-Item -ItemType Directory -Path $moduleDirectory -Force | Out-Null
                Save-Module -Name PSScriptAnalyzer -RequiredVersion $manifest.psScriptAnalyzerVersion -Path $moduleDirectory -Repository PSGallery -Force -AcceptLicense
                $modulePath = Join-Path $moduleDirectory "PSScriptAnalyzer/$($manifest.psScriptAnalyzerVersion)/PSScriptAnalyzer.psd1"
                Import-Module -Name $modulePath -RequiredVersion $manifest.psScriptAnalyzerVersion -Force -ErrorAction Stop
                continue
            }
            if ($tool -eq 'shellcheck') {
                $asset = $manifest.shellcheckAssets[$runtime]
                if (-not $asset) { throw "ShellCheck has no pinned asset for $runtime" }
                $uri = "https://github.com/koalaman/shellcheck/releases/download/v$($manifest.shellcheckVersion)/$($asset.name)"
            } else {
                $asset = $manifest.jscpdAssets[$runtime]
                if (-not $asset) { throw "jscpd has no pinned asset for $runtime" }
                $uri = "https://github.com/kucherenko/jscpd/releases/download/v$($manifest.jscpdVersion)/$($asset.name)"
            }
            $archive = Join-Path $staging $asset.name
            Invoke-QualityDownload -Uri $uri -Path $archive -SHA256 $asset.sha256
            $extractDirectory = Join-Path $staging $tool
            New-Item -ItemType Directory -Path $extractDirectory -Force | Out-Null
            if ($asset.name.EndsWith('.zip')) {
                Expand-Archive -LiteralPath $archive -DestinationPath $extractDirectory -Force
            } else {
                & tar -xf $archive -C $extractDirectory
                if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            }
            $binaryName = $tool + $extension
            $binaries = @(Get-ChildItem -LiteralPath $extractDirectory -Recurse -File -Filter $binaryName)
            if ($binaries.Count -ne 1) { throw "expected one $binaryName in $($asset.name), found $($binaries.Count)" }
            $destination = Join-Path $BinDirectory $binaryName
            Copy-Item -LiteralPath $binaries[0].FullName -Destination $destination -Force
            if (-not $IsWindows) {
                & chmod +x $destination
                if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            }
        }
    } finally {
        Pop-Location
    }
    Write-Information "Tools installed. Add $BinDirectory to PATH; PowerShell checks load its Modules directory directly." -InformationAction Continue
} catch {
    Write-Error -Message $_ -ErrorAction Continue
    exit 1
} finally {
    foreach ($name in $savedEnvironment.Keys) {
        [Environment]::SetEnvironmentVariable($name, $savedEnvironment[$name], 'Process')
    }
    if ($staging) { Remove-Item -LiteralPath $staging -Recurse -Force -ErrorAction SilentlyContinue }
}
exit 0
