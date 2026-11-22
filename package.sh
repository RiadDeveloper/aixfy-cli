#!/bin/bash
set -e

echo "============================================================"
echo "  Aixfy Go CLI - Packaging Tool (macOS / Linux)"
echo "============================================================"
echo

# 1. Build executable
echo "==> Compiling Go executable..."
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o aixfy main.go

AIXFY_HOME="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DIST_DIR="$AIXFY_HOME/dist"

# 2. Structure dist folder
echo "==> Structuring dist/ directory..."
if [ -d "$DIST_DIR" ]; then
    rm -rf "$DIST_DIR"
fi
mkdir -p "$DIST_DIR"
mkdir -p "$DIST_DIR/lib"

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
# whose jars live in lib/tools/.)
# Uses the Gradle wrapper of each module; needs network on first run.
GRADLEW="$AIXFY_HOME/aixfy-annotation-processor/gradlew"
if [ -f "$GRADLEW" ]; then
    echo "==> Rebuilding annotation processor jar..."
    (cd "$AIXFY_HOME/aixfy-annotation-processor" && ./gradlew copyProcessorJar --no-daemon -q)
else
    echo "[WARNING] gradlew not found in aixfy-annotation-processor; using the existing lib/tools/aixfy-processor.jar"
fi

DESUGAR_GRADLEW="$AIXFY_HOME/aixfy-desugar-core/gradlew"
if [ -f "$DESUGAR_GRADLEW" ]; then
    echo "==> Rebuilding desugar jar..."
    (cd "$AIXFY_HOME/aixfy-desugar-core" && ./gradlew copyDesugarJar --no-daemon -q)
else
    echo "[WARNING] gradlew not found in aixfy-desugar-core; using the existing lib/tools/aixfy-desugar.jar"
fi

RELOCATOR_GRADLEW="$AIXFY_HOME/aixfy-relocator/gradlew"
if [ -f "$RELOCATOR_GRADLEW" ]; then
    echo "==> Rebuilding relocator jar..."
    (cd "$AIXFY_HOME/aixfy-relocator" && ./gradlew copyRelocatorJar --no-daemon -q)
else
    echo "[WARNING] gradlew not found in aixfy-relocator; using the existing lib/tools/aixfy-relocator.jar"
fi

GRADLE_PKG_GRADLEW="$AIXFY_HOME/aixfy-gradle-package/gradlew"
if [ -f "$GRADLE_PKG_GRADLEW" ]; then
    echo "==> Rebuilding Gradle launcher jar..."
    (cd "$AIXFY_HOME/aixfy-gradle-package" && ./gradlew shadowJar --no-daemon -q)
else
    echo "[WARNING] gradlew not found in aixfy-gradle-package; using the existing lib/tools/aixfy-gradle-9.9.2.jar"
fi

AIXFYC_GRADLEW="$AIXFY_HOME/aixfy-kotlin-compiler/gradlew"
if [ -f "$AIXFYC_GRADLEW" ]; then
    echo "==> Compiling and packaging custom AixfyC compiler driver..."
    (cd "$AIXFY_HOME/aixfy-kotlin-compiler" && ./gradlew clean shadowJar --no-daemon -q)
    mkdir -p "$AIXFY_HOME/lib/kotlin-compiler"
    # Verify the freshly built jar exists BEFORE deleting the old one:
    # if the Gradle build produced nothing (rename/failure), deleting
    # first would leave lib/ with no kotlin-compiler jar at all.
    NEW_JARS=( "$AIXFY_HOME/aixfy-kotlin-compiler/build/libs/kotlin-compiler-"*.jar )
    if [ ! -f "${NEW_JARS[0]}" ]; then
        echo "[ERROR] No kotlin-compiler-*.jar found in build output."
        exit 1
    fi
    # Delete any stale versioned jars so only the freshly built one remains
    rm -f "$AIXFY_HOME/lib/kotlin-compiler/kotlin-compiler-"*.jar
    # Copy the newly built fat jar (Gradle names it based on archiveVersion in build.gradle.kts)
    for f in "${NEW_JARS[@]}"; do
        cp "$f" "$AIXFY_HOME/lib/kotlin-compiler/"
        echo "==> Installed: $(basename "$f")"
    done
    if ! ls "$AIXFY_HOME/lib/kotlin-compiler/kotlin-compiler-"*.jar >/dev/null 2>&1; then
        echo "[ERROR] Failed to install kotlin-compiler jar into lib/kotlin-compiler."
        exit 1
    fi
