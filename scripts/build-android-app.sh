#!/usr/bin/env sh
set -eu

root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
outfile=${OUT_FILE:-${1:-.cache/android-app/gam-android-node.apk}}
sdk_dir=${SDK_DIR:-${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}}
if [ -z "$sdk_dir" ]; then
  if [ -d "$HOME/Android/Sdk" ]; then
    sdk_dir=$HOME/Android/Sdk
  else
    sdk_dir=$HOME/Library/Android/sdk
  fi
fi
if [ ! -d "$sdk_dir" ]; then
  printf 'Android SDK was not found; set SDK_DIR, ANDROID_HOME, or ANDROID_SDK_ROOT\n' >&2
  exit 1
fi

api_level=${API_LEVEL:-}
if [ -n "$api_level" ]; then
  case "$api_level" in '' | *[!0-9]*)
    printf 'API_LEVEL must be numeric\n' >&2
    exit 1
    ;;
  esac
  [ "$api_level" -ge 29 ] || {
    printf 'API_LEVEL must be 29 or higher\n' >&2
    exit 1
  }
  platform_dir=$sdk_dir/platforms/android-$api_level
  [ -d "$platform_dir" ] || {
    printf 'Android platform android-%s was not found\n' "$api_level" >&2
    exit 1
  }
else
  platform_dir=''
  fallback_level=0
  preferred_level=0
  for candidate in "$sdk_dir"/platforms/android-*; do
    [ -d "$candidate" ] || continue
    level=${candidate##*/android-}
    case "$level" in '' | *[!0-9]*) continue ;; esac
    [ "$level" -ge 29 ] || continue
    if [ "$level" -gt "$fallback_level" ]; then
      fallback_level=$level
      fallback_dir=$candidate
    fi
    if [ "$level" -ge 34 ] && [ "$level" -gt "$preferred_level" ]; then
      preferred_level=$level
      preferred_dir=$candidate
    fi
  done
  if [ "$preferred_level" -gt 0 ]; then
    platform_dir=$preferred_dir
  elif [ "$fallback_level" -gt 0 ]; then
    platform_dir=$fallback_dir
  else
    printf 'no installed Android platform >= 29 was found\n' >&2
    exit 1
  fi
fi
android_jar=$platform_dir/android.jar
[ -f "$android_jar" ] || {
  printf 'android.jar was not found: %s\n' "$android_jar" >&2
  exit 1
}
zxing_jar=$root/tools/android-app/lib/zxing-core-3.5.4.jar
zxing_sha256=71de5d89341b5fcf5dd89da7f44e84d825d0e084cdf3ec77c9abe26b0f0ceb13
[ -f "$zxing_jar" ] || {
  printf 'ZXing core jar was not found: %s\n' "$zxing_jar" >&2
  exit 1
}
if command -v sha256sum >/dev/null 2>&1; then
  actual_zxing_sha256=$(sha256sum "$zxing_jar" | awk '{print $1}')
else
  actual_zxing_sha256=$(shasum -a 256 "$zxing_jar" | awk '{print $1}')
fi
[ "$actual_zxing_sha256" = "$zxing_sha256" ] || {
  printf 'ZXing core jar checksum mismatch\n' >&2
  exit 1
}

build_tools=${BUILD_TOOLS:-}
if [ -n "$build_tools" ]; then
  build_tools_dir=$sdk_dir/build-tools/$build_tools
