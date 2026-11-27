#!/bin/bash
# Manual rebuild of aixfy-processor.jar without Gradle (Gradle daemon TCP is
# blocked by the sandbox runtime). Mirrors aixfy-annotation-processor/build.gradle:
#   kotlinc (jvmTarget 1.8, serialization plugin) -> shadow uber jar -> ProGuard 7.4.2
#
# Paths: the repo root is derived from this script's location, and the home
# directory (Gradle cache, JDKs) defaults to $HOME and can be overridden
# with AIXFY_HOME_DIR. No absolute /home/hatch paths are hardcoded.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOME_DIR="${AIXFY_HOME_DIR:-$HOME}"
# Respect a JAVA_HOME the caller already set; otherwise fall back to the
# sandbox JDK when it exists (the hardcoded path is sandbox-only and
# does not exist on a normal dev machine).
if [ -z "${JAVA_HOME:-}" ] || [ ! -x "$JAVA_HOME/bin/java" ]; then
  if [ -x "$HOME_DIR/workspace/tools/jdk-17/bin/java" ]; then
    export JAVA_HOME="$HOME_DIR/workspace/tools/jdk-17"
  else
    echo "Error: no usable JDK found (set JAVA_HOME to a JDK 17+)." >&2
    exit 1
  fi
fi
export PATH="$JAVA_HOME/bin:$PATH"
unset JDK_JAVA_OPTIONS

PROJ="$REPO_ROOT/aixfy-annotation-processor"
M2="$HOME_DIR/.gradle/caches/modules-2/files-2.1"
MVN="$HOME_DIR/workspace/maven-cache/maven2"
# Older second maven-cache layout (holds kotlinx-metadata-jvm 0.6.0,
# needed on ProGuard's own classpath — see KMETADATA06 below).
MVN2="$HOME_DIR/workspace/maven-cache/m2"
WORK="$HOME_DIR/workspace/aixfy-rebuild-work/processor"
rm -rf "$WORK"; mkdir -p "$WORK/classes" "$WORK/uber"

# Jar security (docs/jar-security.md §2): the HMAC key material is
# injected at build time as a generated source file; the build fails
# loudly when the keys are missing, and the generated file is
# gitignored (never committed). Regenerate every run so a stale
# secret can never survive a key change.
source "$REPO_ROOT/scripts/jar-security-keys.sh"
jarsec_check_keys
rm -f "$PROJ/src/main/kotlin/com/riaddeveloper/aixfy/annotationprocessor/TokenSecret.kt"
jarsec_generate_token_secret com.riaddeveloper.aixfy.annotationprocessor \
  "$PROJ/src/main/kotlin/com/riaddeveloper/aixfy/annotationprocessor/TokenSecret.kt"

