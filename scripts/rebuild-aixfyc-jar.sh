#!/bin/bash
# Manual rebuild of the AixfyC driver jar (compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar)
# without Gradle (Gradle daemon TCP is blocked by the sandbox runtime).
# Mirrors aixfy-kotlin-compiler/build.gradle.kts (kotlinc, jvmTarget 11
# — the shipped jar's classes are major version 55 — shadowJar of the
# Kotlin compiler engine + Kapt + stdlib + reflect).
#
# Method: full shadow rebuild from the component jars (NOT surgical
# replacement). The 2.4.21 upgrade changes the engine itself, so
# patching only AixfyC's own classes inside the 1.9.24 jar would keep
# compiling with the old engine. The component jars are merged in
# Gradle-shadow order (first wins on duplicates): compiler-embeddable,
# kapt-embeddable, stdlib, reflect, daemon-embeddable, script-runtime,
# coroutines, trove4j, annotations, then the freshly compiled AixfyC
# classes. META-INF/services files are concatenated and de-duplicated
# (kapt's CompilerPluginRegistrar/CommandLineProcessor services live
# in the kapt jar, not the compiler jar — dropping them breaks kapt).
# Signatures and root module-info.class are dropped, like shadow does.
#
# The merge is done with Python's zipfile, NOT the `jar` tool:
# `jar xf`/`jar cfm` mangle non-ASCII entry names (the jar embeds
# javaslang/λ.class, which came back as javaslang/?.class and broke the
# compiler at runtime) and synthesize a module-info.class the shipped
# jar does not have.
#
# Paths: the repo root is derived from this script's location, and the home
# directory (Gradle cache, JDKs) defaults to $HOME and can be overridden
# with AIXFY_HOME_DIR. No absolute /home/hatch paths are hardcoded.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOME_DIR="${AIXFY_HOME_DIR:-$HOME}"
export JAVA_HOME="$HOME_DIR/workspace/tools/jdk-17"
export PATH="$JAVA_HOME/bin:$PATH"
unset JDK_JAVA_OPTIONS

PROJ="$REPO_ROOT/aixfy-kotlin-compiler"
M2="$HOME_DIR/.gradle/caches/modules-2/files-2.1"
MVN="$HOME_DIR/workspace/maven-cache/maven2"
WORK="$HOME_DIR/workspace/aixfy-rebuild-work/aixfyc"
rm -rf "$WORK"; mkdir -p "$WORK/classes"

# Deterministic jar lookup across the Gradle cache and the local Maven
# cache (kapt-embeddable / reflect live in the Maven cache here): newest
# by mtime wins, ties broken by path.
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
KOTLINC=$(find_jar "kotlin-compiler-embeddable-2.4.21.jar")
KAPT=$(find_jar "kotlin-annotation-processing-embeddable-2.4.21.jar")
STDLIB=$(find_jar "kotlin-stdlib-2.4.21.jar")
REFLECT=$(find_jar "kotlin-reflect-2.4.21.jar")
TROVE=$(find_jar "trove4j-1.0.20200330.jar")
ANNOT=$(find_jar "annotations-13.0.jar")
SCRIPT_RT=$(find_jar "kotlin-script-runtime-2.4.21.jar")

DAEMON=$(find_jar "kotlin-daemon-embeddable-2.4.21.jar")
COROUTINES=$(find_jar "kotlinx-coroutines-core-jvm-1.8.0.jar")

for j in "$KOTLINC" "$KAPT" "$STDLIB" "$REFLECT" "$TROVE" "$ANNOT" "$SCRIPT_RT" "$DAEMON" "$COROUTINES"; do
  [ -f "$j" ] || { echo "MISSING: $j"; exit 1; }
done
echo "all jars found"

# kotlin-build-tools-api is a compile dep of compiler-embeddable
# 2.4.21, but its classes already ship inside the embeddable jar
# (verified: 226 org/jetbrains/kotlin/build entries), so it is not
# a separate shadow input. kotlin-reflect 1.6.10 is what the POM
# lists, but the 2.4.21 reflect jar is the matching release build
# and is what the script resolves; the old jar shipped reflect
# classes the same way.

CP="$KOTLINC:$KAPT:$STDLIB:$REFLECT:$TROVE:$ANNOT:$DAEMON:$COROUTINES"

