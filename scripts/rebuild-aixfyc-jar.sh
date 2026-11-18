#!/bin/bash
# Manual rebuild of the AixfyC driver jar (lib/kotlin-compiler/kotlin-compiler-1.9.24.jar)
# without Gradle (Gradle daemon TCP is blocked by the sandbox runtime).
# Mirrors aixfy-kotlin-compiler/build.gradle.kts (kotlinc, jvmTarget 11
# — the shipped jar's classes are major version 55 — shadowJar of the
# Kotlin compiler engine + Kapt + stdlib + reflect).
#
# Method: surgical replacement. The shipped jar is a 71 MB shadow jar whose
# META-INF/services merges come from the Gradle shadow plugin; re-merging
# them by hand risks silently dropping a service file. So the script
# compiles the (small) AixfyC sources, then replaces ONLY this module's
# own classes + .kotlin_module inside a copy of the shipped jar.
# Every other entry is byte-identical to the shipped jar.
#
# The replacement is done with Python's zipfile, NOT the `jar` tool:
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
KOTLINC=$(find_jar "kotlin-compiler-embeddable-1.9.24.jar")
KAPT=$(find_jar "kotlin-annotation-processing-embeddable-1.9.24.jar")
STDLIB=$(find_jar "kotlin-stdlib-1.9.24.jar")
REFLECT=$(find_jar "kotlin-reflect-1.9.24.jar")
TROVE=$(find_jar "trove4j-1.0.20200330.jar")
ANNOT=$(find_jar "annotations-13.0.jar")
SCRIPT_RT=$(find_jar "kotlin-script-runtime-1.9.24.jar")

for j in "$KOTLINC" "$KAPT" "$STDLIB" "$REFLECT" "$TROVE" "$ANNOT" "$SCRIPT_RT"; do
  [ -f "$j" ] || { echo "MISSING: $j"; exit 1; }
done
echo "all jars found"

CP="$KOTLINC:$KAPT:$STDLIB:$REFLECT:$TROVE:$ANNOT"

echo "=== compiling ==="
# shellcheck disable=SC2046
java -cp "$KOTLINC:$STDLIB:$TROVE:$SCRIPT_RT:$ANNOT" org.jetbrains.kotlin.cli.jvm.K2JVMCompiler \
  -cp "$CP" -d "$WORK/classes" -jvm-target 11 -module-name aixfyc \
  $(find "$PROJ/src/main/kotlin" -name '*.kt' | sort)
echo "compile OK: $(find "$WORK/classes" -name '*.class' | wc -l) classes"

OUT_JAR="$REPO_ROOT/lib/kotlin-compiler/kotlin-compiler-1.9.24.jar"
[ -f "$OUT_JAR" ] || { echo "MISSING shipped jar to patch: $OUT_JAR"; exit 1; }
cp "$OUT_JAR" "$WORK/orig.jar"

echo "=== replacing module classes in shipped jar ==="
python3 - "$WORK/orig.jar" "$WORK/new.jar" "$WORK/classes" <<'PYEOF'
import os, sys, zipfile
orig, new, classes_dir = sys.argv[1], sys.argv[2], sys.argv[3]
PKG = "com/riaddeveloper/aixfy/kotlincompiler/"
MODULE = "META-INF/aixfyc.kotlin_module"
with zipfile.ZipFile(orig) as zin:
    # Keep the package directory entry itself: startswith(PKG) also
    # matches "com/riaddeveloper/aixfy/kotlincompiler/", and dropping it
    # is a needless deviation from the shipped jar (the JVM ignores
    # directory entries, but there is no reason to lose one).
    kept = [(i, zin.read(i.filename)) for i in zin.infolist()
            if (i.filename == PKG or not i.filename.startswith(PKG)) and i.filename != MODULE]
# Fresh classes get a fixed timestamp, so the rebuilt jar is reproducible.
new_entries = []
for root, dirs, files in os.walk(classes_dir):
    dirs.sort()
    for f in sorted(files):
        path = os.path.join(root, f)
        arc = os.path.relpath(path, classes_dir).replace(os.sep, "/")
        zi = zipfile.ZipInfo(arc, date_time=(1980, 1, 1, 0, 0, 0))
        zi.compress_type = zipfile.ZIP_DEFLATED
        zi.external_attr = 0o644 << 16
        new_entries.append((zi, open(path, "rb").read()))
with zipfile.ZipFile(new, "w", zipfile.ZIP_DEFLATED) as zout:
    for info, data in kept:
        zout.writestr(info, data)
    for info, data in new_entries:
        zout.writestr(info, data)
print(f"kept {len(kept)} entries, replaced with {len(new_entries)} fresh files")
PYEOF
echo "rebuilt jar: $(du -h "$WORK/new.jar" | cut -f1) bytes: $(stat -c %s "$WORK/new.jar")"
cp "$WORK/new.jar" "$OUT_JAR"
ls -la "$OUT_JAR"

echo "=== smoke check ==="
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR" com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt >/dev/null \
  || { echo "SMOKE FAIL: AixfyCompilerKt class not found in rebuilt jar"; exit 1; }
echo "AixfyCompilerKt class OK"
# The non-ASCII entry the `jar` tool used to mangle must survive.
python3 - "$OUT_JAR" <<'PYEOF'
import sys, zipfile
names = zipfile.ZipFile(sys.argv[1]).namelist()
assert "javaslang/λ.class" in names, "SMOKE FAIL: javaslang/λ.class lost in rebuild"
print("javaslang/λ.class OK")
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
