#!/bin/bash
# Manual rebuild of the Gradle launcher jar (tools/aixfy-gradle-9.9.4.jar)
# without Gradle (Gradle daemon TCP is blocked by the sandbox runtime).
# Mirrors aixfy-gradle-package/build.gradle.kts (kotlinc, jvmToolchain 11,
# shadowJar of gradle-tooling-api + slf4j-simple + stdlib, embedding the
# gradle-9.9.4-bin.zip resource). The module's own classes are obfuscated
# with ProGuard 7.4.2 (own code only — the ~140 MB tooling API stays a
# library jar) and the final jar is signed with jarsigner
# (docs/jar-security.md §3).
#
# Method: surgical replacement. The shipped jar is a ~140 MB shadow jar
# whose dependency merges come from the Gradle shadow plugin, and the
# plugin itself cannot resolve in this sandbox (Gradle Central is
# unreachable from Java here), so re-running the real shadowJar build
# is not an option. Instead this script starts from the shipped jar
# (same version — see PREV_VERSION below) and swaps exactly the parts
# that changed with the Gradle version:
#   1. the gradle-tooling-api payload (the entry count shifts a little per release): every
#      entry of the old tooling-api jar is dropped, every entry of the
#      new one is added. Safe because the shadow build does no
#      relocation, and the ONLY entry the tooling-api shares with any
#      other merged jar (kotlin-stdlib, slf4j-simple, slf4j-api) is
#      META-INF/MANIFEST.MF, which is the shadow jar's own manifest
#      and is never touched. The 9.9.3 -> 9.9.4 tooling-api POMs
#      differ only in the version number (sole dependency slf4j-api
#      2.0.17 in both), so no transitive jar is added or lost.
#   2. the embedded distribution: gradle-9.9.3-bin.zip out,
#      gradle-9.9.4-bin.zip in (SHA-256 verified against the checksum
#      published by services.gradle.org).
#   3. this module's own classes + .kotlin_module, freshly compiled
#      with kotlinc against the new tooling-api (Main.kt's default
#      version is 9.9.4).
#   4. the kotlin-stdlib payload: the build file pins 2.4.21, and
#      the shipped jar already carries 2.4.21 (the 9.9.2 rebuild
#      swapped it in) — so the drop set covers BOTH the 1.9.24
#      entries (a base jar that was never rebuilt) and the 2.4.21
#      entries, and the 2.4.21 ones are added fresh. The same
#      surgical swap as the tooling-api (the tooling-api carries
#      no kotlin/ entries, so the two payloads cannot overlap).
# Everything else — slf4j-simple 1.7.36, slf4j-api 2.0.17, the
# manifest — is byte-identical to the shipped jar, because those
# versions did not change.
#
# The replacement is done with Python's zipfile, NOT the `jar` tool:
# `jar xf`/`jar cfm` mangle non-ASCII entry names and synthesize a
# module-info.class the shipped jar does not have.
#
# To bump the Gradle version again, change GRADLE_VERSION /
# PREV_VERSION / TOOLING_API_SHA1 below (and the matching versions in
# aixfy-gradle-package/build.gradle.kts + Main.kt + the resource zip)
# and re-run; the script downloads the new tooling-api jar itself.
#
# Paths: the repo root is derived from this script's location, and the home
# directory (Gradle cache, JDKs) defaults to $HOME and can be overridden
# with AIXFY_HOME_DIR. No absolute /home/hatch paths are hardcoded.
set -euo pipefail