echo "=== compiling ==="
# shellcheck disable=SC2046
# 2.4.21's compiler needs kotlinx-coroutines (and the daemon client)
# on its own classpath: KotlinCoreEnvironment references
# CoroutineScope at startup, and the 1.9.24 embeddable bundled
# what it needed while 2.4.21 splits it into separate artifacts.
java -cp "$KOTLINC:$STDLIB:$TROVE:$SCRIPT_RT:$ANNOT:$DAEMON:$COROUTINES" org.jetbrains.kotlin.cli.jvm.K2JVMCompiler \
  -cp "$CP" -d "$WORK/classes" -jvm-target 11 -module-name aixfyc \
  $(find "$PROJ/src/main/kotlin" -name '*.kt' | sort)
echo "compile OK: $(find "$WORK/classes" -name '*.class' | wc -l) classes"

OUT_JAR="$REPO_ROOT/compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar"

echo "=== building shadow jar ==="
python3 - "$WORK/new.jar" "$WORK/classes" "$KOTLINC" "$KAPT" "$STDLIB" "$REFLECT" "$DAEMON" "$SCRIPT_RT" "$COROUTINES" "$TROVE" "$ANNOT" <<'PYEOF'
import os, sys, zipfile
out, classes_dir = sys.argv[1], sys.argv[2]
inputs = sys.argv[3:]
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
# AixfyC's own classes win over any same-named entry (none expected).
for root, dirs, files in os.walk(classes_dir):
    dirs.sort()
    for f in sorted(files):
        path = os.path.join(root, f)
        arc = os.path.relpath(path, classes_dir).replace(os.sep, "/")
        seen[arc] = open(path, "rb").read()
manifest = ("Manifest-Version: 1.0\r\n"
            "Main-Class: com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt\r\n"
            "AixfyC-Version: 1.0.0\r\n"
            "Kotlin-Engine: 2.4.21\r\n\r\n").encode()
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
print(f"shadow jar: {len(seen)} entries + {len(service_order)} merged services")
PYEOF
echo "rebuilt jar: $(du -h "$WORK/new.jar" | cut -f1) bytes: $(stat -c %s "$WORK/new.jar")"
cp "$WORK/new.jar" "$OUT_JAR"
ls -la "$OUT_JAR"

echo "=== smoke check ==="
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR" com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt >/dev/null \
  || { echo "SMOKE FAIL: AixfyCompilerKt class not found in rebuilt jar"; exit 1; }
echo "AixfyCompilerKt class OK"
# The kapt plugin services must survive the merge: they live in the
# kapt jar, not the compiler jar, and without them annotation
# processing never runs. (The old check asserted javaslang/λ.class
# survived; Kotlin 2.4.21 no longer ships javaslang at all — JetBrains
# removed that dependency — so the check now asserts the services.)
python3 - "$OUT_JAR" <<'PYEOF'
import sys, zipfile
names = zipfile.ZipFile(sys.argv[1]).namelist()
for svc in ("META-INF/services/org.jetbrains.kotlin.compiler.plugin.CompilerPluginRegistrar",
            "META-INF/services/org.jetbrains.kotlin.compiler.plugin.CommandLineProcessor"):
    assert svc in names, f"SMOKE FAIL: {svc} lost in rebuild"
print("kapt plugin services OK")
PYEOF
# --verbose must no longer swallow the following positional source.
SMOKE_DIR="$WORK/smoke"
mkdir -p "$SMOKE_DIR"
printf 'fun main() { println("smoke") }\n' > "$SMOKE_DIR/Hi.kt"
java -jar "$OUT_JAR" --verbose "$SMOKE_DIR/Hi.kt" --cp "$STDLIB" --out "$SMOKE_DIR/out1" \
  || { echo "SMOKE FAIL: --verbose run failed"; exit 1; }
[ -f "$SMOKE_DIR/out1/HiKt.class" ] \
  || { echo "SMOKE FAIL: --verbose run did not compile Hi.kt"; exit 1; }
java -cp "$SMOKE_DIR/out1:$STDLIB" HiKt | grep -q smoke \
  || { echo "SMOKE FAIL: compiled HiKt did not run"; exit 1; }
echo "smoke check passed"
