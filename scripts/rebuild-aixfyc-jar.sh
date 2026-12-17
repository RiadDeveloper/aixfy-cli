#!/bin/bash
# Manual rebuild of the AixfyC driver jar (compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar)
# without Gradle (Gradle daemon TCP is blocked by the sandbox runtime).
# Mirrors aixfy-kotlin-compiler/build.gradle.kts (kotlinc, jvmTarget 11
# — the shipped jar's classes are major version 55).
#
# SPLIT LAYOUT (2026-12-16): the driver jar holds ONLY our ~17
# classes, obfuscated with ProGuard 7.4.2 and signed with jarsigner
# (docs/jar-security.md §3). The JetBrains engine jars ship UNSIGNED,
# byte-identical to upstream, in compilers/kotlin-compiler/engine/ —
# signing the old 70 MB fat jar made the JVM verify a SHA-256 digest
# on every one of 31k class loads and roughly doubled cold class
# loading, and the design never re-signs a third-party engine: the
# Go side hash-verifies every engine jar against the signed tools
# manifest before spawning (LibService.AixfycClasspath). The engine
# classpath order is the old shadow-merge order (first wins on
# duplicates): compiler-embeddable, kapt-embeddable, stdlib,
# reflect, daemon-embeddable, script-runtime, coroutines, trove4j,
# annotations. META-INF/services need no merging anymore: each
# engine jar carries its own (kapt's CompilerPluginRegistrar /
# CommandLineProcessor services live in the kapt jar).
#
# The driver jar is assembled with Python's zipfile, NOT the `jar`
# tool (same non-ASCII/module-info lessons as before).
#
# Paths: the repo root is derived from this script's location, and the home
# directory (Gradle cache, JDKs) defaults to $HOME and can be overridden
# with AIXFY_HOME_DIR. No absolute /home/hatch paths are hardcoded.
set -euo pipefail

# Shared JDK bootstrap (repo root, sandbox JDK fallback): scripts/common.sh.
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

PROJ="$REPO_ROOT/aixfy-kotlin-compiler"
M2="$HOME_DIR/.gradle/caches/modules-2/files-2.1"
MVN="$HOME_DIR/workspace/maven-cache/maven2"
WORK="$HOME_DIR/workspace/aixfy-rebuild-work/aixfyc"
rm -rf "$WORK"; mkdir -p "$WORK/classes"

# Jar security (docs/jar-security.md §2): the HMAC key material is
# injected at build time as a generated source file; the build fails
# loudly when the keys are missing, and the generated file is
# gitignored (never committed). Regenerate every run so a stale
# secret can never survive a key change.
source "$REPO_ROOT/scripts/jar-security-keys.sh"
jarsec_check_keys
rm -f "$PROJ/src/main/kotlin/com/riaddeveloper/aixfy/kotlincompiler/TokenSecret.kt"
jarsec_generate_token_secret com.riaddeveloper.aixfy.kotlincompiler \
  "$PROJ/src/main/kotlin/com/riaddeveloper/aixfy/kotlincompiler/TokenSecret.kt"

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
  # Newest by mtime with plain -nt (POSIX): GNU stat -c does not exist
  # on macOS, and the sort pipeline also breaks on spaces in paths.
  picked=""
  while IFS= read -r f; do
    if [ -z "$picked" ] || [ "$f" -nt "$picked" ]; then picked="$f"; fi
  done < <(printf '%s\n' "$matches")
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
PROGUARD=$(find_jar "proguard-base-7.4.2.jar")
PROGUARD_CORE=$(find_jar "proguard-core-9.1.1.jar")
PG_STDLIB8=$(find_jar "kotlin-stdlib-jdk8-1.7.20.jar")
PG_GSON=$(find_jar "gson-2.9.0.jar")
PG_LOG4J_API=$(find_jar "log4j-api-2.19.0.jar")
PG_LOG4J_CORE=$(find_jar "log4j-core-2.19.0.jar")
PG_JSON=$(find_jar "json-20220924.jar")

for j in "$KOTLINC" "$KAPT" "$STDLIB" "$REFLECT" "$TROVE" "$ANNOT" "$SCRIPT_RT" "$DAEMON" "$COROUTINES" "$PROGUARD" "$PROGUARD_CORE" "$PG_STDLIB8" "$PG_GSON" "$PG_LOG4J_API" "$PG_LOG4J_CORE" "$PG_JSON"; do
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
  -no-stdlib -no-reflect -cp "$CP" -d "$WORK/classes" -jvm-target 11 -module-name aixfyc \
  $(find "$PROJ/src/main/kotlin" -name '*.kt' | sort)