# Deterministic jar lookup: the Gradle cache can hold the same jar under
# several hash dirs, and `head -1` on find output picked whichever the
# filesystem returned first. Pick the newest by mtime (ties broken by
# path), and say so when there was more than one candidate.
find_jar() {
  local matches count picked
  matches=$( { find "$M2" "$MVN" "$MVN2" -name "$1" 2>/dev/null | grep -v sources | sort; } )
  count=$(printf '%s' "$matches" | grep -c . || true)
  if [ "$count" -eq 0 ]; then
    echo ""
    return 0
  fi
  if [ "$count" -gt 1 ]; then
    echo "find_jar: $count copies of $1 in cache; using newest by mtime" >&2
  fi
  # Newest by mtime with plain -nt (POSIX): GNU stat -c does not exist
  # on macOS, and the sort pipeline also breaks on spaces in paths.
  picked=""
  while IFS= read -r f; do
    if [ -z "$picked" ] || [ "$f" -nt "$picked" ]; then picked="$f"; fi
  done < <(printf '%s\n' "$matches")
  echo "$picked"
}
KOTLINC=$(find_jar "kotlin-compiler-embeddable-2.4.21.jar")
SER_PLUGIN=$(find_jar "kotlin-serialization-compiler-plugin-embeddable-2.4.21.jar")
STDLIB=$(find_jar "kotlin-stdlib-2.4.21.jar")
STDLIB7=$(find_jar "kotlin-stdlib-jdk7-2.4.21.jar")
STDLIB8=$(find_jar "kotlin-stdlib-jdk8-2.4.21.jar")
ANNOT=$(find_jar "annotations-13.0.jar")
COMMONMARK=$(find_jar "commonmark-0.19.0.jar")
AUTOLINK_EXT=$(find_jar "commonmark-ext-autolink-0.19.0.jar")
TASKLIST_EXT=$(find_jar "commonmark-ext-task-list-items-0.19.0.jar")
AUTOLINK=$(find_jar "autolink-0.10.0.jar")
KAML=$(find_jar "kaml-jvm-0.47.0.jar")
SER_CORE=$(find_jar "kotlinx-serialization-core-jvm-1.4.0.jar")
# K05 fix: kotlinx-metadata-jvm 0.9.0 (pinned) reads @Options off a
# getter-only Kotlin property/function's return type from the compiled
# class's kotlin.Metadata. Verified SHA1 123e86fd82d3a49afd0a41df1288a40c969f11b2.
KMETADATA=$(find_jar "kotlinx-metadata-jvm-0.9.0.jar")
# ProGuard's OWN classpath (below) must use kotlinx-metadata-jvm
# 0.6.0, NOT 0.9.0: proguard-core 9.1.1 declares 0.6.0 and calls
# KotlinClassMetadata.getAnnotationData(), which 0.9.0 REMOVED — with
# 0.9.0 on ProGuard's -cp the run dies with NoSuchMethodError. Two
# different versions for two different jobs: 0.9.0 is bundled INTO
# the processor (its readLenient() reads Kotlin 2.4 metadata, which
# 0.6.0 refuses); 0.6.0 only ever runs ProGuard's own Kotlin
# metadata reader, where its strict read returning null for 2.4
# metadata is the same "no Kotlin info" state the pre-K05 builds
# already shipped.
KMETADATA06=$(find_jar "kotlinx-metadata-jvm-0.6.0.jar")
SNAKE=$(find_jar "snakeyaml-engine-2.3.jar")
AUTOSVC_ANN=$(find_jar "auto-service-annotations-1.0.1.jar")
TROVE=$(find_jar "trove4j-1.0.20200330.jar")
SCRIPT_RT=$(find_jar "kotlin-script-runtime-2.4.21.jar")
DAEMON=$(find_jar "kotlin-daemon-embeddable-2.4.21.jar")
COROUTINES=$(find_jar "kotlinx-coroutines-core-jvm-1.8.0.jar")
SHADED_JSON="$PROJ/libs/shaded-json.jar"
ANDROID_RT="$REPO_ROOT/runtime/AndroidRuntime.jar"
PROGUARD=$(find_jar "proguard-base-7.4.2.jar")
PROGUARD_CORE=$(find_jar "proguard-core-9.1.1.jar")
PG_STDLIB8=$(find_jar "kotlin-stdlib-jdk8-1.7.20.jar")
PG_GSON=$(find_jar "gson-2.9.0.jar")
PG_LOG4J_API=$(find_jar "log4j-api-2.19.0.jar")
PG_LOG4J_CORE=$(find_jar "log4j-core-2.19.0.jar")
PG_JSON=$(find_jar "json-20220924.jar")

for j in "$KOTLINC" "$SER_PLUGIN" "$STDLIB" "$STDLIB7" "$STDLIB8" "$ANNOT" "$COMMONMARK" "$AUTOLINK_EXT" "$TASKLIST_EXT" "$AUTOLINK" "$KAML" "$SER_CORE" "$KMETADATA" "$KMETADATA06" "$SNAKE" "$AUTOSVC_ANN" "$SHADED_JSON" "$ANDROID_RT" "$PROGUARD" "$PROGUARD_CORE" "$PG_STDLIB8" "$PG_GSON" "$PG_LOG4J_API" "$PG_LOG4J_CORE" "$PG_JSON" "$TROVE" "$SCRIPT_RT" "$DAEMON" "$COROUTINES"; do
  [ -f "$j" ] || { echo "MISSING: $j"; exit 1; }
done
echo "all jars found"

CP="$STDLIB:$STDLIB7:$STDLIB8:$ANNOT:$COMMONMARK:$AUTOLINK_EXT:$TASKLIST_EXT:$AUTOLINK:$KAML:$SER_CORE:$KMETADATA:$SNAKE:$AUTOSVC_ANN:$SHADED_JSON:$ANDROID_RT"

