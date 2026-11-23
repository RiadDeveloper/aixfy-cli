#!/bin/bash
# Manual rebuild of the AixfyXtend driver jar
# (compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar) without Gradle
# (Gradle daemon TCP is blocked by the sandbox runtime).
# Mirrors aixfy-xtend-compiler/build.gradle.kts and
# scripts/rebuild-aixfyc-jar.sh (kotlinc, jvmTarget 11 — the shipped
# jar's classes are major version 55 — shadow merge of the Xtend
# engine + the driver).
#
# Method: full shadow rebuild from the component jars (NOT surgical
# replacement). The 42 engine jars are the exact set the tool's own
# resolver returns for XtendCoreCoord (verified: COUNT=42, ~26 MB);
# they are resolved here from the on-disk Maven-layout stores by
# coordinate, in store order (repo dependencies/ first, then the
# user store, then the local Maven cache, then the Gradle cache).
# Merge order is the coordinate list below, first wins on duplicates:
# driver classes are merged last so they win over any same-named
# entry (none expected). META-INF/services files are concatenated and
# de-duplicated (Guice/EMF lookups live there — dropping them breaks
# the compiler). Signatures and root module-info.class are dropped,
# like shadow does. License/notice/about files are KEPT (first wins):
# the engine jars are EPL-2.0/Apache-2.0 code redistributed
# unmodified, so their attribution travels with the jar; a generated
# META-INF/AIXFYXTEND-NOTICE.txt lists every bundled component with
# its license, so attribution is complete even where duplicate
# license files collapse to one.
#
# The merge is done with Python's zipfile, NOT the `jar` tool:
# `jar xf`/`jar cfm` mangle non-ASCII entry names and synthesize a
# module-info.class the shipped jar does not have (same lesson as
# rebuild-aixfyc-jar.sh).
#
# Paths: the repo root is derived from this script's location, and the
# home directory (Gradle cache, JDKs) defaults to $HOME and can be
# overridden with AIXFY_HOME_DIR. No absolute /home/hatch paths are
# hardcoded.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOME_DIR="${AIXFY_HOME_DIR:-$HOME}"
export JAVA_HOME="$HOME_DIR/workspace/tools/jdk-17"
export PATH="$JAVA_HOME/bin:$PATH"
unset JDK_JAVA_OPTIONS

PROJ="$REPO_ROOT/aixfy-xtend-compiler"
M2="$HOME_DIR/.gradle/caches/modules-2/files-2.1"
MVN="$HOME_DIR/workspace/maven-cache/maven2"
USTORE="$HOME_DIR/.config/aixfy/dependencies"
RSTORE="$REPO_ROOT/dependencies"
WORK="$HOME_DIR/workspace/aixfy-rebuild-work/aixfyxtend"
rm -rf "$WORK"; mkdir -p "$WORK/classes"