echo "compile OK: $(find "$WORK/classes" -name '*.class' | wc -l) classes"

echo "=== proguard (driver classes only) ==="
# Obfuscate ONLY the driver classes (docs/jar-security.md §3): the
# engine jars stay -libraryjars, never -injars. The obfuscated
# classes are packaged into the driver jar below, in place of
# the plain ones.
python3 - "$WORK/classes" "$WORK/driver-classes.jar" <<'PYEOF'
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
cat > "$WORK/proguard.conf" <<EOF
-injars $WORK/driver-classes.jar
-outjars $WORK/driver-obfuscated.jar
-libraryjars $KOTLINC
-libraryjars $KAPT
-libraryjars $STDLIB
-libraryjars $REFLECT
-libraryjars $DAEMON
-libraryjars $SCRIPT_RT
-libraryjars $COROUTINES
-libraryjars $TROVE
-libraryjars $ANNOT
-libraryjars $JAVA_HOME/jmods(!**.jar;!module-info.class)
-include $PROJ/proguard-driver.pro
EOF
java -cp "$PROGUARD:$PROGUARD_CORE:$PG_STDLIB8:$PG_GSON:$PG_LOG4J_API:$PG_LOG4J_CORE:$PG_JSON" proguard.ProGuard @"$WORK/proguard.conf"
echo "obfuscated driver classes: $(du -h "$WORK/driver-obfuscated.jar" | cut -f1)"

OUT_JAR="$REPO_ROOT/compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar"
ENGINE_DIR="$REPO_ROOT/compilers/kotlin-compiler/engine"
mkdir -p "$ENGINE_DIR"

echo "=== installing unsigned engine jars (upstream bytes) ==="
# Copy each engine jar exactly as upstream published it — never
# re-sign, never re-pack. The Go side verifies their SHA-256
# against the signed tools manifest before every spawn.
for j in "$KOTLINC" "$KAPT" "$STDLIB" "$REFLECT" "$DAEMON" "$SCRIPT_RT" "$COROUTINES" "$TROVE" "$ANNOT"; do
  cp "$j" "$ENGINE_DIR/$(basename "$j")"
  echo "  engine: $(basename "$j") ($(wc -c < "$j" | tr -d ' ') bytes)"
done
ENGINE_CP="$ENGINE_DIR/$(basename "$KOTLINC"):$ENGINE_DIR/$(basename "$KAPT"):$ENGINE_DIR/$(basename "$STDLIB"):$ENGINE_DIR/$(basename "$REFLECT"):$ENGINE_DIR/$(basename "$DAEMON"):$ENGINE_DIR/$(basename "$SCRIPT_RT"):$ENGINE_DIR/$(basename "$COROUTINES"):$ENGINE_DIR/$(basename "$TROVE"):$ENGINE_DIR/$(basename "$ANNOT")"

echo "=== building driver jar (our classes only) ==="
# The obfuscated driver classes plus the .kotlin_module carried
# over from the plain classes dir when ProGuard drops it.
python3 - "$WORK/new.jar" "$WORK/classes" "$WORK/driver-obfuscated.jar" <<'PYEOF'
import os, sys, zipfile
out, classes_dir, obfuscated = sys.argv[1], sys.argv[2], sys.argv[3]
seen = {}
with zipfile.ZipFile(obfuscated) as zob:
    for info in zob.infolist():
        if info.filename == "META-INF/MANIFEST.MF":
            continue
        seen[info.filename] = zob.read(info.filename)
if "META-INF/aixfyc.kotlin_module" not in seen:
    mod_path = os.path.join(classes_dir, "META-INF/aixfyc.kotlin_module")
    if os.path.isfile(mod_path):
        seen["META-INF/aixfyc.kotlin_module"] = open(mod_path, "rb").read()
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
print(f"driver jar: {len(seen)} entries")
PYEOF
echo "rebuilt driver jar: $(du -h "$WORK/new.jar" | cut -f1) bytes: $(wc -c < "$WORK/new.jar" | tr -d ' ')"
cp "$WORK/new.jar" "$OUT_JAR"
ls -la "$OUT_JAR"

