#!/bin/bash
# Manual rebuild of the Gradle launcher jar (lib/tools/aixfy-gradle-9.9.2.jar)
# without Gradle (Gradle daemon TCP is blocked by the sandbox runtime).
# Mirrors aixfy-gradle-package/build.gradle.kts (kotlinc, jvmToolchain 11,
# shadowJar of gradle-tooling-api + slf4j-simple + stdlib, embedding the
# gradle-9.9.2-bin.zip resource).
#
# Method: surgical replacement. The shipped jar is a ~140 MB shadow jar
# whose dependency merges come from the Gradle shadow plugin, and the
# plugin itself cannot resolve in this sandbox (Gradle Central is
# unreachable from Java here), so re-running the real shadowJar build
# is not an option. Instead this script starts from the previous
# shipped jar (9.9.1) and swaps exactly the parts that changed with
# the Gradle version:
#   1. the gradle-tooling-api payload (2,394 entries in 9.9.2): every
#      entry of the old tooling-api jar is dropped, every entry of the
#      new one is added. Safe because the shadow build does no
#      relocation, and the ONLY entry the tooling-api shares with any
#      other merged jar (kotlin-stdlib, slf4j-simple, slf4j-api) is
#      META-INF/MANIFEST.MF, which is the shadow jar's own manifest
#      and is never touched. The 9.9.1 -> 9.9.2 tooling-api POMs
#      differ only in the version number (sole dependency slf4j-api
#      2.0.17 in both), so no transitive jar is added or lost.
#   2. the embedded distribution: gradle-9.9.1-bin.zip out,
#      gradle-9.9.2-bin.zip in (SHA-256 verified against the checksum
#      published by services.gradle.org).
#   3. this module's own classes + .kotlin_module, freshly compiled
#      with kotlinc against the new tooling-api (Main.kt's default
#      version is 9.9.2).
# Everything else — kotlin-stdlib 1.9.24, slf4j-simple 1.7.36,
# slf4j-api 2.0.17, the manifest — is byte-identical to the shipped
# jar, because those versions did not change.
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

GRADLE_VERSION="9.9.2"
PREV_VERSION="9.9.1"
# SHA-1 of gradle-tooling-api-$GRADLE_VERSION.jar as published on
# repo.gradle.org (Gradle's own repo; the artifact is NOT on Maven
# Central). Verify with: sha1sum <jar> (the .sha1 file beside it on
# the repo carries the bare hash, no filename).
TOOLING_API_SHA1="5a34432c70ccca685eba009056adb30b7882d2a2"
# SHA-256 of gradle-$GRADLE_VERSION-bin.zip as published by
# https://services.gradle.org/distributions/ (checksumUrl beside it).
GRADLE_ZIP_SHA256="971fcd7150ca4ba04852c0b2ca0d2d0ab9468e14b03473eab19528809914c76b"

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
SLF4J_SIMPLE=$(find_jar "slf4j-simple-1.7.36.jar")
TROVE=$(find_jar "trove4j-1.0.20200330.jar")
ANNOT=$(find_jar "annotations-13.0.jar")
SCRIPT_RT=$(find_jar "kotlin-script-runtime-1.9.24.jar")
# The old tooling-api jar (entry set to drop) comes from the Gradle cache.
OLD_TOOLING_API=$(find_jar "gradle-tooling-api-$PREV_VERSION.jar")

for j in "$KOTLINC" "$STDLIB" "$SLF4J_SIMPLE" "$TROVE" "$ANNOT" "$SCRIPT_RT" "$OLD_TOOLING_API"; do
  [ -f "$j" ] || { echo "MISSING: $j"; exit 1; }
done
echo "all jars found (old tooling-api: $OLD_TOOLING_API)"

# The new tooling-api jar is not in the Gradle cache (only $PREV_VERSION
# is) and is not on Maven Central — download it from Gradle's own repo
# and verify its SHA-1 before trusting it.
TOOLING_API="$WORK/gradle-tooling-api-$GRADLE_VERSION.jar"
curl -sL -o "$TOOLING_API" "https://repo.gradle.org/gradle/libs-releases/org/gradle/gradle-tooling-api/$GRADLE_VERSION/gradle-tooling-api-$GRADLE_VERSION.jar"
[ -s "$TOOLING_API" ] || { echo "MISSING: download of gradle-tooling-api-$GRADLE_VERSION.jar failed"; exit 1; }
GOT_SHA1=$(sha1sum "$TOOLING_API" | cut -d' ' -f1)
[ "$GOT_SHA1" = "$TOOLING_API_SHA1" ] || { echo "SHA1 MISMATCH for gradle-tooling-api-$GRADLE_VERSION.jar: got $GOT_SHA1, want $TOOLING_API_SHA1"; exit 1; }
echo "tooling-api $GRADLE_VERSION downloaded, SHA-1 OK"

# The embedded distribution comes from the LFS-tracked resource in the
# package (already replaced by hand with the new zip); verify its
# SHA-256 here so a bad resource can never be baked into the jar.
EMBEDDED_ZIP="$PROJ/src/main/resources/gradle-$GRADLE_VERSION-bin.zip"
[ -f "$EMBEDDED_ZIP" ] || { echo "MISSING: $EMBEDDED_ZIP (replace the LFS resource first)"; exit 1; }
GOT_SHA256=$(sha256sum "$EMBEDDED_ZIP" | cut -d' ' -f1)
[ "$GOT_SHA256" = "$GRADLE_ZIP_SHA256" ] || { echo "SHA256 MISMATCH for gradle-$GRADLE_VERSION-bin.zip: got $GOT_SHA256, want $GRADLE_ZIP_SHA256"; exit 1; }
echo "embedded distribution SHA-256 OK"

