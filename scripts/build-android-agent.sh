#!/usr/bin/env bash
set -eu

root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
outfile=${1:-.cache/android-agent/gam-android-agent.jar}
sdk_dir=${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}
if [ -z "$sdk_dir" ]; then
  if [ -d "$HOME/Android/Sdk" ]; then
    sdk_dir=$HOME/Android/Sdk
  else
    sdk_dir=$HOME/Library/Android/sdk
  fi
fi
if [ ! -d "$sdk_dir" ]; then
  printf 'Android SDK was not found; set ANDROID_HOME or ANDROID_SDK_ROOT\n' >&2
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
  if [ ! -d "$platform_dir" ]; then
    printf 'Android platform android-%s was not found\n' "$api_level" >&2
    exit 1
  fi
else
  platform_dir=''
  for candidate in "$sdk_dir"/platforms/android-*; do
    [ -d "$candidate" ] || continue
    level=${candidate##*/android-}
    case "$level" in
      '' | *[!0-9]*) continue ;;
    esac
    [ "$level" -ge 29 ] || continue
    if [ -z "$platform_dir" ] || [ "$level" -gt "${platform_dir##*/android-}" ]; then
      platform_dir=$candidate
    fi
  done
  if [ -z "$platform_dir" ]; then
    printf 'no installed Android platform >= 29 was found\n' >&2
    exit 1
  fi
fi
android_jar=$platform_dir/android.jar
if [ ! -f "$android_jar" ]; then
  printf 'android.jar was not found: %s\n' "$android_jar" >&2
  exit 1
fi

build_tools=${BUILD_TOOLS:-}
if [ -n "$build_tools" ]; then
  case "$build_tools" in
    [0-9]*.[0-9]*.[0-9]*) ;;
    *)
      printf 'BUILD_TOOLS must be a version such as 36.1.0\n' >&2
      exit 1
      ;;
  esac
  requested_major=${build_tools%%.*}
  [ "$requested_major" -ge 30 ] || {
    printf 'BUILD_TOOLS must be 30.0.0 or higher\n' >&2
    exit 1
  }
  build_tools_dir=$sdk_dir/build-tools/$build_tools
else
  build_tools_dir=''
  best_key=''
  for candidate in "$sdk_dir"/build-tools/*; do
    [ -d "$candidate" ] || continue
    version=${candidate##*/}
    case "$version" in
      [0-9]*.[0-9]*.[0-9]*) ;;
      *) continue ;;
    esac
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
if [ -z "${build_tools_dir:-}" ] || [ ! -d "$build_tools_dir" ]; then
  printf 'no installed Android build-tools >= 30 was found\n' >&2
  exit 1
fi
d8=$build_tools_dir/d8
if [ ! -x "$d8" ]; then
  printf 'd8 was not found: %s\n' "$d8" >&2
  exit 1
fi

if [ -n "${JAVA_HOME:-}" ] && [ -x "$JAVA_HOME/bin/javac" ]; then
  javac=$JAVA_HOME/bin/javac
elif command -v javac >/dev/null 2>&1; then
  javac=$(command -v javac)
else
  printf 'javac was not found; set JAVA_HOME or add javac to PATH\n' >&2
  exit 1
fi

case "$outfile" in
  /*) absolute_outfile=$outfile ;;
  *) absolute_outfile=$root/$outfile ;;
esac
mkdir -p "$(dirname -- "$absolute_outfile")"

temporary_directory=$(mktemp -d "${TMPDIR:-/tmp}/gam-android-agent.XXXXXX")
trap 'rm -rf "$temporary_directory"' EXIT HUP INT TERM
classes_directory=$temporary_directory/classes
input_jar=$temporary_directory/classes.jar
mkdir -p "$classes_directory"

sources_file=$temporary_directory/sources.list
find "$root/tools/android-agent/src" -type f -name '*.java' -print | LC_ALL=C sort | while IFS= read -r source; do
  escaped=$(printf '%s' "$source" | sed 's/\\/\\\\/g; s/"/\\"/g')
  printf '"%s"\n' "$escaped"
done >"$sources_file"
if [ ! -s "$sources_file" ]; then
  printf 'no Android agent Java sources were found\n' >&2
  exit 1
fi

"$javac" --release 11 -encoding UTF-8 -classpath "$android_jar" -d "$classes_directory" "@$sources_file"
if [ -n "${JAVA_HOME:-}" ] && [ -x "$JAVA_HOME/bin/jar" ]; then
  jar_tool=$JAVA_HOME/bin/jar
elif command -v jar >/dev/null 2>&1; then
  jar_tool=$(command -v jar)
else
  printf 'jar was not found next to javac or on PATH\n' >&2
  exit 1
fi
"$jar_tool" --create --file "$input_jar" -C "$classes_directory" .
rm -f "$absolute_outfile"
"$d8" --min-api 29 --output "$absolute_outfile" "$input_jar"

if command -v sha256sum >/dev/null 2>&1; then
  hash=$(sha256sum "$absolute_outfile" | awk '{print $1}')
else
  hash=$(shasum -a 256 "$absolute_outfile" | awk '{print $1}')
fi
hash_line=sha256:$hash
printf '%s\n' "$hash_line" | tee "$absolute_outfile.sha256"
