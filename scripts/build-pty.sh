#!/bin/bash
# build-pty.sh — build aixfy-pty, the PTY relay for the editor
# terminal panel (aixfy-pty/pty_runner.c).
#
#   ./scripts/build-pty.sh            — arm64 Android binary
#                                       (NDK clang) into tools/
#   ./scripts/build-pty.sh --host-test [out]
#                                     — host (Linux x86_64) binary
#                                       for exercising the relay
#                                       against the desktop bash
#
# Android target: aarch64-linux-android, min API 24, PIE — the
# same shape as the other native libraries the app ships.
# NDK location: ANDROID_NDK_HOME, else ANDROID_HOME/ANDROID_SDK_ROOT
# + ndk/<highest>, else ~/workspace/tools/android-sdk/ndk/*.
set -euo pipefail
cd "$(dirname "$0")/.."

SRC="aixfy-pty/pty_runner.c"

if [ "${1:-}" = "--host-test" ]; then
  CC="${CC:-cc}"
  OUT="${2:-/tmp/aixfy-pty-host}"
  echo "Building host test PTY relay: $OUT"
  "$CC" -O2 -Wall -Wextra "$SRC" -o "$OUT"
  chmod 755 "$OUT"
  echo "Built $OUT"
  exit 0
fi

NDK=""
if [ -n "${ANDROID_NDK_HOME:-}" ] && [ -d "$ANDROID_NDK_HOME" ]; then
  NDK="$ANDROID_NDK_HOME"
else
  for root in "${ANDROID_HOME:-}" "${ANDROID_SDK_ROOT:-}" "$HOME/workspace/tools/android-sdk"; do
    [ -n "$root" ] && [ -d "$root/ndk" ] || continue
    NDK="$(ls -d "$root"/ndk/*/ 2>/dev/null | sort -V | tail -1)"
    [ -n "$NDK" ] && break
  done
fi
if [ -z "$NDK" ] || [ ! -d "$NDK" ]; then
  echo "Error: no Android NDK found (set ANDROID_NDK_HOME)." >&2
  exit 1
fi
case "$(uname -s)" in
  Darwin)
    if [ "$(uname -m)" = "arm64" ]; then
      PREBUILTS="darwin-arm64 darwin-x86_64"
    else
      PREBUILTS="darwin-x86_64"
    fi
    ;;
  Linux) PREBUILTS="linux-x86_64" ;;
  *)
    echo "Error: unsupported host OS '$(uname -s)' (need Linux or macOS)." >&2
    exit 1
    ;;
esac
CLANG=""
for pre in $PREBUILTS; do
  cand="$NDK/toolchains/llvm/prebuilt/$pre/bin/aarch64-linux-android24-clang"
  if [ -x "$cand" ]; then CLANG="$cand"; break; fi
done
if [ -z "$CLANG" ]; then
  echo "Error: NDK clang not found under $NDK/toolchains/llvm/prebuilt/ (tried: $PREBUILTS)" >&2
  exit 1
fi

OUT="tools/aixfy-pty"
mkdir -p tools
echo "Building Android arm64 PTY relay with $CLANG"
# -Wl,-z,max-page-size=16384: 16 KB LOAD alignment, like every
# other native library the app ships (the APK packager enforces it).
"$CLANG" -O2 -Wall -Wextra -target aarch64-linux-android24 \
  -Wl,-z,max-page-size=16384 -Wl,-z,common-page-size=16384 \
  "$SRC" -o "$OUT"
chmod 755 "$OUT"
echo "Built $OUT ($(wc -c < "$OUT" | tr -d ' ') bytes)"
if ! info=$(file "$OUT" 2>/dev/null); then
  echo "Error: 'file' could not inspect $OUT (is 'file' installed?)." >&2
  exit 1
fi
case "$info" in
  *"ELF 64-bit LSB pie executable"*"ARM aarch64"*) ;;
  *)
    echo "Error: $OUT is not the expected ARM aarch64 ELF PIE executable:" >&2
    echo "  $info" >&2
    exit 1
    ;;
esac
