#!/usr/bin/env bash
# Rebuild tools/jetifier.jar from Google's official Jetifier 1.0.0-beta10
# standalone distribution, with its ASM 8.0.1 replaced by ASM 9.11.1.
#
# Why this exists (2026-11-19): the jetifier.jar previously shipped in
# lib/tools was an older Jetifier whose bundled ASM was ASM 6 (Opcodes max
# ASM6 / V9), so its ClassReader rejected any class file newer than Java 9
# (major version 53) with:
#   java.lang.IllegalArgumentException
#       at org.objectweb.asm.ClassReader.<init>(ClassReader.java:160)
# Jetifier walks every nested archive, including lint.jar inside an AAR, and
# androidx.activity:activity:1.6.0 ships lint classes compiled to Java 11
# (major 55) — so `aixfy jetify` crashed on stock DepTest before rewriting
# anything. Jetifier standalone is frozen at 1.0.0-beta10 (Sep 2020, the
# latest release; there is no newer one), and beta10 as Google ships it
# bundles ASM 8.0.1, which caps at Java 14 (major 58). AndroidX lint
# classes are already compiled with newer JDKs than that, so this script
# swaps in ASM 9.11.1 (parses class files up to at least major 71) instead. That swap is safe:
# the Jetifier processor only uses the stable ASM surface — ClassReader,
# ClassWriter, ClassVisitor and commons ClassRemapper — which is unchanged
# between ASM 8 and ASM 9, and ASM 9's ClassVisitor still accepts the ASM8
# api constant the processor passes.
#
# What it builds: a single fat jar with
# Main-Class: com.android.tools.build.jetifier.standalone.Main
# so the Go code can keep running `java -jar tools/jetifier.jar -i -o`.
# Contents (all from Maven Central / dl.google.com, hashes verified below):
#   jetifier-standalone 1.0.0-beta10  (Main + TopOfTreeBuilder)
#   jetifier-processor   1.0.0-beta10
#   jetifier-core        1.0.0-beta10
#   asm, asm-tree, asm-util, asm-commons, asm-analysis  9.11.1
#   gson 2.8.0, kotlin-stdlib 1.3.71 (+ common), jdom2 2.0.6,
#   commons-cli 1.3.1, annotations 13.0
#
# Usage (run from the repo root):
#   scripts/rebuild-jetifier-jar.sh [--out tools/jetifier.jar]
# Requires: curl, unzip, sha1sum/sha256sum (or shasum on macOS), python3, JDK `jar` on PATH.
set -euo pipefail

OUT="tools/jetifier.jar"
if [[ "${1:-}" == "--out" ]]; then OUT="${2:?}"; fi
# Resolve the output path before changing directory.
ABS_OUT="$(cd "$(dirname "$OUT")" && pwd)/$(basename "$OUT")"

JETIFIER_ZIP_URL="https://dl.google.com/dl/android/studio/jetifier-zips/1.0.0-beta10/jetifier-standalone.zip"
JETIFIER_ZIP_SHA256="38186db9c9d1b745890b3d35c0667da1cac146ceb3c26aae5bf0802119472c1b"
MAVEN_CENTRAL="https://repo1.maven.org/maven2/org/ow2/asm"
ASM_VERSION="9.11.1"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
cd "$WORK"

echo "== downloading Jetifier standalone 1.0.0-beta10 =="
curl -fsSL --max-time 120 -o jetifier-standalone.zip "$JETIFIER_ZIP_URL"
# Portable hash check: macOS ships shasum, not sha256sum.
if command -v sha256sum >/dev/null 2>&1; then echo "$JETIFIER_ZIP_SHA256  jetifier-standalone.zip" | sha256sum -c -; else echo "$JETIFIER_ZIP_SHA256  jetifier-standalone.zip" | shasum -a 256 -c -; fi