else
    # Same warning+fallback as the other four rebuilds above: keep the
    # existing jar instead of aborting the whole package run.
    echo "[WARNING] gradlew not found in aixfy-kotlin-compiler; using the existing lib/kotlin-compiler/kotlin-compiler-*.jar"
fi

# The Gradle launcher jar is a Git LFS file: a fresh clone without
# `git lfs pull` only has a 134-byte pointer for it — fail fast instead
# of shipping the pointer in dist/ (same guard as scripts/release.sh).
GRADLE_JAR="$AIXFY_HOME/lib/tools/aixfy-gradle-9.9.2.jar"
if [ -f "$GRADLE_JAR" ]; then
    if [ "$(wc -c < "$GRADLE_JAR" | tr -d ' ')" -le 1000 ]; then
        echo "Error: $GRADLE_JAR is an LFS pointer, not the real jar. Run 'git lfs pull' first."
        exit 1
    fi
else
    echo "Error: $GRADLE_JAR not found — cannot package. Run 'git lfs pull' first."
    exit 1
fi

# 4. Copy compiler & dependencies from project root.
# lib/dependencies/ is the machine-local dependency store (rebuilt by
# `aixfy sync`) — it must not ship in dist/.
echo "==> Bundling local compilers and libraries..."
if [ -d "$AIXFY_HOME/lib" ]; then
    cp -R "$AIXFY_HOME/lib/"* "$DIST_DIR/lib/"
    rm -rf "$DIST_DIR/lib/dependencies"
    # Defensive: a working tree synced by an older aixfy still has
    # the store under its old name.
    rm -rf "$DIST_DIR/lib/repository"
    # Machine-local user data must never ship in dist/.
    rm -rf "$DIST_DIR/lib/cache"
else
    echo "[WARNING] lib directory not found at $AIXFY_HOME/lib"
fi

# 5. Smoke test: the built executable and every jar the Go code resolves must exist in dist/
echo "==> Verifying packaged tools..."
MISSING=0
for jar in \
    "aixfy" \
    "lib/tools/aixfy-processor.jar" \
    "lib/tools/aixfy-desugar.jar" \
    "lib/tools/aixfy-relocator.jar" \
    "lib/tools/aixfy-gradle-9.9.2.jar" \
    "lib/tools/d8.jar" \
    "lib/tools/jetifier.jar" \
    "lib/tools/asm-9.11.1.jar" \
    "lib/proguard/proguard-7.9.1.jar" \
    "lib/tools/rt.jar" \
    "lib/android/android-35/android.jar" ; do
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
if ! ls "$DIST_DIR/lib/kotlin-compiler/"kotlin-compiler-*.jar >/dev/null 2>&1; then
    echo "[ERROR] Missing in dist: lib/kotlin-compiler/kotlin-compiler-*.jar"
    MISSING=1
fi
# lib/tools/rt.jar is the bootclasspath fallback on JDK 9+ (no rt.jar
# in the JDK itself) and lib/android/android-35/android.jar is the
# bundled compile SDK — both used to be unchecked. lib/appinventor/
# is a whole tree, not one file: require at least one jar in it
# (AndroidRuntime.jar at minimum) instead of a single path.
if ! ls "$DIST_DIR/lib/appinventor/"*.jar >/dev/null 2>&1; then
    echo "[ERROR] Missing in dist: lib/appinventor/ (no jars)"
    MISSING=1
fi
if [ "$MISSING" -ne 0 ]; then
    echo "[ERROR] Packaging incomplete — see missing files above."
    exit 1
fi
echo "==> All bundled tools present."

echo
echo "============================================================"
echo "[SUCCESS] Portable Go CLI package created under dist/"
echo "Folder contains:"
echo "  - dist/aixfy"
echo "  - dist/lib/"
echo "============================================================"