GRADLE_VERSION="9.9.4"
# Same-version rebuild (2026-12-17, embedded-mode launcher flag):
# the base is the currently shipped jar
# (tools/aixfy-gradle-9.9.4.jar) and PREV_VERSION == GRADLE_VERSION,
# so the tooling-api and distribution swaps are no-ops and only
# this module's own classes change. To bump the Gradle version
# again, set PREV_VERSION to the currently shipped version and
# GRADLE_VERSION to the new one, and the swap replaces the old
# payload with the new one.
PREV_VERSION="9.9.4"
# SHA-1 of gradle-tooling-api-$GRADLE_VERSION.jar as published on
# repo.gradle.org (Gradle's own repo; the artifact is NOT on Maven
# Central). Verify with: sha1sum <jar> (the .sha1 file beside it on
# the repo carries the bare hash, no filename).
TOOLING_API_SHA1="cc0b714c8dcaf70bb1558f896b073dc523f98a46"
# SHA-1 of gradle-tooling-api-$PREV_VERSION.jar, same source — the
# drop set when the old jar is no longer in the Gradle cache (it is
# the value this script carried for 9.9.3 before the bump; the
# download below verifies it before trusting it).
OLD_TOOLING_API_SHA1="cc0b714c8dcaf70bb1558f896b073dc523f98a46"
# SHA-256 of gradle-$GRADLE_VERSION-bin.zip as published by
# https://services.gradle.org/distributions/ (checksumUrl beside it).
GRADLE_ZIP_SHA256="b2e9488498a2495d12f499d55c9a16fc48b1961ef051d384e13276e333de9f9b"

# Portable file hashes: macOS ships shasum, not sha1sum/sha256sum.
sha1_file() { if command -v sha1sum >/dev/null 2>&1; then sha1sum < "$1" | awk '{print $1}'; else shasum -a 1 < "$1" | awk '{print $1}'; fi; }
sha256_file() { if command -v sha256sum >/dev/null 2>&1; then sha256sum < "$1" | awk '{print $1}'; else shasum -a 256 < "$1" | awk '{print $1}'; fi; }

# Shared JDK bootstrap (repo root, sandbox JDK fallback): scripts/common.sh.
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

PROJ="$REPO_ROOT/aixfy-gradle-package"
M2="$HOME_DIR/.gradle/caches/modules-2/files-2.1"
# The local Maven cache holds the Kotlin 2.4.21 artifacts (the Gradle
# cache tops out at 2.4.0 here) — same two-cache lookup as the desugar
# rebuild script.
MVN="$HOME_DIR/workspace/maven-cache/maven2"
WORK="$HOME_DIR/workspace/aixfy-rebuild-work/gradle-launcher"
rm -rf "$WORK"; mkdir -p "$WORK/classes"

# Jar security (docs/jar-security.md §2): the HMAC key material is
# injected at build time as a generated source file; the build fails
# loudly when the keys are missing, and the generated file is
# gitignored (never committed). Regenerate every run so a stale
# secret can never survive a key change.
source "$REPO_ROOT/scripts/jar-security-keys.sh"
jarsec_check_keys
rm -f "$PROJ/src/main/kotlin/com/riaddeveloper/aixfy/gradlepackage/TokenSecret.kt"
jarsec_generate_token_secret com.riaddeveloper.aixfy.gradlepackage \
  "$PROJ/src/main/kotlin/com/riaddeveloper/aixfy/gradlepackage/TokenSecret.kt"

