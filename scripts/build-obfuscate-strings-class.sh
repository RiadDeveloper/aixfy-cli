#!/bin/bash
# build-obfuscate-strings-class.sh — precompile
# aixfy-obfuscate-strings/ObfuscateStrings.java into
# tools/obfuscate-strings/ObfuscateStrings.class.
#
# The build runs the precompiled class (see obfuscateStrings in
# pkg/commands/obfuscate_strings.go) instead of
# `java ObfuscateStrings.java`: the single-file source-launch form
# does not exist under the Android JVM bridge. Run this after
# editing ObfuscateStrings.java, and commit the rebuilt class — it
# ships in the tool tree (and in the Android bundle) like any
# other tool file.
#
# Needs: a JDK (JAVA_HOME or java on PATH) and tools/asm-9.11.1.jar.
set -euo pipefail
cd "$(dirname "$0")/.."

JAVAC="${JAVA_HOME:-}/bin/javac"
if [ ! -x "$JAVAC" ]; then
  JAVAC="$(command -v javac || true)"
fi
if [ -z "$JAVAC" ] || [ ! -x "$JAVAC" ]; then
  echo "Error: no javac found (set JAVA_HOME or put javac on PATH)." >&2
  exit 1
fi
ASM_JAR="tools/asm-9.11.1.jar"
if [ ! -f "$ASM_JAR" ]; then
  echo "Error: $ASM_JAR not found — run 'git lfs pull' first." >&2
  exit 1
fi

OUT_DIR="tools/obfuscate-strings"
mkdir -p "$OUT_DIR"
# -source/-target 8: the class must run on any JDK the tool
# supports (11+), and ObfuscateStrings uses nothing newer.
# -g:none keeps the class deterministic; the source file has no
# debug info worth keeping. -encoding UTF-8: the comments carry
# non-ASCII (em-dashes), and a bare javac defaults to US-ASCII.
"$JAVAC" -source 8 -target 8 -g:none -Xlint:-options -encoding UTF-8 -cp "$ASM_JAR" \
  -d "$OUT_DIR" aixfy-obfuscate-strings/ObfuscateStrings.java
# Deterministic timestamps, like the other hand-built jars: a
# rebuild of unchanged source must not churn the files. (javac
# emits ObfuscateStrings$ObfuscatingVisitor.class for the nested
# visitor and ObfuscateStrings$ObfuscatingVisitor$1.class for its
# anonymous MethodVisitor too — all of them ship.) `touch -t` is
# POSIX (BSD/macOS included); `touch -d` is GNU-only and fails on
# macOS. -t takes local time, so pin TZ=UTC to keep the
# 1980-01-01 00:00:00 UTC instant the old -d form set.
TZ=UTC touch -t 198001010000.00 "$OUT_DIR"/ObfuscateStrings*.class
echo "Built $OUT_DIR/ObfuscateStrings.class ($(wc -c < "$OUT_DIR/ObfuscateStrings.class" | tr -d ' ') bytes, $(ls "$OUT_DIR"/ObfuscateStrings*.class | wc -l) class files)"