echo "== downloading ASM $ASM_VERSION (sha1 verified against Maven Central) =="
for art in asm asm-tree asm-util asm-commons asm-analysis; do
    curl -fsSL --max-time 60 -o "$art-$ASM_VERSION.jar" \
        "$MAVEN_CENTRAL/$art/$ASM_VERSION/$art-$ASM_VERSION.jar"
    expect="$(curl -fsSL --max-time 60 \
        "$MAVEN_CENTRAL/$art/$ASM_VERSION/$art-$ASM_VERSION.jar.sha1")"
    if command -v sha1sum >/dev/null 2>&1; then echo "$expect  $art-$ASM_VERSION.jar" | sha1sum -c -; else echo "$expect  $art-$ASM_VERSION.jar" | shasum -a 1 -c -; fi
done

echo "== merging into one fat jar =="
unzip -q -o jetifier-standalone.zip "jetifier-standalone/lib/*"
python3 - "$WORK" "$ABS_OUT" <<'PYEOF'
import hashlib, os, sys, zipfile

work, out = sys.argv[1], sys.argv[2]
# Order matters only if two jars contribute the same path with identical
# bytes (e.g. kotlin-stdlib vs kotlin-stdlib-common metadata); any path
# contributed with DIFFERENT bytes aborts the build so the conflict is
# seen instead of silently picking a winner.
jars = [
    "jetifier-standalone/lib/jetifier-standalone.jar",
    "jetifier-standalone/lib/jetifier-processor-1.0.0-beta10.jar",
    "jetifier-standalone/lib/jetifier-core-1.0.0-beta10.jar",
    "asm-9.11.1.jar", "asm-tree-9.11.1.jar", "asm-util-9.11.1.jar",
    "asm-commons-9.11.1.jar", "asm-analysis-9.11.1.jar",
    "jetifier-standalone/lib/gson-2.8.0.jar",
    "jetifier-standalone/lib/kotlin-stdlib-1.3.71.jar",
    "jetifier-standalone/lib/kotlin-stdlib-common-1.3.71.jar",
    "jetifier-standalone/lib/jdom2-2.0.6.jar",
    "jetifier-standalone/lib/commons-cli-1.3.1.jar",
    "jetifier-standalone/lib/annotations-13.0.jar",
]
skip_suffixes = (".SF", ".DSA", ".RSA")
# License/notice metadata: several component jars ship their own
# META-INF/LICENSE.txt / NOTICE.txt with different text. They are not
# code; keep the first copy and ignore later ones.
keep_first_meta = {"META-INF/LICENSE.txt", "META-INF/NOTICE.txt",
                   "META-INF/LICENSE", "META-INF/NOTICE"}
entries = {}  # path -> (sha256, source jar)
blobs = {}
for jar in jars:
    with zipfile.ZipFile(os.path.join(work, jar)) as zf:
        for info in zf.infolist():
            name = info.filename
            if info.is_dir():
                continue
            if name == "META-INF/MANIFEST.MF":
                continue
            if name.startswith("META-INF/") and name.upper().endswith(skip_suffixes):
                continue
            # JPMS module descriptors: each component jar declares its own
            # module (org.objectweb.asm, org.objectweb.asm.tree, ...), and
            # a fat jar run on the classpath (java -jar) can carry at most
            # one module-info.class — which the classpath ignores anyway.
            # Drop them all instead of letting one module win by accident.
            if name == "module-info.class":
                continue
            if name in keep_first_meta and name in entries:
                continue
            data = zf.read(name)
            digest = hashlib.sha256(data).hexdigest()
            if name in entries:
                if entries[name][0] != digest:
                    print(f"CONFLICT: {name} differs between "
                          f"{entries[name][1]} and {jar}", file=sys.stderr)
                    sys.exit(1)
                continue  # identical duplicate: keep the first copy
            entries[name] = (digest, jar)
            blobs[name] = data

manifest = ("Manifest-Version: 1.0\n"
            "Main-Class: com.android.tools.build.jetifier.standalone.Main\n").encode()
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as zf:
    zf.writestr("META-INF/MANIFEST.MF", manifest)
    for name in sorted(blobs):
        zf.writestr(name, blobs[name])
print(f"wrote {out}: {len(blobs)} entries")
PYEOF

ls -lh "$ABS_OUT"
unzip -l "$ABS_OUT" | grep 'jetifier/standalone/Main.class'
echo "OK: rebuilt $OUT"
