#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$OutFile = '.cache/android-app/gam-android-node.apk',
    [string]$SdkDir,
    [string]$NdkDir,
    [int]$ApiLevel = 0,
    [string]$BuildTools,
    [string]$Abis = 'arm64-v8a,x86_64',
    [string]$Keystore,
    [string]$KeyAlias = 'androiddebugkey',
    [string]$KeystorePassEnv
)

$ErrorActionPreference = 'Stop'

$root = Split-Path -Parent $PSScriptRoot

function Get-AbsolutePath([string]$Path) {
    if ([IO.Path]::IsPathRooted($Path)) {
        return [IO.Path]::GetFullPath($Path)
    }
    return [IO.Path]::GetFullPath((Join-Path $root $Path))
}

function Find-Executable([string]$Name) {
    $command = Get-Command $Name -ErrorAction SilentlyContinue
    if ($command) {
        return $command.Source
    }
    throw "$Name was not found on PATH"
}

function Get-PlatformDirectory([string]$PlatformsPath, [int]$Requested) {
    $candidates = @(Get-ChildItem -LiteralPath $PlatformsPath -Directory -ErrorAction SilentlyContinue |
            Where-Object { $_.Name -match '^android-(\d+)$' -and [int]$Matches[1] -ge 29 } |
            ForEach-Object { [PSCustomObject]@{ Level = [int]$_.Name.Substring(8); Path = $_.FullName } })
    if ($Requested -ne 0) {
        $selected = $candidates | Where-Object Level -EQ $Requested | Select-Object -First 1
        if (-not $selected) { throw "Android platform android-$Requested was not found" }
        return $selected.Path
    }
    $selected = $candidates | Where-Object Level -GE 34 | Sort-Object Level -Descending | Select-Object -First 1
    if (-not $selected) {
        $selected = $candidates | Sort-Object Level -Descending | Select-Object -First 1
    }
    if (-not $selected) { throw 'no installed Android platform >= 29 was found' }
    return $selected.Path
}

function Get-BuildToolsDirectory([string]$BuildToolsPath, [string]$Requested) {
    $candidates = @(Get-ChildItem -LiteralPath $BuildToolsPath -Directory -ErrorAction SilentlyContinue |
            ForEach-Object {
                try { [PSCustomObject]@{ Version = [Version]$_.Name; Path = $_.FullName } } catch { Write-Verbose "Skipping non-version directory $($_.FullName)" }
            } | Where-Object Version -GE ([Version]'30.0.0'))
    if ($Requested) {
        $selected = $candidates | Where-Object { $_.Version -eq [Version]$Requested } | Select-Object -First 1
        if (-not $selected) { throw "Android build-tools $Requested was not found" }
        return $selected.Path
    }
    $selected = $candidates | Sort-Object Version -Descending | Select-Object -First 1
    if (-not $selected) { throw 'no installed Android build-tools >= 30 was found' }
    return $selected.Path
}

function Get-NdkDirectory([string]$SdkPath, [string]$Requested) {
    if ($Requested) {
        $selected = Get-AbsolutePath $Requested
        if (-not (Test-Path -LiteralPath $selected -PathType Container)) { throw "NDK was not found: $selected" }
        return $selected
    }
    $ndkCandidates = @(Get-ChildItem -LiteralPath (Join-Path $SdkPath 'ndk') -Directory -ErrorAction SilentlyContinue |
            ForEach-Object {
                try { [PSCustomObject]@{ Version = [Version]$_.Name; Path = $_.FullName } } catch { Write-Verbose "Skipping non-version NDK directory $($_.FullName)" }
            } | Sort-Object Version -Descending)
    $selected = $ndkCandidates | Select-Object -First 1
    if (-not $selected) { throw 'no Android NDK was found; set -NdkDir or ANDROID_NDK_HOME' }
    return $selected.Path
}

function Invoke-NativeBuild([string]$Abi, [string]$OutputPath, [string]$NdkPath) {
    switch ($Abi) {
        'arm64-v8a' { $goArch = 'arm64'; $compiler = 'aarch64-linux-android29-clang' }
        'x86_64' { $goArch = 'amd64'; $compiler = 'x86_64-linux-android29-clang' }
        default { throw "unsupported ABI: $Abi" }
    }
    $toolchain = Join-Path $NdkPath 'toolchains/llvm/prebuilt/windows-x86_64/bin'
    $compilerPath = Join-Path $toolchain ($compiler + '.cmd')
    if (-not (Test-Path -LiteralPath $compilerPath -PathType Leaf)) {
        $compilerPath = Join-Path $toolchain $compiler
    }
    if (-not (Test-Path -LiteralPath $compilerPath -PathType Leaf)) { throw "NDK compiler was not found: $compiler" }
    $env:CGO_ENABLED = '1'
    $env:GOOS = 'android'
    $env:GOARCH = $goArch
    $env:CC = $compilerPath
    Push-Location $root
    try {
        & (Find-Executable 'go') build -trimpath -buildmode=c-shared '-ldflags=-s -w -extldflags=-Wl,-z,max-page-size=16384' -o $OutputPath ./cmd/gam-android-node
        if ($LASTEXITCODE -ne 0) { throw "native build failed for $Abi" }
    } finally {
        Pop-Location
    }
}

