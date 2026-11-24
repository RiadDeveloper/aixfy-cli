#!/bin/bash
# Manual rebuild of aixfy-desugar.jar without Gradle (Gradle daemon TCP is
# blocked by the sandbox runtime). Mirrors aixfy-desugar-core/build.gradle:
#   kotlinc (jvmTarget 1.8) -> shadow uber jar -> ProGuard 7.4.2
#   (dontwarn/dontnote, repackageclasses to ...desugarcore.internal,
#    keep the DesugarKt main entrypoint)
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

PROJ="$REPO_ROOT/aixfy-desugar-core"
M2="$HOME_DIR/.gradle/caches/modules-2/files-2.1"
MVN="$HOME_DIR/workspace/maven-cache/maven2"
WORK="$HOME_DIR/workspace/aixfy-rebuild-work/desugar"
rm -rf "$WORK"; mkdir -p "$WORK/classes" "$WORK/uber"

# Jar security (docs/jar-security.md §2): the HMAC key material is
# injected at build time as a generated source file; the build fails
# loudly when the keys are missing, and the generated file is
# gitignored (never committed). Regenerate every run so a stale
# secret can never survive a key change.
source "$REPO_ROOT/scripts/jar-security-keys.sh"
jarsec_check_keys
rm -f "$PROJ/src/main/kotlin/com/riaddeveloper/aixfy/desugarcore/TokenSecret.kt"
jarsec_generate_token_secret com.riaddeveloper.aixfy.desugarcore \
  "$PROJ/src/main/kotlin/com/riaddeveloper/aixfy/desugarcore/TokenSecret.kt"