CP="$TOOLING_API:$SLF4J_SIMPLE:$STDLIB"

echo "=== compiling ==="
# shellcheck disable=SC2046
java -cp "$KOTLINC:$STDLIB:$TROVE:$SCRIPT_RT:$ANNOT" org.jetbrains.kotlin.cli.jvm.K2JVMCompiler \
  -cp "$CP" -d "$WORK/classes" -jvm-target 11 -module-name aixfy-gradle-package \
  $(find "$PROJ/src/main/kotlin" -name '*.kt' | sort)
echo "compile OK: $(find "$WORK/classes" -name '*.class' | wc -l) classes"

BASE_JAR="$REPO_ROOT/lib/tools/aixfy-gradle-$PREV_VERSION.jar"
OUT_JAR="$REPO_ROOT/lib/tools/aixfy-gradle-$GRADLE_VERSION.jar"
[ -f "$BASE_JAR" ] || { echo "MISSING shipped jar to patch: $BASE_JAR"; exit 1; }
cp "$BASE_JAR" "$WORK/orig.jar"

echo "=== swapping tooling-api payload + embedded distribution + module classes ==="
python3 - "$WORK/orig.jar" "$WORK/new.jar" "$WORK/classes" "$OLD_TOOLING_API" "$TOOLING_API" "$EMBEDDED_ZIP" "$PREV_VERSION" "$GRADLE_VERSION" <<'PYEOF'
import os, sys, zipfile
orig, new, classes_dir, old_tapi, new_tapi, embedded_zip, prev_ver, ver = sys.argv[1:9]
PKG = "com/riaddeveloper/aixfy/gradlepackage/"
MODULE = "META-INF/aixfy-gradle-package.kotlin_module"
MANIFEST = "META-INF/MANIFEST.MF"
OLD_ZIP = f"gradle-{prev_ver}-bin.zip"
NEW_ZIP = f"gradle-{ver}-bin.zip"

with zipfile.ZipFile(old_tapi) as z:
    old_names = {i.filename for i in z.infolist() if not i.is_dir()}
with zipfile.ZipFile(new_tapi) as z:
    new_entries = {i.filename: (i, z.read(i.filename)) for i in z.infolist() if not i.is_dir()}
# The only entry the tooling-api shares with another merged jar is the
# manifest (the shadow jar's own) — never drop or replace it.
old_names.discard(MANIFEST)
new_entries.pop(MANIFEST, None)
drop = old_names - set(new_entries)
add = set(new_entries) - old_names
replace = old_names & set(new_entries)
print(f"tooling-api: dropping {len(drop)} stale entries, adding {len(add)} new, replacing {len(replace)}")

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
new_items = []
for root, dirs, files in os.walk(classes_dir):
    dirs.sort()
    for f in sorted(files):
        path = os.path.join(root, f)
        arc = os.path.relpath(path, classes_dir).replace(os.sep, "/")
        zi = zipfile.ZipInfo(arc, date_time=(1980, 1, 1, 0, 0, 0))
        zi.compress_type = zipfile.ZIP_DEFLATED
        zi.external_attr = 0o644 << 16
        new_items.append((zi, open(path, "rb").read()))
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
echo "rebuilt jar: $(du -h "$WORK/new.jar" | cut -f1) bytes: $(stat -c %s "$WORK/new.jar")"
cp "$WORK/new.jar" "$OUT_JAR"
ls -la "$OUT_JAR"

echo "=== smoke check ==="
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR" com.riaddeveloper.aixfy.gradlepackage.MainKt >/dev/null \
  || { echo "SMOKE FAIL: MainKt class not found in rebuilt jar"; exit 1; }
echo "MainKt class OK"
# The embedded distribution must be the new one (and the old one gone),
# the tooling-api pom.properties must name the new version, and the new
# listEmbeddedGradleDistributions function must be in the class.
# (List to a file first: `unzip -l | grep -q` on a 3,700-entry jar
# lets grep exit early, unzip dies with SIGPIPE, and pipefail turns
# that into a failure even though the entry is there.)
unzip -l "$OUT_JAR" > "$WORK/jar-list.txt"
grep -q "gradle-$GRADLE_VERSION-bin.zip" "$WORK/jar-list.txt" \
  || { echo "SMOKE FAIL: embedded gradle-$GRADLE_VERSION-bin.zip missing"; exit 1; }
grep -q "gradle-$PREV_VERSION-bin.zip" "$WORK/jar-list.txt" \
  && { echo "SMOKE FAIL: old gradle-$PREV_VERSION-bin.zip still embedded"; exit 1; }
unzip -p "$OUT_JAR" META-INF/maven/org.gradle/gradle-tooling-api/pom.properties | grep -q "version=$GRADLE_VERSION" \
  || { echo "SMOKE FAIL: tooling-api pom.properties does not say $GRADLE_VERSION"; exit 1; }
"$JAVA_HOME/bin/javap" -cp "$OUT_JAR" com.riaddeveloper.aixfy.gradlepackage.MainKt | grep -q "listEmbeddedGradleDistributions" \
  || { echo "SMOKE FAIL: listEmbeddedGradleDistributions not in rebuilt MainKt"; exit 1; }
echo "embedded distribution + tooling-api $GRADLE_VERSION + new function OK"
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
if grep -q "gradle-$GRADLE_VERSION-bin.zip" "$WORK/missing-dist.log"; then
  echo "missing-resource error lists embedded distributions OK"
else
  echo "SMOKE FAIL: missing-resource error does not list embedded distributions"; cat "$WORK/missing-dist.log"; exit 1
fi
echo "smoke check passed"
