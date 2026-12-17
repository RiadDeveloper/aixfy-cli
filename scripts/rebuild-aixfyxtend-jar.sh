#!/bin/bash
# Manual rebuild of the AixfyXtend driver + engine jars
# (compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar +
# xtend-engine-2.38.0.jar) without Gradle (Gradle daemon TCP is
# blocked by the sandbox runtime). Mirrors
# aixfy-xtend-compiler/build.gradle.kts and
# scripts/rebuild-aixfyc-jar.sh (kotlinc, jvmTarget 11 — the shipped
# classes are major version 55).
#
# SPLIT LAYOUT (2026-12-16): the driver jar holds ONLY our classes,
# obfuscated + jarsigner-signed + token-gated. The Eclipse engine
# stays merged into ONE jar (the 42 engine jars + stdlib) because
# the META-INF/services concatenation and the plugin.properties
# key union (+ EMF package copies) below are load-bearing — but
# that engine jar is UNSIGNED: signing 14k engine classes made the
# JVM verify a SHA-256 digest on every class load. The Go side
# hash-verifies the engine jar against the signed tools manifest
# before spawning (LibService.AixfyXtendClasspath).
#
# Method: full engine rebuild from the component jars (NOT surgical
# replacement). The 42 engine jars are the exact set the tool's own
# resolver returns for XtendCoreCoord (verified: COUNT=42, ~26 MB);
# they are resolved here from the on-disk Maven-layout stores by
# coordinate, in store order (repo dependencies/ first, then the
# user store, then the local Maven cache, then the Gradle cache).
# Merge order is the coordinate list below, first wins on duplicates:
# (The driver classes ship in their own jar — see split note.) META-INF/services files are concatenated and
# de-duplicated (Guice/EMF lookups live there — dropping them breaks
# the compiler). Signatures and root module-info.class are dropped,
# like shadow does. License/notice/about files are KEPT (first wins):
# the engine jars are EPL-2.0/Apache-2.0 code redistributed
# unmodified, so their attribution travels with the jar; a generated
# META-INF/AIXFYXTEND-NOTICE.txt lists every bundled component with
# its license, so attribution is complete even where duplicate
# license files collapse to one. The driver's own classes are
# obfuscated with ProGuard 7.4.2 (driver only — the engine jars stay
# -libraryjars) and the DRIVER jar is signed with jarsigner
# (docs/jar-security.md §3); the engine jar is never signed.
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

# Shared JDK bootstrap (repo root, sandbox JDK fallback): scripts/common.sh.
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

PROJ="$REPO_ROOT/aixfy-xtend-compiler"
M2="$HOME_DIR/.gradle/caches/modules-2/files-2.1"
MVN="$HOME_DIR/workspace/maven-cache/maven2"
# The user dependency store: os.UserConfigDir() in the Go code, which is
# ~/.config/aixfy on Linux but ~/Library/Application Support/aixfy on macOS.
if [ "$(uname -s)" = "Darwin" ]; then
  USTORE="$HOME_DIR/Library/Application Support/aixfy/dependencies"
else
  USTORE="$HOME_DIR/.config/aixfy/dependencies"
fi
RSTORE="$REPO_ROOT/dependencies"
WORK="$HOME_DIR/workspace/aixfy-rebuild-work/aixfyxtend"
rm -rf "$WORK"; mkdir -p "$WORK/classes"

# Jar security (docs/jar-security.md §2): the HMAC key material is
# injected at build time as a generated source file; the build fails
# loudly when the keys are missing, and the generated file is
# gitignored (never committed). Regenerate every run so a stale
# secret can never survive a key change.
source "$REPO_ROOT/scripts/jar-security-keys.sh"
jarsec_check_keys
rm -f "$PROJ/src/main/kotlin/com/riaddeveloper/aixfy/xtendcompiler/TokenSecret.kt"
jarsec_generate_token_secret com.riaddeveloper.aixfy.xtendcompiler \
  "$PROJ/src/main/kotlin/com/riaddeveloper/aixfy/xtendcompiler/TokenSecret.kt"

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
  # Newest by mtime with plain -nt (POSIX): GNU stat -c does not exist
  # on macOS, and the sort pipeline also breaks on spaces in paths.
  picked=""
  while IFS= read -r f; do
    if [ -z "$picked" ] || [ "$f" -nt "$picked" ]; then picked="$f"; fi
  done < <(printf '%s\n' "$matches")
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
STDLIB=$(find_jar "kotlin-stdlib-2.4.21.jar")
TROVE=$(find_jar "trove4j-1.0.20200330.jar")
ANNOT=$(find_jar "annotations-13.0.jar")
SCRIPT_RT=$(find_jar "kotlin-script-runtime-2.4.21.jar")
DAEMON=$(find_jar "kotlin-daemon-embeddable-2.4.21.jar")
COROUTINES=$(find_jar "kotlinx-coroutines-core-jvm-1.8.0.jar")