# Deterministic jar lookup: the Gradle cache can hold the same jar under
# several hash dirs; pick the newest by mtime (ties broken by path),
# and say so when there was more than one candidate.
find_jar() {
  local matches count picked
  matches=$( { find "$M2" "$MVN" -name "$1" 2>/dev/null | grep -v sources | sort; } )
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
STDLIB=$(find_jar "kotlin-stdlib-2.4.21.jar")
STDLIB7=$(find_jar "kotlin-stdlib-jdk7-2.4.21.jar")
STDLIB8=$(find_jar "kotlin-stdlib-jdk8-2.4.21.jar")
ANNOT=$(find_jar "annotations-13.0.jar")
# ASM 9.11.1 (Batch B2): ASM < 9.11 carries CVE-2026-110263 /
# CVE-2026-110258. 9.11.1 is in neither the Gradle cache nor the
# local Maven cache here, so download it from Maven Central when
# missing — same pattern as scripts/rebuild-jetifier-jar.sh:
# the published .sha1 is the verification, into the standard
# Maven layout so the next run finds it via find_jar.
ensure_asm() {
  local art="$1" dest="$MVN/org/ow2/asm/$art/9.11.1/$art-9.11.1.jar"
  [ -f "$dest" ] && return 0
  echo "downloading org.ow2.asm:$art:9.11.1 from Maven Central ..."
  mkdir -p "$(dirname "$dest")"
  # Download to a temp file and verify BEFORE moving into place: curl
  # without -f writes an error page to $dest on a 404/network failure,
  # and the `[ -f $dest ]` fast path above would then trust the corrupt
  # file forever (a failed verify must never poison the persistent cache).
  local tmp="$dest.tmp.$$"
  rm -f "$tmp"
  curl -fsSL --max-time 60 -o "$tmp" \
    "https://repo1.maven.org/maven2/org/ow2/asm/$art/9.11.1/$art-9.11.1.jar" \
    || { echo "download failed for org.ow2.asm:$art:9.11.1"; rm -f "$tmp"; exit 1; }
  local expect
  expect=$(curl -fsSL --max-time 60 \
    "https://repo1.maven.org/maven2/org/ow2/asm/$art/9.11.1/$art-9.11.1.jar.sha1")
  sha1sum_cmd=sha1sum; command -v sha1sum >/dev/null 2>&1 || sha1sum_cmd="shasum -a 1"
  if ! echo "$expect  $tmp" | $sha1sum_cmd -c -; then
    echo "SHA-1 mismatch for org.ow2.asm:$art:9.11.1 — removing the corrupt download"
    rm -f "$tmp"
    exit 1
  fi
  mv "$tmp" "$dest"
}
for art in asm asm-commons asm-tree; do ensure_asm "$art"; done
ASM=$(find_jar "asm-9.11.1.jar")
ASM_COMMONS=$(find_jar "asm-commons-9.11.1.jar")
ASM_TREE=$(find_jar "asm-tree-9.11.1.jar")
GUAVA=$(find_jar "guava-33.2.1-jre.jar")
TROVE=$(find_jar "trove4j-1.0.20200330.jar")
SCRIPT_RT=$(find_jar "kotlin-script-runtime-2.4.21.jar")
DAEMON=$(find_jar "kotlin-daemon-embeddable-2.4.21.jar")
COROUTINES=$(find_jar "kotlinx-coroutines-core-jvm-1.8.0.jar")
PROGUARD=$(find_jar "proguard-base-7.4.2.jar")
PROGUARD_CORE=$(find_jar "proguard-core-9.1.1.jar")
PG_STDLIB8=$(find_jar "kotlin-stdlib-jdk8-1.7.20.jar")
PG_GSON=$(find_jar "gson-2.9.0.jar")
PG_LOG4J_API=$(find_jar "log4j-api-2.19.0.jar")
PG_LOG4J_CORE=$(find_jar "log4j-core-2.19.0.jar")
PG_JSON=$(find_jar "json-20220924.jar")

for j in "$KOTLINC" "$STDLIB" "$STDLIB7" "$STDLIB8" "$ANNOT" "$ASM" "$ASM_COMMONS" "$ASM_TREE" "$GUAVA" "$PROGUARD" "$PROGUARD_CORE" "$PG_STDLIB8" "$PG_GSON" "$PG_LOG4J_API" "$PG_LOG4J_CORE" "$PG_JSON" "$TROVE" "$SCRIPT_RT" "$DAEMON" "$COROUTINES"; do
  [ -f "$j" ] || { echo "MISSING: $j"; exit 1; }
done
echo "all jars found"

CP="$STDLIB:$STDLIB7:$STDLIB8:$ANNOT:$ASM:$ASM_COMMONS:$ASM_TREE:$GUAVA"

echo "=== compiling ==="
# shellcheck disable=SC2046
java -cp "$KOTLINC:$STDLIB:$TROVE:$SCRIPT_RT:$ANNOT:$DAEMON:$COROUTINES" org.jetbrains.kotlin.cli.jvm.K2JVMCompiler \
  -cp "$CP" -d "$WORK/classes" -jvm-target 1.8 -module-name aixfy-desugar \
  $(find "$PROJ/src/main/kotlin" -name '*.kt' | sort)
echo "compile OK: $(find "$WORK/classes" -name '*.class' | wc -l) classes"

echo "=== shadow uber jar ==="
cd "$WORK/uber"
for j in "$STDLIB" "$STDLIB7" "$STDLIB8" "$ANNOT" "$ASM" "$ASM_COMMONS" "$ASM_TREE" "$GUAVA"; do
  unzip -o -q "$j"
done
cp -r "$WORK/classes/"* .
cp -r "$PROJ/src/main/resources/"* . 2>/dev/null || true
rm -f META-INF/*.SF META-INF/*.DSA META-INF/*.RSA
find . -name "LICENSE*" -o -name "NOTICE*" -o -name "about.html" -o -name "readme.txt" | xargs -r rm -f
rm -rf META-INF/maven META-INF/licenses
mkdir -p META-INF
printf 'Manifest-Version: 1.0\nMain-Class: com.riaddeveloper.aixfy.desugarcore.DesugarKt\n' > META-INF/MANIFEST.MF
# Pack with Python zipfile, NOT `jar cfm`: the `jar` tool synthesizes a
# module-info.class for the whole jar and mangles non-ASCII entry
# names, so the uber jar it produces is not what shadow would build.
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
cat > "$WORK/proguard.conf" <<EOF
-injars $WORK/uber.jar
-outjars $WORK/obfuscated.jar
-libraryjars $JAVA_HOME/jmods(!**.jar;!module-info.class)
-dontwarn
-dontnote
-repackageclasses 'com.riaddeveloper.aixfy.desugarcore.internal'
-keep public class com.riaddeveloper.aixfy.desugarcore.DesugarKt { public static void main(java.lang.String[]); }
EOF
java -cp "$PROGUARD:$PROGUARD_CORE:$PG_STDLIB8:$PG_GSON:$PG_LOG4J_API:$PG_LOG4J_CORE:$PG_JSON" proguard.ProGuard @"$WORK/proguard.conf"
echo "obfuscated jar: $(du -h "$WORK/obfuscated.jar" | cut -f1) bytes: $(wc -c < "$WORK/obfuscated.jar" | tr -d ' ')"
cp "$WORK/obfuscated.jar" "$REPO_ROOT/tools/aixfy-desugar.jar"
ls -la "$REPO_ROOT/tools/aixfy-desugar.jar"

echo "=== signing ==="
# Shade first, sign last (docs/jar-security.md: jarsigner is
# provenance, not enforcement — the Go-side manifest check is).
# Fails loudly when the TSA is unreachable: never ship unsigned.
jarsec_sign_jar "$REPO_ROOT/tools/aixfy-desugar.jar"

echo "=== smoke check ==="
OUT_JAR="$REPO_ROOT/tools/aixfy-desugar.jar"
# The entry point must survive ProGuard (kept by the rules above).
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR" com.riaddeveloper.aixfy.desugarcore.DesugarKt >/dev/null \
  || { echo "SMOKE FAIL: DesugarKt class not found in rebuilt jar"; exit 1; }
echo "DesugarKt class OK"
# jarsigner provenance: the shipped jar must carry a valid signature.
jarsec_verify_jar "$OUT_JAR"
# A trivial desugar run must work end to end. The jar refuses to
# run without a per-spawn token, so mint one for the smoke run and
# pass it on FD 3 (the Linux channel the Go tool uses).
SMOKE_TOKEN="$(jarsec_mint_token desugar)"
SMOKE_DIR="$WORK/smoke"
mkdir -p "$SMOKE_DIR"
printf 'public class Smoke { public static void main(String[] a) { System.out.println("smoke"); } }\n' > "$SMOKE_DIR/Smoke.java"
"$JAVA_HOME/bin/javac" -d "$SMOKE_DIR" "$SMOKE_DIR/Smoke.java"
(cd "$SMOKE_DIR" && "$JAVA_HOME/bin/jar" cf in.jar Smoke.class)
java -cp "$OUT_JAR" com.riaddeveloper.aixfy.desugarcore.DesugarKt \
  --input "$SMOKE_DIR/in.jar" --output "$SMOKE_DIR/out.jar" \
  --bootclasspath_entry "$JAVA_HOME/jmods/java.base.jmod" --min_sdk_version 19 >/dev/null 3<<<"$SMOKE_TOKEN" \
  || { echo "SMOKE FAIL: desugar run failed"; exit 1; }
java -cp "$SMOKE_DIR/out.jar" Smoke | grep -q smoke \
  || { echo "SMOKE FAIL: desugared Smoke class did not run"; exit 1; }
# No-token refusal: the same run without a token must fail loudly.
if java -cp "$OUT_JAR" com.riaddeveloper.aixfy.desugarcore.DesugarKt \
    --input "$SMOKE_DIR/in.jar" --output "$SMOKE_DIR/out2.jar" \
    --bootclasspath_entry "$JAVA_HOME/jmods/java.base.jmod" --min_sdk_version 19 > "$WORK/no-token.log" 2>&1; then
  echo "SMOKE FAIL: desugar ran without a token (expected refusal)"
  exit 1
fi
grep -q "refusing to run" "$WORK/no-token.log" \
  || { echo "SMOKE FAIL: desugar failure did not name the token refusal"; cat "$WORK/no-token.log"; exit 1; }
echo "no-token refusal OK"
echo "smoke check passed"
