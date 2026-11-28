#!/bin/bash
# build-jvm-runner.sh — build aixfy-jvm-runner, the native `java`
# launcher for Android (aixfy-jvm-runner/jvm_runner.c).
#
#   ./scripts/build-jvm-runner.sh            — arm64 Android binary
#                                              (NDK clang) into
#                                              tools/aixfy-jvm-runner
#   ./scripts/build-jvm-runner.sh --host-test
#                                            — host (Linux x86_64)
#                                              binary into /tmp, for
#                                              exercising the runner
#                                              against the desktop JDK
#                                              in this sandbox
#
# Android target: aarch64-linux-android, min API 24 (the Termux
# OpenJDK 17 needs API 24+). The binary is a PIE executable, the
# same shape as the Go CLI binary the app ships in jniLibs.
# NDK location: ANDROID_NDK_HOME, else ANDROID_HOME/ANDROID_SDK_ROOT
# + ndk/<highest>, else ~/workspace/tools/android-sdk/ndk/*.
set -euo pipefail
cd "$(dirname "$0")/.."

HOST_TEST=false
if [ "${1:-}" = "--host-test" ]; then HOST_TEST=true; fi

SRC="aixfy-jvm-runner/jvm_runner.c"
JNI_INC=""

if $HOST_TEST; then
  CC="${CC:-cc}"
  JAVA_HOME="${JAVA_HOME:-$HOME/workspace/tools/jdk-17}"
  JNI_INC="-I$JAVA_HOME/include -I$JAVA_HOME/include/linux"
  OUT="${2:-/tmp/aixfy-jvm-runner-host}"
  echo "Building host test runner: $OUT"
  # shellcheck disable=SC2086
  $CC -O2 -Wall -Wextra $JNI_INC "$SRC" -o "$OUT" -ldl -lz
  chmod 755 "$OUT"
  echo "Built $OUT"
  exit 0
fi

# --- Android arm64 build (NDK clang) ---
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
CLANG=""
# Host prebuilt dir: the NDK ships one LLVM toolchain per host
# OS, and the old code hardcoded the Linux one, so the script
# died on macOS ("NDK clang not found"). Darwin is darwin-arm64
# on Apple Silicon, darwin-x86_64 on Intel — older NDKs only
# ship the Intel dir, so try it as a fallback when the arm64
# dir is absent. An unknown host fails loudly, never silently
# picks a wrong prebuilt.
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
for pre in $PREBUILTS; do
  cand="$NDK/toolchains/llvm/prebuilt/$pre/bin/aarch64-linux-android24-clang"
  if [ -x "$cand" ]; then CLANG="$cand"; break; fi
done
if [ -z "$CLANG" ]; then
  echo "Error: NDK clang not found under $NDK/toolchains/llvm/prebuilt/ (tried: $PREBUILTS)" >&2
  exit 1
fi
# JNI headers: the NDK has none — jni.h ships with the JDK. The
# desktop JDK's include/linux/jni_md.h is used for the headers
# only; the binary links nothing from the desktop JDK (libjvm is
# dlopen'd at runtime on the phone).
JDK_INC="${JAVA_HOME:-$HOME/workspace/tools/jdk-17}"
if [ ! -f "$JDK_INC/include/jni.h" ]; then
  echo "Error: jni.h not found under $JDK_INC/include (set JAVA_HOME to a JDK)." >&2
  exit 1
fi
OUT="tools/aixfy-jvm-runner"
mkdir -p tools
echo "Building Android arm64 runner with $CLANG"
"$CLANG" -O2 -Wall -Wextra -target aarch64-linux-android24 \
  -I"$JDK_INC/include" -I"$JDK_INC/include/linux" \
  "$SRC" -o "$OUT" -ldl -lz
chmod 755 "$OUT"
echo "Built $OUT ($(wc -c < "$OUT" | tr -d ' ') bytes)"
# FIMP-21: the only inspection of the output used to be discarded
# (`file ... || true`) — a broken/truncated runner shipped into
# the bundle unchecked (the release smoke test only checks the file
# exists). The runner cannot be executed on the release host, but
# its ELF header/arch can: assert it is the expected arm64 PIE
# executable, and fail loudly otherwise. Both substrings are
# checked separately so a `file` version that phrases the line
# slightly differently still passes when the facts hold.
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
echo "Runner OK: $info"