for j in "$KOTLINC" "$STDLIB" "$TROVE" "$ANNOT" "$SCRIPT_RT" "$DAEMON" "$COROUTINES"; do
  [ -f "$j" ] || { echo "MISSING kotlinc jar: $j"; exit 1; }
done
PROGUARD=$(find_jar "proguard-base-7.4.2.jar")
PROGUARD_CORE=$(find_jar "proguard-core-9.1.1.jar")
PG_STDLIB8=$(find_jar "kotlin-stdlib-jdk8-1.7.20.jar")
PG_GSON=$(find_jar "gson-2.9.0.jar")
PG_LOG4J_API=$(find_jar "log4j-api-2.19.0.jar")
PG_LOG4J_CORE=$(find_jar "log4j-core-2.19.0.jar")
PG_JSON=$(find_jar "json-20220924.jar")
for j in "$PROGUARD" "$PROGUARD_CORE" "$PG_STDLIB8" "$PG_GSON" "$PG_LOG4J_API" "$PG_LOG4J_CORE" "$PG_JSON"; do
  [ -f "$j" ] || { echo "MISSING proguard jar: $j"; exit 1; }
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
  -no-stdlib -no-reflect -cp "$CP" -d "$WORK/classes" -jvm-target 11 -module-name aixfyxtend \
  $(find "$PROJ/src/main/kotlin" -name '*.kt' | sort)
echo "compile OK: $(find "$WORK/classes" -name '*.class' | wc -l) classes"

echo "=== proguard (driver classes only) ==="
# Obfuscate ONLY the driver classes (docs/jar-security.md §3): the
# 42 engine jars stay -libraryjars, never -injars. The obfuscated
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
{
  printf -- '-injars %s\n' "$WORK/driver-classes.jar"
  printf -- '-outjars %s\n' "$WORK/driver-obfuscated.jar"
  for ej in "${ENGINE_JARS[@]}" "$STDLIB"; do printf -- '-libraryjars %s\n' "$ej"; done
  printf -- '-libraryjars %s\n' "$JAVA_HOME/jmods(!**.jar;!module-info.class)"
  printf -- '-include %s\n' "$PROJ/proguard-driver.pro"
} > "$WORK/proguard.conf"
java -cp "$PROGUARD:$PROGUARD_CORE:$PG_STDLIB8:$PG_GSON:$PG_LOG4J_API:$PG_LOG4J_CORE:$PG_JSON" proguard.ProGuard @"$WORK/proguard.conf"
echo "obfuscated driver classes: $(du -h "$WORK/driver-obfuscated.jar" | cut -f1)"

OUT_JAR="$REPO_ROOT/compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar"
ENGINE_JAR="$REPO_ROOT/compilers/xtend-compiler/xtend-engine-2.38.0.jar"
mkdir -p "$(dirname "$OUT_JAR")"

