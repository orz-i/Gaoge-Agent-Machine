#Requires -Version 7.4
# Check every shell/PowerShell script in scripts and deploy without executing it.
# -Fix only formats shell scripts; PowerShell analysis never changes source.
[CmdletBinding()]
param(
    [switch]$Fix,
    [string]$BinDirectory = (Join-Path (Split-Path -Parent $PSScriptRoot) '.cache/quality/bin')
)
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
$root = Split-Path -Parent $PSScriptRoot

function Get-QualityExecutable([string]$Name) {
    $extension = if ($IsWindows) { '.exe' } else { '' }
    $local = Join-Path $BinDirectory ($Name + $extension)
    if (Test-Path -LiteralPath $local -PathType Leaf) { return $local }
    return (Get-Command -Name $Name -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source
}

function Get-QualityVersion([string]$Command, [string[]]$Arguments) {
    $output = & $Command @Arguments
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    return ($output -join "`n").Trim()
}

try {
    $BinDirectory = [IO.Path]::GetFullPath($BinDirectory, $root)
    $manifest = Get-Content -LiteralPath (Join-Path $root '.quality-tools.json') -Raw | ConvertFrom-Json -AsHashtable
    $shellcheck = Get-QualityExecutable 'shellcheck'
    $shfmt = Get-QualityExecutable 'shfmt'
    $shellcheckVersion = Get-QualityVersion $shellcheck @('--version')
    if ($shellcheckVersion -notmatch ('(?m)^version: ' + [regex]::Escape($manifest.shellcheckVersion) + '\r?$')) {
        throw "ShellCheck $($manifest.shellcheckVersion) is required; run scripts/install-quality-tools.ps1 -Tools shellcheck"
    }
    $shfmtVersion = Get-QualityVersion $shfmt @('--version')
    if ($shfmtVersion -ne $manifest.goTools.shfmt.version) {
        throw "shfmt $($manifest.goTools.shfmt.version) is required, found $shfmtVersion"
    }

    $analyzerVersion = $manifest.psScriptAnalyzerVersion
    $modulePath = Join-Path $BinDirectory "Modules/PSScriptAnalyzer/$analyzerVersion/PSScriptAnalyzer.psd1"
    $moduleName = if (Test-Path -LiteralPath $modulePath -PathType Leaf) { $modulePath } else { 'PSScriptAnalyzer' }
    Import-Module -Name $moduleName -RequiredVersion $analyzerVersion -Force -ErrorAction Stop
    $settings = Import-PowerShellDataFile -LiteralPath (Join-Path $PSScriptRoot 'PSScriptAnalyzerSettings.psd1')
    $knownRules = (Get-ScriptAnalyzerRule).RuleName
    $unknownRules = @($settings.IncludeRules | Where-Object { $_ -notin $knownRules })
    if ($unknownRules.Count) { throw "unknown PSScriptAnalyzer rules: $($unknownRules -join ', ')" }

    $files = @(Get-ChildItem -LiteralPath (Join-Path $root 'scripts'), (Join-Path $root 'deploy') -Recurse -File |
            Where-Object { $_.Extension -in '.sh', '.ps1', '.psd1' } | Sort-Object FullName)
    $shellScripts = @($files | Where-Object Extension -EQ '.sh' | ForEach-Object FullName)
    if ($shellScripts.Count) {
        $formatMode = if ($Fix) { '-w' } else { '-d' }
        & $shfmt $formatMode -i 2 -ci @shellScripts
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        & $shellcheck -s sh @shellScripts
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    }

    $legacyScripts = @('build-desktop.ps1', 'build-guest.ps1', 'build-release.ps1', 'guest-image.ps1', 'install-gam-task.ps1')
    $diagnosticCount = 0
    foreach ($file in $files | Where-Object Extension -In '.ps1', '.psd1') {
        $fileSettings = $settings.Clone()
        $fileSettings.Rules = $settings.Rules.Clone()
        if ($file.Extension -eq '.ps1' -and $file.Name -notin $legacyScripts) {
            $fileSettings.Rules.PSUseCompatibleSyntax = @{ Enable = $true; TargetVersions = @('7.4') }
            # PSSA 1.24.0 bundles command/type profiles only through 7.0, not 7.4.
            # Do not mistake valid 7.4 APIs for compatibility errors against 7.0.
            $fileSettings.Rules.PSUseCompatibleCommands = @{ Enable = $false }
            $fileSettings.Rules.PSUseCompatibleTypes = @{ Enable = $false }
        }
        $diagnostics = @(Invoke-ScriptAnalyzer -Path $file.FullName -Settings $fileSettings -ErrorAction Stop)
        foreach ($diagnostic in $diagnostics) {
            Write-Information ('{0}:{1}: {2} {3}: {4}' -f $file.FullName, $diagnostic.Line, $diagnostic.Severity, $diagnostic.RuleName, $diagnostic.Message) -InformationAction Continue
        }
        $diagnosticCount += $diagnostics.Count
    }
    if ($diagnosticCount) { exit 1 }
    Write-Information "Script checks passed: $($shellScripts.Count) shell files; $($files.Count - $shellScripts.Count) PowerShell files." -InformationAction Continue
} catch {
    Write-Error -Message $_ -ErrorAction Continue
    exit 1
}
exit 0