# The 42 engine artifacts (group:artifact:version), exactly as the
# tool's resolver returns them for org.eclipse.xtend.core 2.38.0.
ENGINE_COORDS=(
  "aopalliance:aopalliance:1.0"
  "ch.qos.reload4j:reload4j:1.2.26"
  "com.google.code.findbugs:jsr305:3.0.2"
  "com.google.errorprone:error_prone_annotations:2.36.0"
  "com.google.guava:failureaccess:1.0.2"
  "com.google.guava:guava:33.4.0-jre"
  "com.google.guava:listenablefuture:9999.0-empty-to-avoid-conflict-with-guava"
  "com.google.inject:guice:7.0.0"
  "com.google.j2objc:j2objc-annotations:3.0.0"
  "io.github.classgraph:classgraph:4.8.179"
  "jakarta.inject:jakarta.inject-api:2.0.1"
  "org.antlr:antlr-runtime:3.2"
  "org.checkerframework:checker-qual:3.43.0"
  "org.eclipse.emf:org.eclipse.emf.common:2.46.0"
  "org.eclipse.emf:org.eclipse.emf.ecore:2.43.0"
  "org.eclipse.emf:org.eclipse.emf.ecore.xmi:2.37.0"
  "org.eclipse.jdt:ecj:3.37.0"
  "org.eclipse.jdt:org.eclipse.jdt.core:3.37.0"
  "org.eclipse.platform:org.eclipse.core.commands:3.12.0"
  "org.eclipse.platform:org.eclipse.core.contenttype:3.9.300"
  "org.eclipse.platform:org.eclipse.core.expressions:3.9.300"
  "org.eclipse.platform:org.eclipse.core.filesystem:1.10.300"
  "org.eclipse.platform:org.eclipse.core.jobs:3.15.200"
  "org.eclipse.platform:org.eclipse.core.resources:3.20.100"
  "org.eclipse.platform:org.eclipse.core.runtime:3.31.0"
  "org.eclipse.platform:org.eclipse.equinox.app:1.7.0"
  "org.eclipse.platform:org.eclipse.equinox.common:3.19.0"
  "org.eclipse.platform:org.eclipse.equinox.preferences:3.11.0"
  "org.eclipse.platform:org.eclipse.equinox.registry:3.12.0"
  "org.eclipse.platform:org.eclipse.osgi:3.23.100"
  "org.eclipse.platform:org.eclipse.text:3.14.0"
  "org.eclipse.xtend:org.eclipse.xtend.core:2.38.0"
  "org.eclipse.xtend:org.eclipse.xtend.lib:2.38.0"
  "org.eclipse.xtend:org.eclipse.xtend.lib.macro:2.38.0"
  "org.eclipse.xtext:org.eclipse.xtext:2.38.0"
  "org.eclipse.xtext:org.eclipse.xtext.common.types:2.38.0"
  "org.eclipse.xtext:org.eclipse.xtext.util:2.38.0"
  "org.eclipse.xtext:org.eclipse.xtext.xbase:2.38.0"
  "org.eclipse.xtext:org.eclipse.xtext.xbase.lib:2.38.0"
  "org.osgi:org.osgi.service.prefs:1.1.2"
  "org.osgi:osgi.annotation:8.0.1"
  "org.ow2.asm:asm:9.7.1"
)

# Deterministic jar lookup across the Gradle cache and the local Maven
# caches (same helper shape as rebuild-aixfyc-jar.sh): newest by
# mtime wins, ties broken by path.
find_jar() {
  local matches count picked
  matches=$( { find "$M2" "$MVN" -name "$1" 2>/dev/null | grep -v sources | sort; } )
  count=$(printf '%s' "$matches" | grep -c . || true)
  if [ "$count" -eq 0 ]; then
    echo ""
    return 0
  fi
  if [ "$count" -gt 1 ]; then
    echo "find_jar: $count copies of $1 in caches; using newest by mtime" >&2
  fi
  picked=$(printf '%s\n' "$matches" | while read -r f; do stat -c '%Y %n' "$f"; done | sort -rn -k1,1 -k2 | head -1 | cut -d' ' -f2-)
  echo "$picked"
}

# Resolve one engine coordinate from the Maven-layout stores first
# (deterministic path), falling back to a filename search in the
# Gradle/Maven caches.
find_engine_jar() {
  local group="$1" artifact="$2" version="$3"
  local gpath="${group//.//}"
  local fname="$artifact-$version.jar"
  local store cand
  for store in "$RSTORE" "$USTORE" "$MVN"; do
    cand="$store/$gpath/$artifact/$version/$fname"
    if [ -f "$cand" ]; then echo "$cand"; return 0; fi
  done
  cand=$(find_jar "$fname")
  if [ -n "$cand" ]; then echo "$cand"; return 0; fi
  echo ""
  return 0
}

KOTLINC=$(find_jar "kotlin-compiler-embeddable-2.4.21.jar")
KAPT=$(find_jar "kotlin-annotation-processing-embeddable-2.4.21.jar")
STDLIB=$(find_jar "kotlin-stdlib-2.4.21.jar")
REFLECT=$(find_jar "kotlin-reflect-2.4.21.jar")
TROVE=$(find_jar "trove4j-1.0.20200330.jar")
ANNOT=$(find_jar "annotations-13.0.jar")
SCRIPT_RT=$(find_jar "kotlin-script-runtime-2.4.21.jar")
DAEMON=$(find_jar "kotlin-daemon-embeddable-2.4.21.jar")
COROUTINES=$(find_jar "kotlinx-coroutines-core-jvm-1.8.0.jar")