echo "=== building unsigned merged engine jar ==="
# The coordinate list is passed through for the generated NOTICE
# file. Engine inputs ONLY — no driver classes in this jar.
python3 - "$WORK/engine.jar" "${ENGINE_JARS[@]}" "$STDLIB" <<PYEOF
import os, sys, zipfile
out = sys.argv[1]
inputs = sys.argv[2:]
coords = """$(printf '%s\n' "${ENGINE_COORDS[@]}")"""
seen = {}          # name -> (data, source jar)
services = {}      # service name -> [lines in first-seen order]
service_order = []
# plugin.properties is merged as a KEY UNION (first wins per key),
# not first-wins per file like every other entry: 19 of the 42
# engine jars carry a root plugin.properties, and the first-wins
# merge kept only emf.common's (19 keys, 1,438 B) while ecore's 229
# keys (24,191 B) were lost — including every _UI_* diagnostic key
# EMF's Diagnostician needs, so every Xtend build printed "the
# Xtend validator could not find its own diagnostic text". Only 6
# keys collide across bundles (pluginName, providerName,
# contentTypesName, preferencesExtPt/Name, traceComponentLabel —
# display names only); all _UI_* keys are unique to ecore. The
# merged file keeps each key's raw line from its first jar, keys in
# first-seen order; comments carry no runtime meaning and are
# dropped. (4a, fix round 2026-12-11.)
plugin_props = {}  # key -> raw line, first wins
plugin_order = []  # keys in first-seen order
plugin_files = []  # jars that contributed a plugin.properties
def add_plugin_props(data, src):
    text = data.decode("utf-8", "replace")
    # Join backslash-continued lines (none exist in the bundled
    # files, but a future one must not split a key across lines).
    # NOTE: this Python runs inside an UNQUOTED bash heredoc, so a
    # literal backslash in the source would be eaten by bash — the
    # backslash character is spelled chr(92) throughout, never "\\".
    lines = []
    buf = ""
    for raw in text.splitlines():
        buf = buf + raw if buf else raw
        bs = len(buf) - len(buf.rstrip(chr(92)))
        if bs % 2 == 1:
            buf = buf[:-1]
            continue
        lines.append(buf)
        buf = ""
    if buf:
        lines.append(buf)
    for line in lines:
        s = line.strip()
        if not s or s.startswith("#") or s.startswith("!"):
            continue
        # Key ends at the first unescaped '=', ':' or whitespace
        # (java.util.Properties rules); unescape for comparison
        # only — the stored line stays byte-identical.
        i = 0
        while i < len(s):
            c = s[i]
            if c == chr(92):
                i += 2
                continue
            if c in "=:" or c.isspace():
                break
            i += 1
        # Unescape the key for comparison only (a backslash quotes
        # the next character) — hand-rolled, no regex: the pattern
        # would need literal backslashes the heredoc cannot carry.
        raw_key = s[:i]
        key = ""
        j = 0
        while j < len(raw_key):
            if raw_key[j] == chr(92) and j + 1 < len(raw_key):
                key += raw_key[j + 1]
                j += 2
            else:
                key += raw_key[j]
                j += 1
        if key not in plugin_props:
            plugin_props[key] = line
            plugin_order.append(key)
    plugin_files.append(src)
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
            if name == "plugin.properties":
                add_plugin_props(zin.read(name), src)
                continue
            if name not in seen:
                seen[name] = zin.read(name)
# The merged plugin.properties (key union above) wins over any
# same-named entry.
# The same union ALSO lands at the two EMF package paths (item D,
# 2026-12-13): DelegatingResourceLocator.getBaseURL() first tries
# a PACKAGE-relative Class.getResource("plugin.properties") on the
# locator class -- EcorePlugin.Implementation in
# org.eclipse.emf.ecore.plugin (the _UI_DiagnosticRoot_diagnostic
# owner) and CommonPlugin.Implementation in org.eclipse.emf.common
# -- and only
# when that misses falls back to trimming the class URL segment by
# segment back to the jar root. The root copy alone therefore
# depends on that URL trim surviving the Android JVM bridge; on
# the phone it apparently did not (the validator note returned
# while sandbox builds were clean), or the phone tree was stale.
# A package copy is found on the first lookup, baseURL becomes
# the package directory, and the bundle load never needs the
# trim. Only these two justified copies are added -- no other
# locator package gets one.
if plugin_order:
    body = ("\n".join(plugin_props[k] for k in plugin_order) + "\n").encode("utf-8")
    seen["plugin.properties"] = body
    seen["org/eclipse/emf/ecore/plugin/plugin.properties"] = body
    seen["org/eclipse/emf/common/plugin.properties"] = body
    print(f"plugin.properties: {len(plugin_order)} keys merged from {len(plugin_files)} jars, copied to the two EMF package paths")