$sdk = $SdkDir
if (-not $sdk) { $sdk = $env:ANDROID_HOME }
if (-not $sdk) { $sdk = $env:ANDROID_SDK_ROOT }
if (-not $sdk) { $sdk = Join-Path $env:LOCALAPPDATA 'Android/Sdk' }
if (-not (Test-Path -LiteralPath $sdk -PathType Container)) { throw 'Android SDK was not found' }
$sdk = [IO.Path]::GetFullPath($sdk)
$platform = Get-PlatformDirectory (Join-Path $sdk 'platforms') $ApiLevel
$androidJar = Join-Path $platform 'android.jar'
$zxingJar = Join-Path $root 'tools/android-app/lib/zxing-core-3.5.4.jar'
$zxingSha256 = '71de5d89341b5fcf5dd89da7f44e84d825d0e084cdf3ec77c9abe26b0f0ceb13'
if (-not (Test-Path -LiteralPath $zxingJar -PathType Leaf)) { throw "ZXing core jar was not found: $zxingJar" }
if ((Get-FileHash -LiteralPath $zxingJar -Algorithm SHA256).Hash.ToLowerInvariant() -ne $zxingSha256) { throw 'ZXing core jar checksum mismatch' }
$buildToolsDirectory = Get-BuildToolsDirectory (Join-Path $sdk 'build-tools') $BuildTools
$ndk = Get-NdkDirectory $sdk $NdkDir
$aapt2 = Join-Path $buildToolsDirectory 'aapt2.exe'
$d8 = Join-Path $buildToolsDirectory 'd8.bat'
$zipalign = Join-Path $buildToolsDirectory 'zipalign.exe'
$apksigner = Join-Path $buildToolsDirectory 'apksigner.bat'
foreach ($tool in @($aapt2, $d8, $zipalign, $apksigner)) {
    if (-not (Test-Path -LiteralPath $tool -PathType Leaf)) { throw "Android build tool was not found: $tool" }
}
$javac = Find-Executable 'javac'
$jar = Join-Path (Split-Path -Parent $javac) 'jar.exe'
$keytool = Join-Path (Split-Path -Parent $javac) 'keytool.exe'
if (-not (Test-Path -LiteralPath $jar -PathType Leaf)) { $jar = Find-Executable 'jar' }
if (-not (Test-Path -LiteralPath $keytool -PathType Leaf)) { $keytool = Find-Executable 'keytool' }

$absoluteOutFile = Get-AbsolutePath $OutFile
$outDirectory = Split-Path -Parent $absoluteOutFile
New-Item -ItemType Directory -Path $outDirectory -Force | Out-Null
$temporaryDirectory = Join-Path ([IO.Path]::GetTempPath()) ('gam-android-app-' + [Guid]::NewGuid().ToString('N'))
$stage = Join-Path $temporaryDirectory 'stage'
$gen = Join-Path $temporaryDirectory 'gen'
$classes = Join-Path $temporaryDirectory 'classes'
$dex = Join-Path $temporaryDirectory 'dex'
New-Item -ItemType Directory -Path $stage, $gen, $classes, $dex -Force | Out-Null

