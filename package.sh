#!/bin/bash
set -euo pipefail

echo "============================================================"
echo "  Aixfy Go CLI - Packaging Tool (macOS / Linux)"
echo "============================================================"
echo

# The repo root is this script's own directory: build and package
# from there, not from the caller's working directory (C8R5-03).
# Invoked from anywhere else the go build below failed at once
# with "go.mod file not found", even though every other path in
# this script is already absolute.
AIXFY_HOME="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DIST_DIR="$AIXFY_HOME/dist"
cd "$AIXFY_HOME"

# 1. Build executable
echo "==> Compiling Go executable..."
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o aixfy main.go

# 2. Structure dist folder
echo "==> Structuring dist/ directory..."
if [ -d "$DIST_DIR" ]; then
    rm -rf "$DIST_DIR"
fi
mkdir -p "$DIST_DIR"

# Copy executable and default files
mv aixfy "$DIST_DIR/"

if [ -f "$AIXFY_HOME/icon.png" ]; then
    cp "$AIXFY_HOME/icon.png" "$DIST_DIR/"
else
    echo "[WARNING] Default icon.png not found at $AIXFY_HOME/icon.png"
fi

# 3. Rebuild the bundled Kotlin tools so dist/ ships fresh jars.
# (package.bat does the same steps; this rebuilds the annotation
# processor, the desugarer, the relocator and the Gradle launcher,
# whose jars live in tools/.)
# Uses the Gradle wrapper of each module; needs network on first run.
# A failed Gradle rebuild FAILS the run: keeping the existing jar and
# printing [SUCCESS] shipped a stale jar as if freshly built. The
# manual scripts/rebuild-*.sh scripts exist for environments where
# Gradle cannot run — rebuild the failed jar with the matching one,
# then re-run package.sh.
GRADLE_FAILED=0
GRADLE_FAILED_LIST=""
note_gradle_failed() { # <jar> <reason>
    echo "[ERROR] Gradle rebuild failed for $1: $2"
    GRADLE_FAILED=1
    GRADLE_FAILED_LIST="$GRADLE_FAILED_LIST $1"
}

GRADLEW="$AIXFY_HOME/aixfy-annotation-processor/gradlew"
if [ -f "$GRADLEW" ]; then
    echo "==> Rebuilding annotation processor jar..."
    if ! (cd "$AIXFY_HOME/aixfy-annotation-processor" && ./gradlew copyProcessorJar --no-daemon -q); then
        note_gradle_failed "tools/aixfy-processor.jar" "gradlew copyProcessorJar failed"
    fi
else
    note_gradle_failed "tools/aixfy-processor.jar" "gradlew not found in aixfy-annotation-processor"
fi

DESUGAR_GRADLEW="$AIXFY_HOME/aixfy-desugar-core/gradlew"
if [ -f "$DESUGAR_GRADLEW" ]; then
    echo "==> Rebuilding desugar jar..."
    if ! (cd "$AIXFY_HOME/aixfy-desugar-core" && ./gradlew copyDesugarJar --no-daemon -q); then
        note_gradle_failed "tools/aixfy-desugar.jar" "gradlew copyDesugarJar failed"
    fi
else
    note_gradle_failed "tools/aixfy-desugar.jar" "gradlew not found in aixfy-desugar-core"
fi

RELOCATOR_GRADLEW="$AIXFY_HOME/aixfy-relocator/gradlew"
if [ -f "$RELOCATOR_GRADLEW" ]; then
    echo "==> Rebuilding relocator jar..."
    if ! (cd "$AIXFY_HOME/aixfy-relocator" && ./gradlew copyRelocatorJar --no-daemon -q); then
        note_gradle_failed "tools/aixfy-relocator.jar" "gradlew copyRelocatorJar failed"
    fi
else
    note_gradle_failed "tools/aixfy-relocator.jar" "gradlew not found in aixfy-relocator"
fi

GRADLE_PKG_GRADLEW="$AIXFY_HOME/aixfy-gradle-package/gradlew"
if [ -f "$GRADLE_PKG_GRADLEW" ]; then
    echo "==> Rebuilding Gradle launcher jar..."
    if ! (cd "$AIXFY_HOME/aixfy-gradle-package" && ./gradlew shadowJar --no-daemon -q); then
        note_gradle_failed "tools/aixfy-gradle-9.9.4.jar" "gradlew shadowJar failed"
    fi
else
    note_gradle_failed "tools/aixfy-gradle-9.9.4.jar" "gradlew not found in aixfy-gradle-package"
fi