for j in "$KOTLINC" "$STDLIB" "$TROVE" "$ANNOT" "$SCRIPT_RT" "$DAEMON" "$COROUTINES"; do
  [ -f "$j" ] || { echo "MISSING kotlinc jar: $j"; exit 1; }
done

ENGINE_JARS=()
for coord in "${ENGINE_COORDS[@]}"; do
  IFS=':' read -r g a v <<< "$coord"
  j=$(find_engine_jar "$g" "$a" "$v")
  [ -f "$j" ] || { echo "MISSING engine jar: $coord"; exit 1; }
  ENGINE_JARS+=("$j")
done
echo "all ${#ENGINE_JARS[@]} engine jars found"

ENGINE_CP=$(IFS=:; echo "${ENGINE_JARS[*]}")
CP="$ENGINE_CP:$STDLIB"

echo "=== compiling ==="
# shellcheck disable=SC2046
java -cp "$KOTLINC:$STDLIB:$TROVE:$SCRIPT_RT:$ANNOT:$DAEMON:$COROUTINES" org.jetbrains.kotlin.cli.jvm.K2JVMCompiler \
  -cp "$CP" -d "$WORK/classes" -jvm-target 11 -module-name aixfyxtend \
  $(find "$PROJ/src/main/kotlin" -name '*.kt' | sort)
echo "compile OK: $(find "$WORK/classes" -name '*.class' | wc -l) classes"

OUT_JAR="$REPO_ROOT/compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar"
mkdir -p "$(dirname "$OUT_JAR")"

echo "=== building shadow jar ==="
# The coordinate list is passed through for the generated NOTICE file.
python3 - "$WORK/new.jar" "$WORK/classes" "${ENGINE_JARS[@]}" "$STDLIB" <<PYEOF
import os, sys, zipfile
out, classes_dir = sys.argv[1], sys.argv[2]
inputs = sys.argv[3:]
coords = """$(printf '%s\n' "${ENGINE_COORDS[@]}")"""
seen = {}          # name -> (data, source jar)
services = {}      # service name -> [lines in first-seen order]
service_order = []
def add_service(name, data, src):
    lines = [l.strip() for l in data.decode("utf-8", "replace").splitlines()
             if l.strip() and not l.strip().startswith("#")]
    if name not in services:
        services[name] = []
        service_order.append(name)
    for l in lines:
        if l not in services[name]:
            services[name].append(l)
for src in inputs:
    with zipfile.ZipFile(src) as zin:
        for info in zin.infolist():
            name = info.filename
            if name.endswith("/"):
                continue
            if name == "META-INF/MANIFEST.MF":
                continue
            if name == "module-info.class":
                continue
            if name.startswith("META-INF/") and (name.endswith(".SF") or name.endswith(".DSA") or name.endswith(".RSA")):
                continue
            if name.startswith("META-INF/services/"):
                add_service(name, zin.read(name), src)
                continue
            if name not in seen:
                seen[name] = zin.read(name)
# AixfyXtend's own classes win over any same-named entry (none expected).
for root, dirs, files in os.walk(classes_dir):
    dirs.sort()
    for f in sorted(files):
        path = os.path.join(root, f)
        arc = os.path.relpath(path, classes_dir).replace(os.sep, "/")
        seen[arc] = open(path, "rb").read()
manifest = ("Manifest-Version: 1.0\r\n"
            "Main-Class: com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt\r\n"
            "AixfyXtend-Version: 1.0.0\r\n"
            "Xtend-Engine: 2.38.0\r\n\r\n").encode()