try {
    foreach ($abi in $Abis.Split(',')) {
        $trimmedAbi = $abi.Trim()
        $libraryDirectory = Join-Path $stage "lib/$trimmedAbi"
        New-Item -ItemType Directory -Path $libraryDirectory -Force | Out-Null
        Invoke-NativeBuild $trimmedAbi (Join-Path $libraryDirectory 'libgamnode.so') $ndk
    }
    $resourcesZip = Join-Path $temporaryDirectory 'res.zip'
    $baseApk = Join-Path $temporaryDirectory 'base.apk'
    & $aapt2 compile --dir (Join-Path $root 'tools/android-app/res') -o $resourcesZip
    if ($LASTEXITCODE -ne 0) { throw 'aapt2 resource compilation failed' }
    & $aapt2 link -I $androidJar --manifest (Join-Path $root 'tools/android-app/AndroidManifest.xml') --min-sdk-version 29 --target-sdk-version 35 --java (Join-Path $temporaryDirectory 'gen') -o $baseApk $resourcesZip
    if ($LASTEXITCODE -ne 0) { throw 'aapt2 resource linking failed' }

    $sources = @((Join-Path $root 'tools/android-agent/src/com/gaoge/gam/agent/Framing.java'))
    $sources += @(Get-ChildItem -LiteralPath (Join-Path $root 'tools/android-app/src') -Recurse -File -Filter '*.java' | Sort-Object FullName | ForEach-Object FullName)
    $sources += @(Get-ChildItem -LiteralPath (Join-Path $temporaryDirectory 'gen') -Recurse -File -Filter '*.java' | Sort-Object FullName | ForEach-Object FullName)
    & $javac --release 11 -encoding UTF-8 -classpath "$androidJar;$zxingJar" -d $classes @sources
    if ($LASTEXITCODE -ne 0) { throw 'javac failed' }
    $classesJar = Join-Path $temporaryDirectory 'classes.jar'
    & $jar --create --file $classesJar -C $classes .
    if ($LASTEXITCODE -ne 0) { throw 'jar creation failed' }
    & $d8 --min-api 29 --lib $androidJar --output $dex $classesJar $zxingJar
    if ($LASTEXITCODE -ne 0) { throw 'd8 failed' }
    Copy-Item -LiteralPath (Join-Path $dex 'classes.dex') -Destination (Join-Path $stage 'classes.dex')
    $jarEntries = @('-0uf', $baseApk, '-C', $stage, 'classes.dex')
    foreach ($abi in $Abis.Split(',')) {
        $trimmedAbi = $abi.Trim()
        $jarEntries += @('-C', $stage, "lib/$trimmedAbi/libgamnode.so")
    }
    & $jar @jarEntries
    if ($LASTEXITCODE -ne 0) { throw 'adding dex and native libraries failed' }

    $aligned = Join-Path $temporaryDirectory 'aligned.apk'
    & $zipalign -P 16 -f 4 $baseApk $aligned
    if ($LASTEXITCODE -ne 0) {
        Remove-Item -LiteralPath $aligned -Force -ErrorAction SilentlyContinue
        & $zipalign -p -f 4 $baseApk $aligned
        if ($LASTEXITCODE -ne 0) { throw 'zipalign failed' }
    }
    $signingKeystore = $Keystore
    $passEnv = $KeystorePassEnv
    if (-not $signingKeystore) {
        $signingKeystore = Join-Path $root '.cache/android-app/debug.keystore'
        $passEnv = 'GAM_ANDROID_APP_DEBUG_KEYSTORE_PASS'
        $env:GAM_ANDROID_APP_DEBUG_KEYSTORE_PASS = 'android'
        if (-not (Test-Path -LiteralPath $signingKeystore -PathType Leaf)) {
            New-Item -ItemType Directory -Path (Split-Path -Parent $signingKeystore) -Force | Out-Null
            & $keytool -genkeypair -keystore $signingKeystore -storepass $env:GAM_ANDROID_APP_DEBUG_KEYSTORE_PASS -keypass $env:GAM_ANDROID_APP_DEBUG_KEYSTORE_PASS -alias $KeyAlias -dname 'CN=GAM Android App,O=Gaoge Agent Machine' -keyalg RSA -keysize 2048 -validity 10000
            if ($LASTEXITCODE -ne 0) { throw 'debug keystore generation failed' }
        }
    }
    if (-not $passEnv) { throw 'KeystorePassEnv must name an environment variable containing the keystore password' }
    $password = [Environment]::GetEnvironmentVariable($passEnv)
    if (-not $password) { throw 'KeystorePassEnv must name an environment variable containing the keystore password' }
    & $apksigner sign --ks $signingKeystore --ks-key-alias $KeyAlias --ks-pass "env:$passEnv" --out $absoluteOutFile $aligned
    if ($LASTEXITCODE -ne 0) { throw 'apksigner sign failed' }
    & $apksigner verify $absoluteOutFile
    if ($LASTEXITCODE -ne 0) { throw 'apksigner verify failed' }
    $hash = (Get-FileHash -LiteralPath $absoluteOutFile -Algorithm SHA256).Hash.ToLowerInvariant()
    $hashLine = "sha256:$hash"
    Set-Content -LiteralPath ($absoluteOutFile + '.sha256') -Value $hashLine -NoNewline -Encoding ascii
    Write-Output $hashLine
} finally {
    if (Test-Path -LiteralPath $temporaryDirectory) {
        Remove-Item -LiteralPath $temporaryDirectory -Recurse -Force -ErrorAction SilentlyContinue
    }
}