manifest = ("Manifest-Version: 1.0\r\n"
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
print(f"engine jar: {len(seen)} entries + {len(service_order)} merged services")
PYEOF
echo "rebuilt engine jar: $(du -h "$WORK/engine.jar" | cut -f1) bytes: $(wc -c < "$WORK/engine.jar" | tr -d ' ')"
cp "$WORK/engine.jar" "$ENGINE_JAR"
ls -la "$ENGINE_JAR"

echo "=== building driver jar (our classes only) ==="
python3 - "$WORK/new.jar" "$WORK/classes" "$WORK/driver-obfuscated.jar" <<'PYEOF'
import os, sys, zipfile
out, classes_dir, obfuscated = sys.argv[1], sys.argv[2], sys.argv[3]
seen = {}
with zipfile.ZipFile(obfuscated) as zob:
    for info in zob.infolist():
        if info.filename == "META-INF/MANIFEST.MF":
            continue
        seen[info.filename] = zob.read(info.filename)
if "META-INF/aixfyxtend.kotlin_module" not in seen:
    mod_path = os.path.join(classes_dir, "META-INF/aixfyxtend.kotlin_module")
    if os.path.isfile(mod_path):
        seen["META-INF/aixfyxtend.kotlin_module"] = open(mod_path, "rb").read()
manifest = ("Manifest-Version: 1.0\r\n"
            "Main-Class: com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt\r\n"
            "AixfyXtend-Version: 1.0.0\r\n"
            "Xtend-Engine: 2.38.0\r\n\r\n").encode()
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
# the TSA is unreachable: never ship the driver unsigned.
jarsec_sign_jar "$OUT_JAR"

echo "=== smoke check ==="
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR:$ENGINE_JAR" com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt >/dev/null \
  || { echo "SMOKE FAIL: AixfyXtendCompilerKt class not found in rebuilt jar"; exit 1; }
echo "AixfyXtendCompilerKt class OK"
# jarsigner provenance: the driver jar must carry a valid signature.
jarsec_verify_jar "$OUT_JAR"
# The engine jar must be UNSIGNED (the point of the split) and the
# driver jar must carry no engine classes.
python3 - "$OUT_JAR" "$ENGINE_JAR" <<'PYEOF'
import sys, zipfile
driver = zipfile.ZipFile(sys.argv[1]).namelist()
assert not any(n.startswith("org/eclipse/") for n in driver), "SMOKE FAIL: engine classes leaked into the driver jar"
sig = [n for n in zipfile.ZipFile(sys.argv[2]).namelist()
       if n.startswith("META-INF/") and n.rsplit(".", 1)[-1] in ("SF", "RSA", "DSA", "EC")]
assert not sig, f"SMOKE FAIL: engine jar is signed ({sig}) — engine must stay unsigned"
print("engine jar unsigned; driver jar engine-free")
PYEOF
# The Xtend compiler needs its runtime libraries on the PROJECT
# classpath (--cp), not just inside the engine jar: without xbase.lib
# + xtend.lib there it fails every file with "Couldn't find the
# mandatory library 'org.eclipse.xtext.xbase.lib'". The old smoke
# check passed only by accident — validation crashed on the missing
# _UI_DiagnosticRoot_diagnostic text (4a) before ever reaching the
# library check, so the good file "compiled" with a broken
# validator. With the properties restored (4a) validation runs
# fully, so the smoke classpath must be a real one: take the two
# runtime jars from the engine jars resolved above.
XBASE_JAR=""; XTEND_JAR=""
for ej in "${ENGINE_JARS[@]}"; do
  case "$ej" in
    *org.eclipse.xtext.xbase.lib-2.38.0.jar) XBASE_JAR="$ej" ;;
    *org.eclipse.xtend.lib-2.38.0.jar) XTEND_JAR="$ej" ;;
  esac