else
  build_tools_dir=''
  best_key=''
  for candidate in "$sdk_dir"/build-tools/*; do
    [ -d "$candidate" ] || continue
    version=${candidate##*/}
    case "$version" in [0-9]*.[0-9]*.[0-9]*) ;; *) continue ;; esac
    major=${version%%.*}
    rest=${version#*.}
    minor=${rest%%.*}
    patch=${rest#*.}
    case "$patch" in *.*) patch=${patch%%.*} ;; esac
    [ "$major" -ge 30 ] || continue
    key=$(printf '%08d%08d%08d' "$major" "$minor" "$patch")
    if [ -z "$best_key" ] || [ "$key" -gt "$best_key" ]; then
      best_key=$key
      build_tools_dir=$candidate
    fi
  done
fi
[ -d "$build_tools_dir" ] || {
  printf 'no installed Android build-tools >= 30 was found\n' >&2
  exit 1
}
aapt2=$build_tools_dir/aapt2
d8=$build_tools_dir/d8
zipalign=$build_tools_dir/zipalign
apksigner=$build_tools_dir/apksigner
for tool in "$aapt2" "$d8" "$zipalign" "$apksigner"; do
  [ -x "$tool" ] || {
    printf 'Android build tool was not found: %s\n' "$tool" >&2
    exit 1
  }
done

if [ -n "${JAVA_HOME:-}" ] && [ -x "$JAVA_HOME/bin/javac" ]; then
  javac=$JAVA_HOME/bin/javac
  jar_tool=$JAVA_HOME/bin/jar
  keytool=$JAVA_HOME/bin/keytool
elif command -v javac >/dev/null 2>&1; then
  javac=$(command -v javac)
  jar_tool=$(command -v jar)
  keytool=$(command -v keytool)
else
  printf 'javac was not found; set JAVA_HOME or add javac to PATH\n' >&2
  exit 1
fi

ndk_dir=${NDK_DIR:-${ANDROID_NDK_HOME:-}}
if [ -z "$ndk_dir" ]; then
  ndk_dir=''
  for candidate in "$sdk_dir"/ndk/*; do
    [ -d "$candidate" ] || continue
    ndk_dir=$candidate
  done
fi
[ -d "$ndk_dir" ] || {
  printf 'Android NDK was not found; set NDK_DIR or ANDROID_NDK_HOME\n' >&2
  exit 1
}
host_tag=linux-x86_64
if [ "$(uname -s)" = "Darwin" ]; then
  host_tag=darwin-x86_64
fi
toolchain=$ndk_dir/toolchains/llvm/prebuilt/$host_tag/bin
[ -d "$toolchain" ] || {
  printf 'Android NDK toolchain was not found: %s\n' "$toolchain" >&2
  exit 1
}

case "$outfile" in
  /*) absolute_outfile=$outfile ;;
  *) absolute_outfile=$root/$outfile ;;
esac
mkdir -p "$(dirname -- "$absolute_outfile")"
temporary_directory=$(mktemp -d "${TMPDIR:-/tmp}/gam-android-app.XXXXXX")
trap 'rm -rf "$temporary_directory"' EXIT HUP INT TERM
stage=$temporary_directory/stage
gen=$temporary_directory/gen
classes=$temporary_directory/classes
dex=$temporary_directory/dex
mkdir -p "$stage" "$gen" "$classes" "$dex"

abis=${ABIS:-arm64-v8a,x86_64}
old_ifs=$IFS
IFS=,
# shellcheck disable=SC2086
set -- $abis
IFS=$old_ifs
for abi; do
  case "$abi" in
    arm64-v8a)
      go_arch=arm64
      compiler=$toolchain/aarch64-linux-android29-clang
      ;;
    x86_64)
      go_arch=amd64
      compiler=$toolchain/x86_64-linux-android29-clang
      ;;
    *)
      printf 'unsupported ABI: %s\n' "$abi" >&2
      exit 1
      ;;
  esac
  [ -x "$compiler" ] || {
    printf 'NDK compiler was not found: %s\n' "$compiler" >&2
    exit 1
  }
  mkdir -p "$stage/lib/$abi"
  CGO_ENABLED=1 GOOS=android GOARCH=$go_arch CC=$compiler go -C "$root" build -trimpath -buildmode=c-shared \
    -ldflags '-s -w -extldflags=-Wl,-z,max-page-size=16384' \
    -o "$stage/lib/$abi/libgamnode.so" ./cmd/gam-android-node
done

resources_zip=$temporary_directory/res.zip
base_apk=$temporary_directory/base.apk
"$aapt2" compile --dir "$root/tools/android-app/res" -o "$resources_zip"
"$aapt2" link -I "$android_jar" --manifest "$root/tools/android-app/AndroidManifest.xml" \
  --min-sdk-version 29 --target-sdk-version 35 --java "$temporary_directory/gen" \
  -o "$base_apk" "$resources_zip"

sources_file=$temporary_directory/sources.list
printf '"%s"\n' "$root/tools/android-agent/src/com/gaoge/gam/agent/Framing.java" >"$sources_file"
find "$root/tools/android-app/src" -type f -name '*.java' -print | LC_ALL=C sort | while IFS= read -r source; do
  escaped=$(printf '%s' "$source" | sed 's/\\/\\\\/g; s/"/\\"/g')
  printf '"%s"\n' "$escaped"
done >>"$sources_file"
find "$temporary_directory/gen" -type f -name '*.java' -print | LC_ALL=C sort | while IFS= read -r source; do
  escaped=$(printf '%s' "$source" | sed 's/\\/\\\\/g; s/"/\\"/g')
  printf '"%s"\n' "$escaped"
done >>"$sources_file"
"$javac" --release 11 -encoding UTF-8 -classpath "$android_jar:$zxing_jar" -d "$classes" "@$sources_file"
classes_jar=$temporary_directory/classes.jar
"$jar_tool" --create --file "$classes_jar" -C "$classes" .
"$d8" --min-api 29 --lib "$android_jar" --output "$dex" "$classes_jar" "$zxing_jar"
cp "$dex/classes.dex" "$stage/classes.dex"

"$jar_tool" -0uf "$base_apk" -C "$stage" classes.dex
for abi; do
  "$jar_tool" -0uf "$base_apk" -C "$stage" "lib/$abi/libgamnode.so"
done

aligned=$temporary_directory/aligned.apk
if ! "$zipalign" -P 16 -f 4 "$base_apk" "$aligned"; then
  rm -f "$aligned"
  "$zipalign" -p -f 4 "$base_apk" "$aligned"
fi

keystore=${KEYSTORE:-}
key_alias=${KEY_ALIAS:-androiddebugkey}
keystore_pass_env=${KEYSTORE_PASS_ENV:-}
if [ -z "$keystore" ]; then
  keystore=$root/.cache/android-app/debug.keystore
  keystore_pass_env=GAM_ANDROID_APP_DEBUG_KEYSTORE_PASS
  export GAM_ANDROID_APP_DEBUG_KEYSTORE_PASS=android
  if [ ! -f "$keystore" ]; then
    mkdir -p "$(dirname -- "$keystore")"
    "$keytool" -genkeypair -keystore "$keystore" -storepass "$GAM_ANDROID_APP_DEBUG_KEYSTORE_PASS" \
      -keypass "$GAM_ANDROID_APP_DEBUG_KEYSTORE_PASS" -alias "$key_alias" \
      -dname 'CN=GAM Android App,O=Gaoge Agent Machine' -keyalg RSA -keysize 2048 -validity 10000
  fi
fi
if [ -z "$keystore_pass_env" ]; then
  printf 'KEYSTORE_PASS_ENV must name the keystore password environment variable\n' >&2
  exit 1
fi
keystore_password=$(printenv "$keystore_pass_env" 2>/dev/null || true)
[ -n "$keystore_password" ] || {
  printf 'keystore password environment variable is empty: %s\n' "$keystore_pass_env" >&2
  exit 1
}
"$apksigner" sign --ks "$keystore" --ks-key-alias "$key_alias" \
  --ks-pass "env:$keystore_pass_env" --out "$absolute_outfile" "$aligned"
"$apksigner" verify "$absolute_outfile"

if command -v sha256sum >/dev/null 2>&1; then
  hash=$(sha256sum "$absolute_outfile" | awk '{print $1}')
else
  hash=$(shasum -a 256 "$absolute_outfile" | awk '{print $1}')
fi
hash_line=sha256:$hash
printf '%s\n' "$hash_line" | tee "$absolute_outfile.sha256"