echo "=== compiling ==="
# shellcheck disable=SC2046
java -cp "$KOTLINC:$STDLIB:$TROVE:$SCRIPT_RT:$ANNOT:$DAEMON:$COROUTINES" org.jetbrains.kotlin.cli.jvm.K2JVMCompiler \
  -cp "$CP" -d "$WORK/classes" -jvm-target 1.8 \
  -Xplugin="$SER_PLUGIN" \
  $(find "$PROJ/src/main/kotlin" -name '*.kt' | sort)
echo "compile OK: $(find "$WORK/classes" -name '*.class' | wc -l) classes"

echo "=== shadow uber jar ==="
cd "$WORK/uber"
for j in "$STDLIB" "$STDLIB7" "$STDLIB8" "$ANNOT" "$COMMONMARK" "$AUTOLINK_EXT" "$TASKLIST_EXT" "$AUTOLINK" "$KAML" "$SER_CORE" "$KMETADATA" "$SNAKE" "$SHADED_JSON"; do
  unzip -o -q "$j"
done
cp -r "$WORK/classes/"* .
# C-P2-1: the resources copy used to be `|| true` — a missing
# resources dir (or a failed copy) silently shipped a processor jar
# with no service registration. The service file must exist.
SVC_FILE="$PROJ/src/main/resources/META-INF/services/javax.annotation.processing.Processor"
[ -f "$SVC_FILE" ] || { echo "MISSING: $SVC_FILE (processor service registration)"; exit 1; }
cp -r "$PROJ/src/main/resources/"* .
# merge META-INF/services (append, dedupe) - only the processor service exists, keep as is
rm -f META-INF/*.SF META-INF/*.DSA META-INF/*.RSA
find . -name "LICENSE*" -o -name "NOTICE*" -o -name "about.html" -o -name "readme.txt" | xargs -r rm -f
rm -rf META-INF/maven META-INF/licenses
# The shipped jar carries no root module-info.class: asm and other deps
# ship root module-info files that shadow drops, and the `jar` tool
# would otherwise synthesize a module descriptor for the whole jar.
# Drop any that the unzipped deps brought in, like the relocator
# script does.
rm -f module-info.class
# Pack with Python zipfile, NOT `jar cf`: the `jar` tool synthesizes a
# module-info.class for the whole jar and mangles non-ASCII entry
# names, so the jar it produces is not what shadow would build.
python3 - "$WORK/uber" "$WORK/uber.jar" <<'PYEOF'
import os, sys, zipfile
src, dst = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(dst, "w", zipfile.ZIP_DEFLATED) as z:
    for root, dirs, files in os.walk(src):
        dirs.sort()
        for f in sorted(files):
            path = os.path.join(root, f)
            arc = os.path.relpath(path, src).replace(os.sep, "/")
            zi = zipfile.ZipInfo(arc, date_time=(1980, 1, 1, 0, 0, 0))
            zi.compress_type = zipfile.ZIP_DEFLATED
            zi.external_attr = 0o644 << 16
            z.writestr(zi, open(path, "rb").read())
PYEOF
echo "uber jar: $(du -h "$WORK/uber.jar" | cut -f1)"

echo "=== proguard ==="
# .kotlin_module files are excluded from ProGuard's input: they are
# only for the Kotlin compiler's incremental compilation, useless in
# a shipped processor jar — and ProGuard's KotlinModuleReader parses
# them with kotlinx-metadata 0.9.0 (max metadata 2.1.0), which
# refuses the Kotlin 2.4.0 module files the stdlib ships
# ("Provided Metadata instance has version 2.4.0, while maximum
# supported version is 2.1.0"). Excluding them is the fix; the class
# files' own @Metadata annotations are still read (leniently) by
# ProGuard's KotlinMetadataInitializer.
cat > "$WORK/proguard.conf" <<EOF
-injars $WORK/uber.jar(!META-INF/*.kotlin_module)
-outjars $WORK/obfuscated.jar
-libraryjars $JAVA_HOME/jmods(!**.jar;!module-info.class)
-include $PROJ/proguard-rules.pro
EOF
# ProGuard 7.4.2 reads Kotlin @Metadata annotations through its
# KotlinMetadataInitializer, which loads kotlinx-metadata AND
# kotlin-stdlib classes on ProGuard's own classpath (NOT from the
# -injars uber jar). Without them it dies with NoClassDefFoundError
# while reading the input — so both jars ride on the -cp. NOTE the
# version: KMETADATA06 (0.6.0, proguard-core's declared dependency),
# NOT KMETADATA (0.9.0) — see the KMETADATA06 note above.
java -cp "$PROGUARD:$PROGUARD_CORE:$PG_STDLIB8:$PG_GSON:$PG_LOG4J_API:$PG_LOG4J_CORE:$PG_JSON:$KMETADATA06:$STDLIB" proguard.ProGuard @"$WORK/proguard.conf"
echo "obfuscated jar: $(du -h "$WORK/obfuscated.jar" | cut -f1) bytes: $(wc -c < "$WORK/obfuscated.jar" | tr -d ' ')"
cp "$WORK/obfuscated.jar" "$REPO_ROOT/tools/aixfy-processor.jar"
ls -la "$REPO_ROOT/tools/aixfy-processor.jar"

echo "=== signing ==="
# Shade first, sign last (docs/jar-security.md: jarsigner is
# provenance, not enforcement — the Go-side manifest check is).
# Fails loudly when the TSA is unreachable: never ship unsigned.
jarsec_sign_jar "$REPO_ROOT/tools/aixfy-processor.jar"

echo "=== smoke check ==="
OUT_JAR="$REPO_ROOT/tools/aixfy-processor.jar"
# javac discovers the processor through this services file; a rebuild
# that lost it would silently produce no components.json.
unzip -p "$OUT_JAR" META-INF/services/javax.annotation.processing.Processor | grep -q AixfyProcessor \
  || { echo "SMOKE FAIL: META-INF/services/javax.annotation.processing.Processor missing or does not name AixfyProcessor"; exit 1; }
echo "services file OK: $(unzip -p "$OUT_JAR" META-INF/services/javax.annotation.processing.Processor)"
# The entry point class must survive ProGuard unobfuscated (kept by
# proguard-rules.pro); if it is gone, every build breaks.
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR" com.riaddeveloper.aixfy.annotationprocessor.AixfyProcessor >/dev/null \
  || { echo "SMOKE FAIL: AixfyProcessor class not found in rebuilt jar"; exit 1; }
echo "AixfyProcessor class OK"
# The shipped jar carries no root module-info.class (the `jar` tool
# used to synthesize one); assert the layout explicitly, as the
# relocator script does.
python3 - "$OUT_JAR" <<'PYEOF'
import sys, zipfile
names = zipfile.ZipFile(sys.argv[1]).namelist()
assert "module-info.class" not in names, "SMOKE FAIL: spurious root module-info.class"
print("module-info layout OK")
PYEOF
# The bundled DesignerComponent default must be MIT's 14, not 7.
# (The only int-valued defaults in this annotation are version = 1
# and androidMinSdk = 14, so an Integer 14 constant is the check.)
"$JAVA_HOME/bin/javap" -v -cp "$OUT_JAR" com.google.appinventor.components.annotations.DesignerComponent \
  | grep -Eq "^ +#[0-9]+ = Integer +14$" \
  || { echo "SMOKE FAIL: DesignerComponent androidMinSdk default is not 14"; exit 1; }
echo "DesignerComponent androidMinSdk default 14 OK"
# jarsigner provenance: the shipped jar must carry a valid signature.
jarsec_verify_jar "$OUT_JAR"
# No-token refusal: the processor must fail loudly without a token
# (init runs even with no annotated elements, so a trivial source
# is enough to exercise the gate).
SMOKE_PROC="$WORK/no-token"
mkdir -p "$SMOKE_PROC"
printf 'public class Empty { }\n' > "$SMOKE_PROC/Empty.java"
if "$JAVA_HOME/bin/javac" -cp "$OUT_JAR" \
    -processor com.riaddeveloper.aixfy.annotationprocessor.AixfyProcessor \
    -proc:only -d "$SMOKE_PROC" "$SMOKE_PROC/Empty.java" > "$WORK/no-token.log" 2>&1; then
  echo "SMOKE FAIL: processor ran without a token (expected refusal)"
  exit 1
fi
grep -q "refusing to run" "$WORK/no-token.log" \
  || { echo "SMOKE FAIL: processor failure did not name the token refusal"; cat "$WORK/no-token.log"; exit 1; }
echo "no-token refusal OK"
echo "smoke check passed"