AIXFYC_GRADLEW="$AIXFY_HOME/aixfy-kotlin-compiler/gradlew"
if [ -f "$AIXFYC_GRADLEW" ]; then
    echo "==> Compiling and packaging custom AixfyC compiler driver..."
    if (cd "$AIXFY_HOME/aixfy-kotlin-compiler" && ./gradlew clean jar copyEngineJars --no-daemon -q); then
    mkdir -p "$AIXFY_HOME/compilers/kotlin-compiler"
    # Verify the freshly built jar exists BEFORE deleting the old one:
    # if the Gradle build produced nothing (rename/failure), deleting
    # first would leave compilers/ with no kotlin-compiler jar at all.
    NEW_JARS=( "$AIXFY_HOME/aixfy-kotlin-compiler/build/libs/kotlin-compiler-"*.jar )
    if [ ! -f "${NEW_JARS[0]}" ]; then
        echo "[ERROR] No kotlin-compiler-*.jar found in build output."
        exit 1
    fi
    # Delete any stale versioned jars so only the freshly built one remains
    rm -f "$AIXFY_HOME/compilers/kotlin-compiler/kotlin-compiler-"*.jar
    # Copy the newly built driver jar (Gradle names it based on archiveVersion in build.gradle.kts);
    # the unsigned engine jars were copied into compilers/kotlin-compiler/engine/ by copyEngineJars.
    for f in "${NEW_JARS[@]}"; do
        cp "$f" "$AIXFY_HOME/compilers/kotlin-compiler/"
        echo "==> Installed: $(basename "$f")"
    done
    if ! ls "$AIXFY_HOME/compilers/kotlin-compiler/kotlin-compiler-"*.jar >/dev/null 2>&1; then
        echo "[ERROR] Failed to install kotlin-compiler jar into compilers/kotlin-compiler."
        exit 1
    fi
    else
        note_gradle_failed "compilers/kotlin-compiler/kotlin-compiler-*.jar" "gradlew clean jar copyEngineJars failed"
    fi
else
    # Same failure as the other four rebuilds above: no gradlew
    # means no rebuild, and a stale jar must not ship as SUCCESS.
    note_gradle_failed "compilers/kotlin-compiler/kotlin-compiler-*.jar" "gradlew not found in aixfy-kotlin-compiler"
fi

# No stale jars ship as SUCCESS: if any rebuild failed, stop here —
# before the tool tree is copied into dist/ — with the full list.
# Rebuild the failed jars with the matching scripts/rebuild-*.sh
# scripts (or fix Gradle) and re-run package.sh.
if [ "$GRADLE_FAILED" -ne 0 ]; then
    echo "[ERROR] Packaging aborted: Gradle rebuild failed for:$GRADLE_FAILED_LIST"
    echo "[ERROR] dist/ was NOT packaged with fresh jars."
    exit 1
fi

# The Gradle launcher jar is a Git LFS file: a fresh clone without
# `git lfs pull` only has a 134-byte pointer for it — fail fast instead
# of shipping the pointer in dist/ (same guard as scripts/release.sh).
GRADLE_JAR="$AIXFY_HOME/tools/aixfy-gradle-9.9.4.jar"
if [ -f "$GRADLE_JAR" ]; then
    if [ "$(wc -c < "$GRADLE_JAR" | tr -d ' ')" -le 1000 ]; then
        echo "Error: $GRADLE_JAR is an LFS pointer, not the real jar. Run 'git lfs pull' first."
        exit 1
    fi
else
    echo "Error: $GRADLE_JAR not found — cannot package. Run 'git lfs pull' first."
    exit 1
fi

# 4. Copy the tool tree from the project root: exactly the five
# managed dirs (platform/, runtime/, compilers/, optimizers/,
# tools/). dependencies/ and cache/ are machine-local user data
# (the dependency store, rebuilt by `aixfy sync`, and the CacheBox
# indexes) — they live at the root next to the tool dirs but must
# never ship in dist/.
echo "==> Bundling local compilers and libraries..."
for tool_dir in platform runtime compilers optimizers tools; do
    if [ -d "$AIXFY_HOME/$tool_dir" ]; then
        cp -R "$AIXFY_HOME/$tool_dir" "$DIST_DIR/"
    else
        echo "[WARNING] tool directory not found at $AIXFY_HOME/$tool_dir"
    fi
done

# 5. Smoke test: the built executable and every jar the Go code resolves must exist in dist/
echo "==> Verifying packaged tools..."
MISSING=0
for jar in \
    "aixfy" \
    "tools/aixfy-processor.jar" \
    "tools/aixfy-desugar.jar" \
    "tools/aixfy-category-check.jar" \
    "tools/desugar_jdk_libs-2.1.5.jar" \
    "tools/desugar_jdk_libs_configuration-2.1.5.jar" \
    "tools/aixfy-relocator.jar" \
    "tools/aixfy-gradle-9.9.4.jar" \
    "optimizers/r8/d8.jar" \
    "tools/jetifier.jar" \
    "tools/asm-9.11.1.jar" \
    "optimizers/proguard/proguard-7.10.0.jar" \
    "tools/rt.jar" \
    "platform/android-36/android.jar" ; do
    if [ ! -f "$DIST_DIR/$jar" ]; then
        echo "[ERROR] Missing in dist: $jar"
        MISSING=1
    fi
