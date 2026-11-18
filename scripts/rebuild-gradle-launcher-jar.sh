#!/bin/bash
# Manual rebuild of the Gradle launcher jar (lib/tools/aixfy-gradle-9.9.1.jar)
# without Gradle (Gradle daemon TCP is blocked by the sandbox runtime).
# Mirrors aixfy-gradle-package/build.gradle.kts (kotlinc, jvmToolchain 11,
# shadowJar of gradle-tooling-api + slf4j-simple + stdlib, embedding the
# gradle-9.9.1-bin.zip resource).
#
# Method: surgical replacement. The shipped jar is a 134 MB shadow jar
# whose dependency merges come from the Gradle shadow plugin, and the
# exact slf4j-api 1.7.36 jar it was built against is not available
# locally — re-merging by hand risks silently dropping a service file
# or shading a different slf4j. So the script compiles the (single)
# launcher source, then replaces ONLY this module's own classes +
# .kotlin_module inside a copy of the shipped jar. Every other entry —
# including the embedded Gradle distribution — is byte-identical to
# the shipped jar.
#
# The replacement is done with Python's zipfile, NOT the `jar` tool:
# `jar xf`/`jar cfm` mangle non-ASCII entry names and synthesize a
# module-info.class the shipped jar does not have.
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

PROJ="$REPO_ROOT/aixfy-gradle-package"
M2="$HOME_DIR/.gradle/caches/modules-2/files-2.1"
WORK="$HOME_DIR/workspace/aixfy-rebuild-work/gradle-launcher"
rm -rf "$WORK"; mkdir -p "$WORK/classes"

# Deterministic jar lookup: newest by mtime wins, ties broken by path.
find_jar() {
  local matches count picked
  matches=$(find "$M2" -name "$1" 2>/dev/null | grep -v sources | sort)
  count=$(printf '%s' "$matches" | grep -c . || true)
  if [ "$count" -eq 0 ]; then
    echo ""
    return 0
  fi
  if [ "$count" -gt 1 ]; then
    echo "find_jar: $count copies of $1 in cache; using newest by mtime" >&2
  fi
  picked=$(printf '%s\n' "$matches" | while read -r f; do stat -c '%Y %n' "$f"; done | sort -rn -k1,1 -k2 | head -1 | cut -d' ' -f2-)
  echo "$picked"
}
KOTLINC=$(find_jar "kotlin-compiler-embeddable-1.9.24.jar")
STDLIB=$(find_jar "kotlin-stdlib-1.9.24.jar")
TOOLING_API=$(find_jar "gradle-tooling-api-9.9.1.jar")
SLF4J_SIMPLE=$(find_jar "slf4j-simple-1.7.36.jar")
TROVE=$(find_jar "trove4j-1.0.20200330.jar")
ANNOT=$(find_jar "annotations-13.0.jar")
SCRIPT_RT=$(find_jar "kotlin-script-runtime-1.9.24.jar")

for j in "$KOTLINC" "$STDLIB" "$TOOLING_API" "$SLF4J_SIMPLE" "$TROVE" "$ANNOT" "$SCRIPT_RT"; do
  [ -f "$j" ] || { echo "MISSING: $j"; exit 1; }
done
echo "all jars found"

CP="$TOOLING_API:$SLF4J_SIMPLE:$STDLIB"

echo "=== compiling ==="
# shellcheck disable=SC2046
java -cp "$KOTLINC:$STDLIB:$TROVE:$SCRIPT_RT:$ANNOT" org.jetbrains.kotlin.cli.jvm.K2JVMCompiler \
  -cp "$CP" -d "$WORK/classes" -jvm-target 11 -module-name aixfy-gradle-package \
  $(find "$PROJ/src/main/kotlin" -name '*.kt' | sort)
echo "compile OK: $(find "$WORK/classes" -name '*.class' | wc -l) classes"

OUT_JAR="$REPO_ROOT/lib/tools/aixfy-gradle-9.9.1.jar"
[ -f "$OUT_JAR" ] || { echo "MISSING shipped jar to patch: $OUT_JAR"; exit 1; }
cp "$OUT_JAR" "$WORK/orig.jar"

echo "=== replacing module classes in shipped jar ==="
python3 - "$WORK/orig.jar" "$WORK/new.jar" "$WORK/classes" <<'PYEOF'
import os, sys, zipfile
orig, new, classes_dir = sys.argv[1], sys.argv[2], sys.argv[3]
PKG = "com/riaddeveloper/aixfy/gradlepackage/"
MODULE = "META-INF/aixfy-gradle-package.kotlin_module"
with zipfile.ZipFile(orig) as zin:
    # Keep the package directory entry itself: startswith(PKG) also
    # matches "com/riaddeveloper/aixfy/gradlepackage/", and dropping it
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
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR" com.riaddeveloper.aixfy.gradlepackage.MainKt >/dev/null \
  || { echo "SMOKE FAIL: MainKt class not found in rebuilt jar"; exit 1; }
echo "MainKt class OK"
# The embedded distribution must still be there, and the new
# listEmbeddedGradleDistributions function must be in the class.
# (List to a file first: `unzip -l | grep -q` on a 3,700-entry jar
# lets grep exit early, unzip dies with SIGPIPE, and pipefail turns
# that into a failure even though the entry is there.)
unzip -l "$OUT_JAR" > "$WORK/jar-list.txt"
grep -q "gradle-9.9.1-bin.zip" "$WORK/jar-list.txt" \
  || { echo "SMOKE FAIL: embedded gradle-9.9.1-bin.zip lost"; exit 1; }
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR" com.riaddeveloper.aixfy.gradlepackage.MainKt | grep -q "listEmbeddedGradleDistributions" \
  || { echo "SMOKE FAIL: listEmbeddedGradleDistributions not in rebuilt MainKt"; exit 1; }
echo "embedded distribution + new function OK"
# An unknown flag must now fail fast (before any extraction happens).
# (Capture to a file first: the JVM exits 1 by design, and with
# pipefail a `java ... | grep -q` pipeline reports that 1 even when
# grep matched.)
java -jar "$OUT_JAR" -p "$WORK/smoke-proj" --bogus-flag printDependencyPaths > "$WORK/unknown-flag.log" 2>&1 || true
if grep -q "unknown flag" "$WORK/unknown-flag.log"; then
  echo "unknown-flag failure OK"
else
  echo "SMOKE FAIL: unknown flag did not fail fast"; cat "$WORK/unknown-flag.log"; exit 1
fi
# A missing distribution must name the embedded one(s) in the error.
# (The project dir must exist: main() checks it before extracting.)
mkdir -p "$WORK/smoke-proj"
java -jar "$OUT_JAR" -p "$WORK/smoke-proj" -v 9.9.9 printDependencyPaths > "$WORK/missing-dist.log" 2>&1 || true
if grep -q "gradle-9.9.1-bin.zip" "$WORK/missing-dist.log"; then
  echo "missing-resource error lists embedded distributions OK"
else
  echo "SMOKE FAIL: missing-resource error does not list embedded distributions"; cat "$WORK/missing-dist.log"; exit 1
fi
echo "smoke check passed"