echo "=== signing (driver only — engine stays unsigned) ==="
# Sign last (docs/jar-security.md: jarsigner is provenance, not
# enforcement — the Go-side manifest check is). Fails loudly when
# the TSA is unreachable: never ship unsigned.
jarsec_sign_jar "$OUT_JAR"

echo "=== smoke check ==="
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR:$ENGINE_CP" com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt >/dev/null \
  || { echo "SMOKE FAIL: AixfyCompilerKt class not found in rebuilt jar"; exit 1; }
echo "AixfyCompilerKt class OK"
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR:$ENGINE_CP" com.riaddeveloper.aixfy.kotlincompiler.AixfyDaemonKt >/dev/null \
  || { echo "SMOKE FAIL: AixfyDaemonKt class not found in rebuilt jar (the ProGuard keep rule in aixfy-kotlin-compiler/proguard-driver.pro must keep it)"; exit 1; }
echo "AixfyDaemonKt class OK"
# jarsigner provenance: the shipped jar must carry a valid signature.
jarsec_verify_jar "$OUT_JAR"
# The kapt plugin services live in the kapt engine jar, not the
# compiler jar, and without them annotation processing never
# runs. The engine jars must also be UNSIGNED (the whole point
# of the split) and the driver jar must carry no engine classes.
python3 - "$OUT_JAR" "$ENGINE_DIR/$(basename "$KAPT")" "$ENGINE_DIR" <<'PYEOF'
import glob, os, sys, zipfile
driver = zipfile.ZipFile(sys.argv[1]).namelist()
assert not any(n.startswith("org/jetbrains/") for n in driver), "SMOKE FAIL: engine classes leaked into the driver jar"
names = zipfile.ZipFile(sys.argv[2]).namelist()
for svc in ("META-INF/services/org.jetbrains.kotlin.compiler.plugin.CompilerPluginRegistrar",
            "META-INF/services/org.jetbrains.kotlin.compiler.plugin.CommandLineProcessor"):
    assert svc in names, f"SMOKE FAIL: {svc} missing from the kapt engine jar"
for jar in sorted(glob.glob(os.path.join(sys.argv[3], "*.jar"))):
    sig = [n for n in zipfile.ZipFile(jar).namelist()
           if n.startswith("META-INF/") and n.rsplit(".", 1)[-1] in ("SF", "RSA", "DSA", "EC")]
    assert not sig, f"SMOKE FAIL: engine jar {os.path.basename(jar)} is signed ({sig}) — engine must stay unsigned"
print("kapt plugin services OK; engine jars unsigned; driver jar engine-free")
PYEOF
# --verbose must no longer swallow the following positional source.
# The jar refuses to run without a per-spawn token, so mint one for
# the smoke run and pass it on FD 3 (the Linux channel the Go tool
# uses). The token is captured into a variable, never echoed.
SMOKE_TOKEN="$(jarsec_mint_token kotlin-driver)"
SMOKE_DIR="$WORK/smoke"
mkdir -p "$SMOKE_DIR"
printf 'fun main() { println("smoke") }\n' > "$SMOKE_DIR/Hi.kt"
java -cp "$OUT_JAR:$ENGINE_CP" com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt --verbose "$SMOKE_DIR/Hi.kt" --cp "$STDLIB" --out "$SMOKE_DIR/out1" 3<<<"$SMOKE_TOKEN" \
  || { echo "SMOKE FAIL: --verbose run failed"; exit 1; }
[ -f "$SMOKE_DIR/out1/HiKt.class" ] \
  || { echo "SMOKE FAIL: --verbose run did not compile Hi.kt"; exit 1; }
java -cp "$SMOKE_DIR/out1:$STDLIB" HiKt | grep -q smoke \
  || { echo "SMOKE FAIL: compiled HiKt did not run"; exit 1; }
# No-token refusal: the same run without a token must fail loudly.
if java -cp "$OUT_JAR:$ENGINE_CP" com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt --verbose "$SMOKE_DIR/Hi.kt" --cp "$STDLIB" --out "$SMOKE_DIR/out2" > "$WORK/no-token.log" 2>&1; then
  echo "SMOKE FAIL: aixfyc ran without a token (expected refusal)"
  exit 1
fi
grep -q "refusing to run" "$WORK/no-token.log" \
  || { echo "SMOKE FAIL: aixfyc failure did not name the token refusal"; cat "$WORK/no-token.log"; exit 1; }
echo "no-token refusal OK"
echo "smoke check passed"