done
# The kotlin-compiler jar is checked by glob, not by versioned
# name: the version lives in one place (the build output) and a
# hardcoded name drifted after the Phase 4 bump to 2.4.21 — the
# .bat kept demanding 1.9.24 and failed every Windows package run
# at the last step. Keep both scripts globbing it.
if ! ls "$DIST_DIR/compilers/kotlin-compiler/"kotlin-compiler-*.jar >/dev/null 2>&1; then
    echo "[ERROR] Missing in dist: compilers/kotlin-compiler/kotlin-compiler-*.jar"
    MISSING=1
fi
# Split layout: the unsigned JetBrains engine jars beside the
# driver — a dist without them cannot compile Kotlin at all.
for engine_jar in kotlin-compiler-embeddable-2.4.21.jar kotlin-annotation-processing-embeddable-2.4.21.jar kotlin-stdlib-2.4.21.jar kotlin-reflect-2.4.21.jar kotlin-daemon-embeddable-2.4.21.jar kotlin-script-runtime-2.4.21.jar kotlinx-coroutines-core-jvm-1.8.0.jar trove4j-1.0.20200330.jar annotations-13.0.jar; do
    if [ ! -f "$DIST_DIR/compilers/kotlin-compiler/engine/$engine_jar" ]; then
        echo "[ERROR] Missing in dist: compilers/kotlin-compiler/engine/$engine_jar (rebuild with scripts/rebuild-aixfyc-jar.sh)"
        MISSING=1
    fi
done
# The Xtend driver jar is rebuilt by scripts/rebuild-aixfyxtend-jar.sh
# (manual, needs the signing keys) — package.sh never rebuilds it, so
# at minimum fail loudly when it is missing instead of shipping a
# dist/ whose Xtend builds fail at runtime.
if ! ls "$DIST_DIR/compilers/xtend-compiler/"aixfy-xtend-compiler-*.jar >/dev/null 2>&1; then
    echo "[ERROR] Missing in dist: compilers/xtend-compiler/aixfy-xtend-compiler-*.jar (rebuild with scripts/rebuild-aixfyxtend-jar.sh)"
    MISSING=1
fi
# Split layout: the unsigned merged Eclipse engine jar beside
# the driver — a dist without it cannot compile Xtend at all.
if [ ! -f "$DIST_DIR/compilers/xtend-compiler/xtend-engine-2.38.0.jar" ]; then
    echo "[ERROR] Missing in dist: compilers/xtend-compiler/xtend-engine-2.38.0.jar (rebuild with scripts/rebuild-aixfyxtend-jar.sh)"
    MISSING=1
fi
# tools/rt.jar is the bootclasspath fallback on JDK 9+ (no rt.jar
# in the JDK itself) and platform/android-36/android.jar is the
# bundled compile SDK — both used to be unchecked. runtime/
# is a whole tree, not one file: require at least one jar in it
# (AndroidRuntime.jar at minimum) instead of a single path.
if ! ls "$DIST_DIR/runtime/"*.jar >/dev/null 2>&1; then
    echo "[ERROR] Missing in dist: runtime/ (no jars)"
    MISSING=1
fi
if [ "$MISSING" -ne 0 ]; then
    echo "[ERROR] Packaging incomplete — see missing files above."
    exit 1
fi
echo "==> All bundled tools present."

# 6. Regenerate the signed tools manifest into dist/ (C8-05): the
# installers' --from-dir manifest copy had no producer — the only
# producer, scripts/regenerate-tools-manifest.sh, writes to the
# repo root, not dist/, so `./package.sh && ./install.sh
# --from-dir dist/` always installed without manifest enforcement.
# The manifest is generated AFTER the jars are copied above: a
# stale repo-root manifest would mismatch the fresh dist/ jars
# and the R-22 gate would refuse the install outright, so the
# repo-root pair is never copied in. When the signing keys are
# absent (a machine without them) warn and skip — packaging must
# not fail for lack of keys; a manifest-less dist/ installs with
# a warning, like an old release.
echo "==> Regenerating signed tools manifest into dist/..."
# C8R2-02: gate on the manifest-only key check — manifest signing
# uses only the Ed25519 keypair, so a machine with those keys but
# no jarsigner keystore must still get a signed manifest.
if (source "$AIXFY_HOME/scripts/jar-security-keys.sh" && jarsec_check_manifest_keys) >/dev/null 2>&1; then
    if "$AIXFY_HOME/scripts/regenerate-tools-manifest.sh" "$DIST_DIR"; then
        echo "==> Signed tools manifest written to dist/.aixfy-tools-manifest.json"
    else
        echo "[WARNING] Failed to regenerate the tools manifest into dist/ — install.sh --from-dir dist/ will install without manifest enforcement."
    fi
else
    echo "[WARNING] Signing keys not available — skipping tools manifest generation for dist/ (install.sh --from-dir dist/ will install without manifest enforcement)."
fi

echo
echo "============================================================"
echo "[SUCCESS] Portable Go CLI package created under dist/"
echo "Folder contains:"
echo "  - dist/aixfy"
echo "  - dist/platform/ dist/runtime/ dist/compilers/ dist/optimizers/ dist/tools/"
echo "============================================================"