done
[ -f "$XBASE_JAR" ] && [ -f "$XTEND_JAR" ] || { echo "SMOKE SETUP FAIL: xbase.lib/xtend.lib not among the engine jars"; exit 1; }
SMOKE_CP="$STDLIB:$XBASE_JAR:$XTEND_JAR"
# The jar refuses to run without a per-spawn token, so mint one for
# the smoke runs and pass it on FD 3 (the Linux channel the Go tool
# uses). The token is captured into a variable, never echoed.
SMOKE_TOKEN="$(jarsec_mint_token xtend-driver)"
java -cp "$OUT_JAR:$ENGINE_JAR" com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt --version 3<<<"$SMOKE_TOKEN" | grep -q "AixfyXtend 1.0.0" \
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
java -cp "$OUT_JAR:$ENGINE_JAR" com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt --cp "$SMOKE_CP" --out "$SMOKE_DIR/out" "$SMOKE_DIR/src" 3<<<"$SMOKE_TOKEN" > "$SMOKE_DIR/good.log" 2>&1 \
  || { echo "SMOKE FAIL: good file did not compile"; cat "$SMOKE_DIR/good.log"; exit 1; }
# 4a regression gate: the merged plugin.properties must carry the
# diagnostic text — a MissingResourceException here means the key
# union regressed and the "Xtend note" warning is back.
if grep -q "_UI_DiagnosticRoot_diagnostic" "$SMOKE_DIR/good.log"; then
  echo "SMOKE FAIL: diagnostic text still missing from the rebuilt jar (plugin.properties union regressed)"
  exit 1
fi
if grep -q "MissingResourceException" "$SMOKE_DIR/good.log"; then
  echo "SMOKE FAIL: MissingResourceException in the good-file compile log"
  cat "$SMOKE_DIR/good.log"
  exit 1
fi
echo "diagnostic text present (no MissingResourceException) OK"
# Item D gate: the union must also sit at the two EMF package
# paths DelegatingResourceLocator looks up package-relatively
# (see the merge above), byte-identical to the root copy and
# carrying the diagnostic key — a missing copy means the phone
# is back to depending on the jar-root URL trim.
python3 - "$ENGINE_JAR" <<'PYEOF'
import sys, zipfile
z = zipfile.ZipFile(sys.argv[1])
root = z.read("plugin.properties")
if b"_UI_DiagnosticRoot_diagnostic" not in root:
    print("SMOKE FAIL: root plugin.properties lacks _UI_DiagnosticRoot_diagnostic")
    sys.exit(1)
for path in ("org/eclipse/emf/ecore/plugin/plugin.properties",
             "org/eclipse/emf/common/plugin.properties"):
    try:
        data = z.read(path)
    except KeyError:
        print(f"SMOKE FAIL: {path} missing from the rebuilt jar")
        sys.exit(1)
    if data != root:
        print(f"SMOKE FAIL: {path} differs from the root plugin.properties union")
        sys.exit(1)
print("EMF package-path plugin.properties copies OK")
PYEOF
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
if java -cp "$OUT_JAR:$ENGINE_JAR" com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt --cp "$SMOKE_CP" --out "$SMOKE_DIR/bad/out" "$SMOKE_DIR/bad/src" 3<<<"$SMOKE_TOKEN" > "$SMOKE_DIR/bad.log" 2>&1; then
  echo "SMOKE FAIL: broken file exited 0"
  exit 1
fi
# A real error must still be reported loudly, naming the broken
# call — the properties fix must not turn validation silent.
grep -q "undefinedMethodCall" "$SMOKE_DIR/bad.log" \
  || { echo "SMOKE FAIL: broken-file error did not name undefinedMethodCall"; cat "$SMOKE_DIR/bad.log"; exit 1; }
echo "broken-file exit-1 OK"
# No-token refusal: the --version run without a token must fail loudly.
if java -cp "$OUT_JAR:$ENGINE_JAR" com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt --version > "$WORK/no-token.log" 2>&1; then
  echo "SMOKE FAIL: xtend driver ran without a token (expected refusal)"
  exit 1
fi
grep -q "refusing to run" "$WORK/no-token.log" \
  || { echo "SMOKE FAIL: xtend failure did not name the token refusal"; cat "$WORK/no-token.log"; exit 1; }
echo "no-token refusal OK"
echo "smoke check passed"