notice = ("AixfyXtend 1.0.0 — bundled components\r\n"
          "======================================\r\n"
          "The driver (com.riaddeveloper.aixfy.xtendcompiler) is Aixfy's own code.\r\n"
          "The Xtend 2.38.0 compiler engine below is Eclipse code, redistributed\r\n"
          "unmodified under the Eclipse Public License 2.0\r\n"
          "(https://www.eclipse.org/legal/epl-2.0/); other components carry the\r\n"
          "licenses noted with them (Apache-2.0 unless stated). Sources:\r\n"
          "https://github.com/eclipse/xtext\r\n"
          "Also bundled: org.jetbrains.kotlin:kotlin-stdlib:2.4.21\r\n"
          "(Apache-2.0) — the driver's own runtime.\r\n\r\n" +
          coords + "\r\n").encode()
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as zout:
    zi = zipfile.ZipInfo("META-INF/MANIFEST.MF", date_time=(1980, 1, 1, 0, 0, 0))
    zi.compress_type = zipfile.ZIP_DEFLATED
    zout.writestr(zi, manifest)
    for name in sorted(seen):
        zi = zipfile.ZipInfo(name, date_time=(1980, 1, 1, 0, 0, 0))
        zi.compress_type = zipfile.ZIP_DEFLATED
        zi.external_attr = 0o644 << 16
        zout.writestr(zi, seen[name])
    for name in service_order:
        body = ("\n".join(services[name]) + "\n").encode()
        zi = zipfile.ZipInfo(name, date_time=(1980, 1, 1, 0, 0, 0))
        zi.compress_type = zipfile.ZIP_DEFLATED
        zi.external_attr = 0o644 << 16
        zout.writestr(zi, body)
    zi = zipfile.ZipInfo("META-INF/AIXFYXTEND-NOTICE.txt", date_time=(1980, 1, 1, 0, 0, 0))
    zi.compress_type = zipfile.ZIP_DEFLATED
    zi.external_attr = 0o644 << 16
    zout.writestr(zi, notice)
print(f"shadow jar: {len(seen)} entries + {len(service_order)} merged services")
PYEOF
echo "rebuilt jar: $(du -h "$WORK/new.jar" | cut -f1) bytes: $(stat -c %s "$WORK/new.jar")"
cp "$WORK/new.jar" "$OUT_JAR"
ls -la "$OUT_JAR"

echo "=== smoke check ==="
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR" com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt >/dev/null \
  || { echo "SMOKE FAIL: AixfyXtendCompilerKt class not found in rebuilt jar"; exit 1; }
echo "AixfyXtendCompilerKt class OK"
java -jar "$OUT_JAR" --version | grep -q "AixfyXtend 1.0.0" \
  || { echo "SMOKE FAIL: --version did not print AixfyXtend 1.0.0"; exit 1; }
echo "--version OK"
# A good file must compile and emit Java; a broken file must exit 1
# (this is the driver improvement over Eclipse's Main, which can exit
# 0 while errors were reported).
SMOKE_DIR="$WORK/smoke"
mkdir -p "$SMOKE_DIR/src/com/example" "$SMOKE_DIR/out"
cat > "$SMOKE_DIR/src/com/example/Smoke.xtend" <<'XEOF'
package com.example
class Smoke {
  def String greet(String name) {
    '''Hello «name»'''
  }
}
XEOF
java -jar "$OUT_JAR" --cp "$STDLIB" --out "$SMOKE_DIR/out" "$SMOKE_DIR/src" \
  || { echo "SMOKE FAIL: good file did not compile"; exit 1; }
[ -f "$SMOKE_DIR/out/com/example/Smoke.java" ] \
  || { echo "SMOKE FAIL: no generated Java for good file"; exit 1; }
grep -q "Hello" "$SMOKE_DIR/out/com/example/Smoke.java" \
  || { echo "SMOKE FAIL: template did not survive codegen"; exit 1; }
echo "good-file compile OK"
mkdir -p "$SMOKE_DIR/bad/src/com/example" "$SMOKE_DIR/bad/out"
cat > "$SMOKE_DIR/bad/src/com/example/Bad.xtend" <<'XEOF'
package com.example
class Bad {
  def String broken(String name) {
    return undefinedMethodCall(name)
  }
}
XEOF
if java -jar "$OUT_JAR" --cp "$STDLIB" --out "$SMOKE_DIR/bad/out" "$SMOKE_DIR/bad/src" 2>/dev/null; then
  echo "SMOKE FAIL: broken file exited 0"
  exit 1
fi
echo "broken-file exit-1 OK"
echo "smoke check passed"