# Deterministic jar lookup: newest by mtime wins, ties broken by path.
find_jar() {
  local matches count picked
  matches=$(find "$M2" "$MVN" -name "$1" 2>/dev/null | grep -v sources | sort)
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
# The stdlib payload baked into the shipped jar is 2.4.21 since the
# 9.9.2 rebuild (build.gradle.kts pins 2.4.21); the 1.9.24 jar is
# still read as a safety-net drop set for a base jar that was never
# rebuilt — the swap below drops both versions' entries and adds
# 2.4.21's. Without the 2.4.21 names in the drop set, a class 2.4.21
# added over 1.9.24 (kotlin/ConsistentCopyVisibility) collides with
# the kept copy and the swap aborts on its duplicate-entry assert.
OLD_STDLIB=$(find_jar "kotlin-stdlib-1.9.24.jar")
SLF4J_SIMPLE=$(find_jar "slf4j-simple-1.7.36.jar")
SLF4J_API=$(find_jar "slf4j-api-2.0.17.jar")
TROVE=$(find_jar "trove4j-1.0.20200330.jar")
ANNOT=$(find_jar "annotations-13.0.jar")
SCRIPT_RT=$(find_jar "kotlin-script-runtime-2.4.21.jar")
# 2.4.21's compiler needs kotlinx-coroutines (and the daemon client)
# on its own classpath — every other rebuild script already has
# these; this one was still on the 1.9.24 shape without them, so the
# kotlinc invocation died with NoClassDefFoundError:
# kotlinx/coroutines/CoroutineScope.
DAEMON=$(find_jar "kotlin-daemon-embeddable-2.4.21.jar")
COROUTINES=$(find_jar "kotlinx-coroutines-core-jvm-1.8.0.jar")
PROGUARD=$(find_jar "proguard-base-7.4.2.jar")
PROGUARD_CORE=$(find_jar "proguard-core-9.1.1.jar")
PG_STDLIB8=$(find_jar "kotlin-stdlib-jdk8-1.7.20.jar")
PG_GSON=$(find_jar "gson-2.9.0.jar")
PG_LOG4J_API=$(find_jar "log4j-api-2.19.0.jar")
PG_LOG4J_CORE=$(find_jar "log4j-core-2.19.0.jar")
PG_JSON=$(find_jar "json-20220924.jar")
# The old tooling-api jar (entry set to drop) comes from the Gradle cache.
OLD_TOOLING_API=$(find_jar "gradle-tooling-api-$PREV_VERSION.jar")

# The new tooling-api jar is not in the Gradle cache (only $PREV_VERSION
# is) and is not on Maven Central — download it from Gradle's own repo
# and verify its SHA-1 before trusting it. Downloaded BEFORE the jar
# check below, because on a same-version rebuild the old and new jars
# are the same file and the download is the drop set's only source.
TOOLING_API="$WORK/gradle-tooling-api-$GRADLE_VERSION.jar"
curl -fsSL -o "$TOOLING_API" "https://repo.gradle.org/gradle/libs-releases/org/gradle/gradle-tooling-api/$GRADLE_VERSION/gradle-tooling-api-$GRADLE_VERSION.jar"
[ -s "$TOOLING_API" ] || { echo "MISSING: download of gradle-tooling-api-$GRADLE_VERSION.jar failed"; exit 1; }
GOT_SHA1=$(sha1_file "$TOOLING_API")
[ "$GOT_SHA1" = "$TOOLING_API_SHA1" ] || { echo "SHA1 MISMATCH for gradle-tooling-api-$GRADLE_VERSION.jar: got $GOT_SHA1, want $TOOLING_API_SHA1"; exit 1; }
echo "tooling-api $GRADLE_VERSION downloaded, SHA-1 OK"
if [ -z "$OLD_TOOLING_API" ]; then
  if [ "$PREV_VERSION" = "$GRADLE_VERSION" ]; then
    # Same-version rebuild: the cache no longer holds the old jar, and
    # the downloaded jar has the identical entry set — use it as the
    # drop set (the swap is a no-op at the same version anyway).
    OLD_TOOLING_API="$TOOLING_API"
  else
    # Bump: the old jar is no longer in the Gradle cache either (the
    # cache only ever held the version the last Gradle run resolved).
    # Download it from the same repo and verify its SHA-1 — the drop
    # set must be the exact published $PREV_VERSION entry list.
    OLD_TOOLING_API="$WORK/gradle-tooling-api-$PREV_VERSION.jar"
    curl -fsSL -o "$OLD_TOOLING_API" "https://repo.gradle.org/gradle/libs-releases/org/gradle/gradle-tooling-api/$PREV_VERSION/gradle-tooling-api-$PREV_VERSION.jar"
    [ -s "$OLD_TOOLING_API" ] || { echo "MISSING: download of gradle-tooling-api-$PREV_VERSION.jar failed"; exit 1; }
    GOT_SHA1=$(sha1_file "$OLD_TOOLING_API")
    [ "$GOT_SHA1" = "$OLD_TOOLING_API_SHA1" ] || { echo "SHA1 MISMATCH for gradle-tooling-api-$PREV_VERSION.jar: got $GOT_SHA1, want $OLD_TOOLING_API_SHA1"; exit 1; }
    echo "tooling-api $PREV_VERSION (drop set) downloaded, SHA-1 OK"
  fi
fi

for j in "$KOTLINC" "$STDLIB" "$OLD_STDLIB" "$SLF4J_SIMPLE" "$SLF4J_API" "$TROVE" "$ANNOT" "$SCRIPT_RT" "$DAEMON" "$COROUTINES" "$OLD_TOOLING_API" "$PROGUARD" "$PROGUARD_CORE" "$PG_STDLIB8" "$PG_GSON" "$PG_LOG4J_API" "$PG_LOG4J_CORE" "$PG_JSON"; do
  [ -f "$j" ] || { echo "MISSING: $j"; exit 1; }
done
echo "all jars found (old tooling-api: $OLD_TOOLING_API)"

# The embedded distribution comes from the LFS-tracked resource in the
# package (already replaced by hand with the new zip); verify its
# SHA-256 here so a bad resource can never be baked into the jar.
EMBEDDED_ZIP="$PROJ/src/main/resources/gradle-$GRADLE_VERSION-bin.zip"
[ -f "$EMBEDDED_ZIP" ] || { echo "MISSING: $EMBEDDED_ZIP (replace the LFS resource first)"; exit 1; }
GOT_SHA256=$(sha256_file "$EMBEDDED_ZIP")
[ "$GOT_SHA256" = "$GRADLE_ZIP_SHA256" ] || { echo "SHA256 MISMATCH for gradle-$GRADLE_VERSION-bin.zip: got $GOT_SHA256, want $GRADLE_ZIP_SHA256"; exit 1; }
echo "embedded distribution SHA-256 OK"

CP="$TOOLING_API:$SLF4J_SIMPLE:$STDLIB"

echo "=== compiling ==="
# shellcheck disable=SC2046
java -cp "$KOTLINC:$STDLIB:$TROVE:$SCRIPT_RT:$ANNOT:$DAEMON:$COROUTINES" org.jetbrains.kotlin.cli.jvm.K2JVMCompiler \
  -no-stdlib -no-reflect -cp "$CP" -d "$WORK/classes" -jvm-target 11 -module-name aixfy-gradle-package \
  $(find "$PROJ/src/main/kotlin" -name '*.kt' | sort)
echo "compile OK: $(find "$WORK/classes" -name '*.class' | wc -l) classes"

echo "=== proguard (own classes only) ==="
# Obfuscate ONLY this module's classes (docs/jar-security.md §3):
# the ~140 MB Gradle tooling API + slf4j + stdlib stay -libraryjars,
# never -injars. The obfuscated classes are merged into the big jar
# by the swap step below, in place of the plain ones.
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
-libraryjars $TOOLING_API
-libraryjars $SLF4J_SIMPLE
-libraryjars $SLF4J_API
-libraryjars $STDLIB
-libraryjars $JAVA_HOME/jmods(!**.jar;!module-info.class)
-include $PROJ/proguard-driver.pro
EOF
java -cp "$PROGUARD:$PROGUARD_CORE:$PG_STDLIB8:$PG_GSON:$PG_LOG4J_API:$PG_LOG4J_CORE:$PG_JSON" proguard.ProGuard @"$WORK/proguard.conf"
echo "obfuscated driver classes: $(du -h "$WORK/driver-obfuscated.jar" | cut -f1)"

BASE_JAR="$REPO_ROOT/tools/aixfy-gradle-$PREV_VERSION.jar"
OUT_JAR="$REPO_ROOT/tools/aixfy-gradle-$GRADLE_VERSION.jar"
[ -f "$BASE_JAR" ] || { echo "MISSING shipped jar to patch: $BASE_JAR"; exit 1; }
cp "$BASE_JAR" "$WORK/orig.jar"

echo "=== swapping tooling-api payload + embedded distribution + module classes ==="
# The module classes merged in are the OBFUSCATED ones (see the
# proguard step above); the .kotlin_module is carried over from the
# plain classes dir when ProGuard drops it, so the jar keeps it.
python3 - "$WORK/orig.jar" "$WORK/new.jar" "$WORK/classes" "$WORK/driver-obfuscated.jar" "$OLD_TOOLING_API" "$TOOLING_API" "$EMBEDDED_ZIP" "$PREV_VERSION" "$GRADLE_VERSION" "$OLD_STDLIB" "$STDLIB" <<'PYEOF'
import os, sys, zipfile
orig, new, classes_dir, obfuscated, old_tapi, new_tapi, embedded_zip, prev_ver, ver, old_std, new_std = sys.argv[1:12]
PKG = "com/riaddeveloper/aixfy/gradlepackage/"
MODULE = "META-INF/aixfy-gradle-package.kotlin_module"
MANIFEST = "META-INF/MANIFEST.MF"
OLD_ZIP = f"gradle-{prev_ver}-bin.zip"
NEW_ZIP = f"gradle-{ver}-bin.zip"

with zipfile.ZipFile(old_tapi) as z:
    old_names = {i.filename for i in z.infolist() if not i.is_dir()}
with zipfile.ZipFile(new_tapi) as z:
    new_entries = {i.filename: (i, z.read(i.filename)) for i in z.infolist() if not i.is_dir()}
# The stdlib payload is swapped the same way (see the header): the
# base jar may carry 1.9.24 (never rebuilt) or 2.4.21 (the 9.9.2
# rebuild swapped it in), so BOTH versions' entry names join the
# drop set and 2.4.21's entries are added fresh — entries in both
# sets are replaced, never duplicated.
# The tooling-api carries no kotlin/ entries, so the two payloads
# cannot overlap — the duplicate-entry asserts below would catch it
# if that ever changed.
with zipfile.ZipFile(old_std) as z:
    old_names |= {i.filename for i in z.infolist() if not i.is_dir()}
with zipfile.ZipFile(new_std) as z:
    for i in z.infolist():
        if not i.is_dir():
            new_entries[i.filename] = (i, z.read(i.filename))
            old_names.add(i.filename)
# The only entry either payload shares with another merged jar is the
# manifest (the shadow jar's own) — never drop or replace it.
old_names.discard(MANIFEST)
new_entries.pop(MANIFEST, None)
drop = old_names - set(new_entries)
add = set(new_entries) - old_names
replace = old_names & set(new_entries)
print(f"payload swap: dropping {len(drop)} stale entries, adding {len(add)} new, replacing {len(replace)}")

with zipfile.ZipFile(orig) as zin:
    kept = []
    old_zip_info = None
    for i in zin.infolist():
        # Drop the old tooling-api payload (except the manifest), the
        # old embedded distribution, and this module's own classes.
        if i.filename in old_names:
            continue
        if i.filename == OLD_ZIP:
            old_zip_info = i
            continue
        if (i.filename == PKG or i.filename.startswith(PKG)) and i.filename != PKG:
            continue
        if i.filename == MODULE:
            continue
        kept.append((i, zin.read(i.filename)))
kept_names = {i.filename for i, _ in kept}
# Fresh classes get a fixed timestamp, so the rebuilt jar is reproducible.
# These are the OBFUSCATED driver classes (ProGuard output); the
# manifest ProGuard writes is dropped — the shadow jar keeps its own.
new_items = []
with zipfile.ZipFile(obfuscated) as zob:
    for info in zob.infolist():
        if info.filename == MANIFEST:
            continue
        new_items.append((info, zob.read(info.filename)))
if MODULE not in {i.filename for i, _ in new_items}:
    mod_path = os.path.join(classes_dir, MODULE)
    if os.path.isfile(mod_path):
        zi = zipfile.ZipInfo(MODULE, date_time=(1980, 1, 1, 0, 0, 0))
        zi.compress_type = zipfile.ZIP_DEFLATED
        zi.external_attr = 0o644 << 16
        new_items.append((zi, open(mod_path, "rb").read()))
# Tooling-api entries keep the ZipInfo they ship with (the shadow
# plugin embeds dependency entries as published).
for name in sorted(new_entries):
    info, data = new_entries[name]
    new_items.append((info, data))
# The embedded distribution is the downloaded zip FILE itself (its
# name is the resource name); keep the old entry's metadata (date,
# compression, attrs) so the entry looks like the shadow build made it.
assert old_zip_info is not None, f"old embedded {OLD_ZIP} not found in shipped jar"
zip_info = zipfile.ZipInfo(NEW_ZIP, date_time=old_zip_info.date_time)
zip_info.compress_type = old_zip_info.compress_type
zip_info.external_attr = old_zip_info.external_attr
zip_info.create_system = old_zip_info.create_system
new_items.append((zip_info, open(embedded_zip, "rb").read()))
# Add directory entries for new tooling-api paths that lack them.
for name in sorted(new_entries):
    parts = name.split("/")[:-1]
    for k in range(1, len(parts) + 1):
        d = "/".join(parts[:k]) + "/"
        if d not in kept_names and d not in {i.filename for i, _ in new_items}:
            new_items.append((zipfile.ZipInfo(d, date_time=(1980, 1, 1, 0, 0, 0)), b""))
with zipfile.ZipFile(new, "w", zipfile.ZIP_DEFLATED) as zout:
    seen = set()
    for info, data in kept:
        assert info.filename not in seen, f"duplicate entry kept: {info.filename}"
        seen.add(info.filename)
        zout.writestr(info, data)
    for info, data in new_items:
        assert info.filename not in seen, f"duplicate entry added: {info.filename} (collides with a kept entry — check the overlap)"
        seen.add(info.filename)
        zout.writestr(info, data)
print(f"kept {len(kept)} entries, added {len(new_items)} new/changed entries")
PYEOF
echo "rebuilt jar: $(du -h "$WORK/new.jar" | cut -f1) bytes: $(wc -c < "$WORK/new.jar" | tr -d ' ')"
cp "$WORK/new.jar" "$OUT_JAR"
ls -la "$OUT_JAR"

echo "=== signing ==="
# Shade first, sign last (docs/jar-security.md: jarsigner is
# provenance, not enforcement — the Go-side manifest check is).
# Fails loudly when the TSA is unreachable: never ship unsigned.
jarsec_sign_jar "$OUT_JAR"

echo "=== smoke check ==="
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR" com.riaddeveloper.aixfy.gradlepackage.MainKt >/dev/null \
  || { echo "SMOKE FAIL: MainKt class not found in rebuilt jar"; exit 1; }
echo "MainKt class OK"
# jarsigner provenance: the shipped jar must carry a valid signature.
jarsec_verify_jar "$OUT_JAR"
# The embedded distribution must be the new one (and the old one gone),
# the tooling-api pom.properties must name the new version.
# (List to a file first: `unzip -l | grep -q` on a 3,700-entry jar
# lets grep exit early, unzip dies with SIGPIPE, and pipefail turns
# that into a failure even though the entry is there.)
# (The old check also grepped javap for listEmbeddedGradleDistributions;
# ProGuard renames it now — the missing-resource run below exercises
# it at runtime instead.)
unzip -l "$OUT_JAR" > "$WORK/jar-list.txt"
grep -q "gradle-$GRADLE_VERSION-bin.zip" "$WORK/jar-list.txt" \
  || { echo "SMOKE FAIL: embedded gradle-$GRADLE_VERSION-bin.zip missing"; exit 1; }
# Same-version rebuilds (PREV == GRADLE) legitimately embed the same zip
# the new build needs, so the old-zip check only applies on a version bump.
if [ "$PREV_VERSION" != "$GRADLE_VERSION" ]; then
  grep -q "gradle-$PREV_VERSION-bin.zip" "$WORK/jar-list.txt" \
    && { echo "SMOKE FAIL: old gradle-$PREV_VERSION-bin.zip still embedded"; exit 1; }
fi
unzip -p "$OUT_JAR" META-INF/maven/org.gradle/gradle-tooling-api/pom.properties | grep -q "version=$GRADLE_VERSION" \
  || { echo "SMOKE FAIL: tooling-api pom.properties does not say $GRADLE_VERSION"; exit 1; }
echo "embedded distribution + tooling-api $GRADLE_VERSION OK"
# The jar refuses to run without a per-spawn token, so mint one for
# the smoke runs and pass it on FD 3 (the Linux channel the Go tool
# uses). The token is captured into a variable, never echoed.
SMOKE_TOKEN="$(jarsec_mint_token gradle-package)"
# An unknown flag must now fail fast (before any extraction happens).
# (Capture to a file first: the JVM exits 1 by design, and with
# pipefail a `java ... | grep -q` pipeline reports that 1 even when
# grep matched.)
java -jar "$OUT_JAR" -p "$WORK/smoke-proj" --bogus-flag printDependencyPaths > "$WORK/unknown-flag.log" 2>&1 3<<<"$SMOKE_TOKEN" || true
if grep -q "unknown flag" "$WORK/unknown-flag.log"; then
  echo "unknown-flag failure OK"
else
  echo "SMOKE FAIL: unknown flag did not fail fast"; cat "$WORK/unknown-flag.log"; exit 1
fi
# A missing distribution must name the embedded one(s) in the error.
# (The project dir must exist: main() checks it before extracting.)
mkdir -p "$WORK/smoke-proj"
java -jar "$OUT_JAR" -p "$WORK/smoke-proj" -v 9.9.9 printDependencyPaths > "$WORK/missing-dist.log" 2>&1 3<<<"$SMOKE_TOKEN" || true
if grep -q "gradle-$GRADLE_VERSION-bin.zip" "$WORK/missing-dist.log"; then
  echo "missing-resource error lists embedded distributions OK"
else
  echo "SMOKE FAIL: missing-resource error does not list embedded distributions"; cat "$WORK/missing-dist.log"; exit 1
fi
# No-token refusal: the same unknown-flag run without a token must
# fail on the token gate, not on the flag.
if java -jar "$OUT_JAR" -p "$WORK/smoke-proj" --bogus-flag printDependencyPaths > "$WORK/no-token.log" 2>&1; then
  echo "SMOKE FAIL: launcher ran without a token (expected refusal)"
  exit 1
fi
grep -q "refusing to run" "$WORK/no-token.log" \
  || { echo "SMOKE FAIL: launcher failure did not name the token refusal"; cat "$WORK/no-token.log"; exit 1; }
echo "no-token refusal OK"
# Embedded mode (Android path): Gradle runs in the launcher JVM,
# no daemon. A trivial task in a throwaway project with its own
# Gradle user home (so the distribution extracts there, never into
# the real ~/.aixfy-gradle). The run must EXIT — an embedded build
# leaves non-daemon threads behind, and the launcher's explicit
# exitProcess(0) is what ends it; timeout turns a hang into a
# smoke failure instead of a stuck rebuild.
mkdir -p "$WORK/embedded-proj"
cat > "$WORK/embedded-proj/settings.gradle" <<'EOF'
rootProject.name = 'embedded-smoke'
EOF
cat > "$WORK/embedded-proj/build.gradle" <<'EOF'
task helloEmbedded { doLast { println 'HELLO-EMBEDDED-OK' } }
EOF
if ! timeout 600 java -Dorg.gradle.native=false -Xmx1g -jar "$OUT_JAR" -p "$WORK/embedded-proj" -g "$WORK/embedded-home" --embedded helloEmbedded > "$WORK/embedded.log" 2>&1 3<<<"$SMOKE_TOKEN"; then
  echo "SMOKE FAIL: embedded run failed or hung"; cat "$WORK/embedded.log"; exit 1
fi
grep -q "HELLO-EMBEDDED-OK" "$WORK/embedded.log" \
  || { echo "SMOKE FAIL: embedded run did not execute the task"; cat "$WORK/embedded.log"; exit 1; }
grep -q "in-process (embedded, no daemon)" "$WORK/embedded.log" \
  || { echo "SMOKE FAIL: embedded run did not announce in-process mode"; cat "$WORK/embedded.log"; exit 1; }
if [ -d "$WORK/embedded-home/daemon" ]; then
  echo "SMOKE FAIL: embedded run created a daemon dir"; ls "$WORK/embedded-home"; exit 1
fi
echo "embedded in-process run OK (no daemon, clean exit)"
echo "smoke check passed"
