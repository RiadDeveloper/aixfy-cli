#!/bin/bash
# release.sh — build AIXFY for Windows, Linux and macOS and publish it as a
# GitHub release, so `aixfy upgrade` can find and install it.
#
# Usage:
#   ./scripts/release.sh [version]        e.g. ./scripts/release.sh v1.0.0
#                                         (exactly one version argument:
#                                         a second one fails loudly —
#                                         two versions used to silently
#                                         last-win)
#   ./scripts/release.sh --dry-run        build + zip only, do not publish
#   ./scripts/release.sh --android-bundle  also build aixfy-android-bundle.zip
#                                         (the one-file Android bundle for
#                                         the Flutter app — see below)
#   Environment (Android bundle only):
#     AIXFY_ANDROID_JDK_DIR  extracted Termux OpenJDK 17 (default:
#                            $HOME/workspace/tools/openjdk-android/
#                            extracted/.../java-17-openjdk)
#     AIXFY_TERMUX_DEPS_DIR  Termux support libs libjvm.so links against
#                            (default: $HOME/workspace/tools/
#                            openjdk-android/deps/.../usr/lib)
#   ./scripts/release.sh --yes            skip the confirmation prompts
#   ./scripts/release.sh --replace        delete an existing release of the
#                                         same version and recreate it from
#                                         the current HEAD (same version =
#                                         replace, per the mirror rule)
#
# Publishing is all-or-nothing across the two repos (aixfy-cli-go and
# the aixfy-cli mirror): if any step fails after publishing starts,
# the releases and tags this run created are deleted again and the
# run fails loudly, so one repo is never left published while the
# other is not. The one thing rollback cannot undo is a --replace
# deletion (a deleted release is gone); if that happens the failure
# message says so and re-running with --replace recreates both
# releases from the freshly built archives.
#
# Without a version argument the version is read from
# pkg/utils/constants.go (PackageVersion) and prefixed with "v".
#
# What it publishes (exactly what `aixfy upgrade` looks for):
#   AIXFY-x86_64-windows.zip       (contains aixfy.exe)
#   AIXFY-x86_64-linux.zip         (contains aixfy)
#   AIXFY-x86_64-apple-darwin.zip  (contains aixfy)
#   AIXFY-arm64-windows.zip        (contains aixfy.exe)
#   AIXFY-arm64-linux.zip          (contains aixfy)
#   AIXFY-arm64-apple-darwin.zip   (contains aixfy)
#   AIXFY-arm64-android.zip        (contains aixfy; Termux on Android)
#   ... plus a <name>.sha256 checksum file for each archive.
#   AIXFY-tools-<version>.zip (+ .sha256) — the whole tool tree
#   (platform/, runtime/, compilers/, optimizers/, tools/),
#   platform-independent, so ONE file serves all seven binary zips.
#   AIXFY-tools-<version>.manifest.json — path -> SHA-256 for every
#   file in the tools archive. `aixfy upgrade` downloads the manifest
#   first (a few KB) and fetches the ~350 MB tools archive only when
#   a file actually changed. The manifest needs no checksum of its
#   own: the archive is verified against its .sha256, and every
#   extracted file is verified against the manifest before install.
#   AIXFY-tools-<version>.manifest.json.sig — the detached Ed25519
#   signature over the exact manifest bytes (docs/jar-security.md
#   §1). `aixfy upgrade` verifies it before trusting the manifest;
#   the release fails loudly here when the signing keys are missing.
#   aixfy-android-bundle.zip (+ .sha256) — only with --android-bundle:
#   the one-file Android bundle the Flutter app ships in
#   assets/cli/ (arm64 binary + tool tree + bundled OpenJDK +
#   jvm-runner). The app's one-file update model downloads it from
#   the release and replaces the one file in assets/cli/.
#   User data is never in the tools archive: the dependency store
#   (dependencies/, old name repository/) and cache/ are machine-local
#   and excluded here, exactly as package.sh excludes them from dist/.
#
# Requirements: go, zip, sha256sum (or shasum). Publishing also needs
# gh (authenticated). --dry-run never touches gh.
set -euo pipefail
# Zip entries must carry mode 0755 regardless of the releaser's umask:
# a permissive umask (e.g. 000/007) otherwise bakes 0770 into the
# archives. 022 also makes the staged binaries 0755 on disk.
umask 022

cd "$(dirname "$0")/.."

DRY_RUN=false
YES=false
REPLACE=false
ANDROID_BUNDLE=false
VERSION=""
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=true ;;
    --android-bundle) ANDROID_BUNDLE=true ;;
    --yes|--force) YES=true ;;
    --replace) REPLACE=true ;;
    -*) echo "Error: unknown option '$arg' (see --dry-run / --yes / --replace)."; exit 1 ;;
    *)
      # Exactly one version argument: two used to silently last-win,
      # so `./release.sh v1.0.0 v1.0.1` built v1.0.1 while the first
      # version looked like the one being released. Fail loudly
      # naming both instead — even when they are identical.
      if [ -n "$VERSION" ]; then
        echo "Error: two version arguments given ('$VERSION' and '$arg') — pass exactly one version."
        exit 1
      fi
      VERSION="$arg"
      ;;
  esac
done

PKG_VERSION=$(grep -E 'PackageVersion\s*=' pkg/utils/constants.go | sed -E 's/.*"([^"]+)".*/\1/')
case "$PKG_VERSION" in
  [0-9]*.[0-9]*.[0-9]*) ;;
  *) echo "Error: could not parse a version like x.y.z from pkg/utils/constants.go (got '$PKG_VERSION')."; exit 1 ;;
esac
if [ -z "$VERSION" ]; then
  VERSION="v$PKG_VERSION"
fi

# C8-02: validate the version argument's shape before building
# anything — the way install.sh (C3-L1) and `aixfy upgrade --to`
# (normalizeReleaseTag) do. The only gate used to be the mismatch
# warning below, and --yes skips its confirm, so `./release.sh
# --yes banana` built, tagged and published `banana` on both repos.
# Accept an optional `v` + dotted numbers + an optional -pre/+build
# suffix; a bare `v`, a doubled `v`, spaces/slashes and bare words
# fail loudly here. The tag is normalised to the `v`-prefixed form.
case "$VERSION" in
  v*|V*) _version_num="${VERSION#?}" ;;
  *) _version_num="$VERSION" ;;
esac
case "$_version_num" in
  ""|v*|V*|*[[:space:]/\\]*)
    echo "Error: invalid version '$VERSION' — use a version tag like v$PKG_VERSION."
    exit 1
    ;;
esac
if ! printf '%s' "$_version_num" | grep -Eq '^[0-9]+(\.[0-9]+)*([-+][0-9A-Za-z.-]+)?$'; then
  echo "Error: invalid version '$VERSION' — use a version tag like v$PKG_VERSION."
  exit 1
fi
VERSION="v$_version_num"

# confirm prints a prompt and aborts unless the user answers y/Y.
# --yes skips it (scripted releases).
confirm() {
  if $YES; then
    return 0
  fi
  local prompt="$1"
  read -r -p "$prompt [y/N] " answer || { echo "Aborted."; exit 1; }
  case "$answer" in
    y|Y) ;;
    *) echo "Aborted."; exit 1 ;;
  esac
}

# The tag must be "v" + PackageVersion, or `aixfy upgrade` will not
# recognise it as the current version after installing.
if [ "$VERSION" != "v$PKG_VERSION" ]; then
  echo "Warning: tag $VERSION does not match PackageVersion $PKG_VERSION."
  echo "         After upgrading, aixfy will still report v$PKG_VERSION."
  echo "         Bump pkg/utils/constants.go first, or pass v$PKG_VERSION."
  confirm "Continue anyway?"
fi

# go + zip are always needed; a checksum tool is needed to write the
# .sha256 files; gh is only needed to publish (not for --dry-run).
for tool in go zip; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "Error: required tool '$tool' is not installed or not on PATH."
    exit 1
  fi
done
if ! command -v sha256sum >/dev/null 2>&1 && ! command -v shasum >/dev/null 2>&1; then
  echo "Error: need sha256sum or shasum to write the .sha256 files."
  exit 1
fi
if ! $DRY_RUN; then
  if ! command -v gh >/dev/null 2>&1; then
    echo "Error: required tool 'gh' is not installed or not on PATH (needed to publish; use --dry-run to build only)."
    exit 1
  fi
  if ! command -v unzip >/dev/null 2>&1; then
    echo "Error: required tool 'unzip' is not installed or not on PATH (needed for the smoke test)."
    exit 1
  fi
fi

sha256_file() {
  # Hash via stdin, not via the filename: sha256sum prefixes its line
  # with a backslash when the filename contains one, which would leak
  # into the hash (and break the tools manifest as invalid JSON).
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum < "$1" | awk '{print $1}'
  else
    shasum -a 256 < "$1" | awk '{print $1}'
  fi
}

# Mirror rule: every release goes to BOTH private repos (aixfy-cli-go
# and aixfy-cli) with identical assets. Same version = replace.
MIRROR_REPO="RiadDeveloper/aixfy-cli"
release_exists() { gh release view "$VERSION" --repo "$1" >/dev/null 2>&1; }
if ! $DRY_RUN; then
  if { release_exists "RiadDeveloper/aixfy-cli-go" || release_exists "$MIRROR_REPO"; } && ! $REPLACE; then
    echo "Error: release $VERSION already exists on one of the repos. Pass --replace to delete and recreate it from the current HEAD (same version = replace), or bump the version in pkg/utils/constants.go first."
    exit 1
  fi
  if ! git diff --quiet || ! git diff --cached --quiet; then
    echo "Warning: working tree has uncommitted changes — the release will be built from the current files."
    confirm "Continue anyway?"
  fi
fi

OUT_DIR="dist-release"
rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR"

echo "Building AIXFY $VERSION ..."
# CGO is off: the binary must run on any machine without extra libraries.
# Each OS+arch binary is staged in its own folder so the zip entry is named
# exactly "aixfy" (or "aixfy.exe") at the zip root — that is where
# `aixfy upgrade` looks for it after extracting.
ARCHIVES=()
build_and_zip() {
  local goos="$1" goarch="$2" archive="$3" binname="$4"
  local stage="$OUT_DIR/stage-$goos-$goarch"
  mkdir -p "$stage"
  echo "  $goos/$goarch -> $archive"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags "-s -w" -o "$stage/$binname" .
  # Belt and braces with the umask above: the zip entry mode is the
  # file's mode, so force 0755 even if the build host disagrees.
  chmod 755 "$stage/$binname"
  (cd "$stage" && zip -q "../$archive" "$binname")
  echo "$(sha256_file "$OUT_DIR/$archive")  $archive" > "$OUT_DIR/$archive.sha256"
  ARCHIVES+=("$archive")
  rm -rf "$stage"
}

build_and_zip windows amd64 "AIXFY-x86_64-windows.zip"      "aixfy.exe"
build_and_zip linux   amd64 "AIXFY-x86_64-linux.zip"        "aixfy"
build_and_zip darwin  amd64 "AIXFY-x86_64-apple-darwin.zip" "aixfy"
build_and_zip windows arm64 "AIXFY-arm64-windows.zip"       "aixfy.exe"
build_and_zip linux   arm64 "AIXFY-arm64-linux.zip"         "aixfy"
build_and_zip darwin  arm64 "AIXFY-arm64-apple-darwin.zip"  "aixfy"
# Termux on Android (arm64): GOOS=android, so `aixfy upgrade` on a
# phone picks this archive up (see getArchiveName). The smoke test
# below can only unzip it — an android binary cannot run on the
# release host, same as the Windows/macOS/arm64 archives.
build_and_zip android arm64 "AIXFY-arm64-android.zip"       "aixfy"

# Tools archive: the tool tree `aixfy upgrade` updates, minus user
# data. Built from the repo's top-level tool dirs as-is (run
# package.sh first if the Kotlin tool jars need rebuilding). A fresh
# clone without `git lfs pull` only has a 134-byte LFS pointer for
# the Gradle launcher jar — fail fast instead of shipping the pointer.
GRADLE_JAR="tools/aixfy-gradle-9.9.4.jar"
if [ -f "$GRADLE_JAR" ]; then
  if [ "$(wc -c < "$GRADLE_JAR" | tr -d ' ')" -le 1000 ]; then
    echo "Error: $GRADLE_JAR is an LFS pointer, not the real jar. Run 'git lfs pull' first."
    exit 1
  fi
else
  echo "Error: $GRADLE_JAR not found — cannot build the tools archive."
  exit 1
fi
TOOLS_ARCHIVE="AIXFY-tools-$VERSION.zip"
TOOLS_MANIFEST="AIXFY-tools-$VERSION.manifest.json"
echo "Building $TOOLS_ARCHIVE ..."
TOOLS_STAGE="$OUT_DIR/stage-tools"
mkdir -p "$TOOLS_STAGE"
# Exactly the five managed dirs: dependencies/ and cache/ live at
# the root next to them but are user data and are never copied.
for sub in platform runtime compilers optimizers tools; do
  if [ -d "$sub" ]; then
    cp -R "$sub" "$TOOLS_STAGE/"
  else
    echo "Error: $sub/ not found — cannot build the tools archive."
    exit 1
  fi
done
# FIMP-18: a symlinked tool file would ship in the zip (zip -qr
# stores symlinks as symlink entries) but never reach the manifest
# (its writer lists regular files only), and `aixfy upgrade`
# (pkg/utils Unzip) refuses symlink entries — so the archive could
# not be extracted, and selectToolChanges would delete such a file
# as Stale on upgrade. Fail loudly instead of shipping it.
if links=$(find "$TOOLS_STAGE" -type l | sort); [ -n "$links" ]; then
  echo "Error: symlinked files under the staged tool tree — resolve them to real files first:" >&2
  printf '%s\n' "$links" >&2
  exit 1
fi
(cd "$TOOLS_STAGE" && zip -qr "../$TOOLS_ARCHIVE" .)
echo "$(sha256_file "$OUT_DIR/$TOOLS_ARCHIVE")  $TOOLS_ARCHIVE" > "$OUT_DIR/$TOOLS_ARCHIVE.sha256"
# The manifest carries the Ed25519 key id (docs/jar-security.md §1):
# the Go tool selects the verification key from it. Source the keys
# helper here so jarsec_kid is available to the writer; the check
# fails loudly when the keys are missing, before anything ships.
# C8R3-01: the release flow signs manifests only — it never signs
# a jar and never reads the HMAC secret — so gate on the
# release-manifest check (Ed25519 pair + hmac-kid), not the full
# check: a machine with those files but no jarsigner keystore can
# still release.
source scripts/jar-security-keys.sh
jarsec_check_release_manifest_keys
# Manifest: {"version": "...", "key_id": "...", "files": {"tools/x.jar": "<sha256>", ...}},
# paths slash-separated and sorted, so two builds of the same tree
# produce the same file.
{
  printf '{\n  "version": "%s",\n  "key_id": "%s",\n  "files": {\n' "$VERSION" "$(jarsec_kid)"
  first=1
  (cd "$TOOLS_STAGE" && find . -type f | sort) | while IFS= read -r f; do
    rel="${f#./}"
    sum=$(sha256_file "$TOOLS_STAGE/$rel")
    if [ "$first" -eq 1 ]; then first=0; else printf ',\n'; fi
    # JSON-escape the path (a quote or backslash in a filename would
    # otherwise produce invalid JSON and break `aixfy upgrade`).
    esc="${rel//\\/\\\\}"
    esc="${esc//\"/\\\"}"
    printf '    "%s": "%s"' "$esc" "$sum"
  done
  printf '\n  }\n}\n'
} > "$OUT_DIR/$TOOLS_MANIFEST"
rm -rf "$TOOLS_STAGE"
echo "  tools archive: $(wc -c < "$OUT_DIR/$TOOLS_ARCHIVE" | tr -d ' ') bytes, manifest: $(wc -l < "$OUT_DIR/$TOOLS_MANIFEST" | tr -d ' ') lines"
# Jar security (docs/jar-security.md §1): sign the tools manifest
# with the Ed25519 key and verify the signature right away. The
# .sig ships alongside the manifest in the release; `aixfy upgrade`
# verifies it before trusting the manifest. Fails loudly when the
# signing keys are missing — never publish an unsigned manifest.
jarsec_sign_manifest "$OUT_DIR/$TOOLS_MANIFEST"
jarsec_verify_manifest "$OUT_DIR/$TOOLS_MANIFEST"

# Android bundle (--android-bundle): the ONE file the Flutter app
# takes as its CLI input (assets/cli/aixfy-android-bundle.zip).
# Layout, at the zip root (this IS the AIXFY_HOME the app extracts):
#   aixfy                  arm64 Go binary (from AIXFY-arm64-android.zip)
#   jdk/                   bundled OpenJDK 17 (Termux, arm64, pruned:
#                          no jmods/demo/man) + lib/termux/*.so
#                          (libandroid-shmem/spawn, libiconv — the
#                          Termux libs libjvm.so links against)
#   platform/ runtime/ compilers/ optimizers/ tools/
#                          the tool tree, INCLUDING the 140 MB
#                          Gradle launcher jar (Gradle works
#                          on-device in the Termux-like shell now,
#                          so the bundle grows ~134 MB)
#   tools/aixfy-jvm-runner the native JVM bridge (NDK clang, arm64)
#   build-tools/36.0.0/lib/apksigner.jar
#                          the bundled apksigner jar (pure Java, runs
#                          via java -jar through the runner) — the
#                          phone's only apksigner source when apt
#                          never installed the apksigner package.
#                          NOT in the desktop tools archive (that
#                          archive is exactly the five managed dirs).
#   tools/deannotate/      the precompiled Deannotate class
#   tools/strip-debug/     the precompiled StripDebug class
#   tools/obfuscate-strings/ the precompiled ObfuscateStrings class
#   dependencies/ cache/   empty dirs (user data lives here at runtime)
#   .aixfy-tools-manifest.json + .sig
#                          the signed tools manifest (jar-security:
#                          the Go binary verifies its own jars
#                          against it on the phone, exactly as on
#                          desktop — a missing Gradle-jar entry
#                          never matters, only invoked jars are
#                          checked)
#   aixfy-android-bundle.manifest.json + .sig
#                          the bundle's own signed manifest: every
#                          file in this zip with its SHA-256, same
#                          shape as the tools manifest, so the app
#                          can verify the extraction.
# The 7 existing release targets and the tools archive above are
# unchanged by this block. The bundle IS a release asset (published
# by gh release create below, on both repos): the Flutter app's
# one-file update model downloads it from the release and replaces
# the one file in assets/cli/, so it must be obtainable there —
# dist-release/ exists only on the release machine.
BUNDLE_ASSETS=()
if $ANDROID_BUNDLE; then
  echo "Building Android bundle ..."
  ANDROID_JDK_DIR="${AIXFY_ANDROID_JDK_DIR:-$HOME/workspace/tools/openjdk-android/extracted/data/data/com.termux/files/usr/lib/jvm/java-17-openjdk}"
  if [ ! -f "$ANDROID_JDK_DIR/lib/server/libjvm.so" ]; then
    echo "Error: bundled OpenJDK not found at \$ANDROID_JDK_DIR ($ANDROID_JDK_DIR) — download the Termux openjdk-17 aarch64 .deb and extract it there, or set AIXFY_ANDROID_JDK_DIR to an extracted Termux JDK." >&2
    exit 1
  fi
  # jvm-runner (NDK clang, arm64) into tools/ — the Go binary's
  # JavaExe()/JavacExe() resolve it from there on Android.
  if ! ./scripts/build-jvm-runner.sh; then
    echo "Error: building aixfy-jvm-runner failed." >&2
    exit 1
  fi
  # aixfy-pty (NDK clang, arm64) into tools/ — package-apk ships
  # it as libaixfy_pty.so for the editor terminal panel.
  if ! ./scripts/build-pty.sh; then
    echo "Error: building aixfy-pty failed." >&2
    exit 1
  fi
  BUNDLE_ARCHIVE="aixfy-android-bundle.zip"
  BUNDLE_MANIFEST="aixfy-android-bundle.manifest.json"
  BUNDLE_STAGE="$OUT_DIR/stage-android-bundle"
  rm -rf "$BUNDLE_STAGE"
  mkdir -p "$BUNDLE_STAGE"
  for sub in platform runtime compilers optimizers tools build-tools; do
    cp -R "$sub" "$BUNDLE_STAGE/"
  done
  # The android binary, from the archive built above. OUT_DIR is
  # relative to the repo root, so resolve it to an absolute path
  # before changing directory (a relative path breaks after cd).
  ANDROID_ZIP="$PWD/$OUT_DIR/AIXFY-arm64-android.zip"
  mkdir -p "$BUNDLE_STAGE/.bundle-tmp"
  (cd "$BUNDLE_STAGE/.bundle-tmp" && unzip -q -o "$ANDROID_ZIP")
  cp "$BUNDLE_STAGE/.bundle-tmp/aixfy" "$BUNDLE_STAGE/aixfy"
  chmod 755 "$BUNDLE_STAGE/aixfy"
  rm -rf "$BUNDLE_STAGE/.bundle-tmp"
  # Bundled OpenJDK, pruned: jmods (60 MB of jlink modules) and
  # demo/man are never needed at runtime — the runner only needs
  # lib/ (modules jimage + libjvm.so), bin/, conf/, legal/.
  # The copy must NOT swallow failure: a partial JDK (a missing
  # lib/ or release file) used to ship silently inside the bundle
  # and fail only on the phone.
  mkdir -p "$BUNDLE_STAGE/jdk"
  if ! cp -R "$ANDROID_JDK_DIR"/bin "$ANDROID_JDK_DIR"/conf "$ANDROID_JDK_DIR"/legal "$ANDROID_JDK_DIR"/lib "$ANDROID_JDK_DIR"/release "$ANDROID_JDK_DIR"/include "$ANDROID_JDK_DIR"/etc "$BUNDLE_STAGE/jdk/"; then
    echo "Error: copying the bundled OpenJDK into the bundle failed — the JDK at $ANDROID_JDK_DIR is incomplete." >&2
    exit 1
  fi
  for jdkfile in lib/server/libjvm.so lib/modules release; do
    if [ ! -e "$BUNDLE_STAGE/jdk/$jdkfile" ]; then
      echo "Error: bundled OpenJDK in the bundle stage is missing jdk/$jdkfile — the source JDK at $ANDROID_JDK_DIR is incomplete." >&2
      exit 1
    fi
  done
  # cacerts: the Termux JDK ships lib/security/cacerts as an
  # absolute symlink into the real Termux prefix
  # (/data/data/com.termux/files/usr/etc/tls/certs/java/cacerts),
  # which does not exist inside the Aixfy app — the copy above
  # carried the dangling link, zip/manifest dropped it, and
  # every HTTPS fetch from a phone JVM died with "the
  # trustAnchors parameter must be non-empty" (embedded Gradle
  # dependency resolution, 2026-12-18). Materialise the real
  # trust store shipped in the tool tree (tools/cacerts, the
  # OpenJDK 17 store matching the bundled JDK) as a regular
  # file, and fail loudly if it is missing or empty.
  rm -f "$BUNDLE_STAGE/jdk/lib/security/cacerts"
  if [ ! -s tools/cacerts ]; then
    echo "Error: tools/cacerts (the shipped Java trust store) is missing or empty — the bundle JDK would have no cacerts and HTTPS would fail on the phone." >&2
    exit 1
  fi
  cp tools/cacerts "$BUNDLE_STAGE/jdk/lib/security/cacerts"
  if [ ! -f "$BUNDLE_STAGE/jdk/lib/security/cacerts" ] || [ -L "$BUNDLE_STAGE/jdk/lib/security/cacerts" ] || [ ! -s "$BUNDLE_STAGE/jdk/lib/security/cacerts" ]; then
    echo "Error: bundle stage jdk/lib/security/cacerts is not a regular non-empty file after materialising it." >&2
    exit 1
  fi
  # Termux support libs libjvm.so links against (not in the JDK):
  # libandroid-shmem.so, libandroid-spawn.so, libiconv.so (+
  # libcharset.so). The runner prepends jdk/lib/termux to
  # LD_LIBRARY_PATH before dlopen. Two more JDK deps live
  # ONLY in the Termux prefix lib dir, not here: libc++_shared.so
  # (needed by libandroid-spawn.so) and libz.so.1 (needed by
  # libzip.so/libjli.so) — those resolve on the phone because the
  # app sets LD_LIBRARY_PATH=<prefix>/lib in TermuxSetup.env()
  # and the runner preserves it after the JDK dirs; do NOT
  # "fix" a libc++_shared dlopen failure by copying the file
  # here, the env value is the real fix (it covers libz too).
  TERMUX_DEPS="${AIXFY_TERMUX_DEPS_DIR:-$HOME/workspace/tools/openjdk-android/deps/data/data/com.termux/files/usr/lib}"
  mkdir -p "$BUNDLE_STAGE/jdk/lib/termux"
  for lib in libandroid-shmem.so libandroid-spawn.so libiconv.so libcharset.so; do
    if [ -f "$TERMUX_DEPS/$lib" ]; then cp "$TERMUX_DEPS/$lib" "$BUNDLE_STAGE/jdk/lib/termux/"; fi
  done
  if [ ! -f "$BUNDLE_STAGE/jdk/lib/termux/libandroid-shmem.so" ]; then
    echo "Error: libandroid-shmem.so not found under $TERMUX_DEPS — extract the Termux libandroid-shmem .deb there (see ~/workspace/tools/openjdk-android)." >&2
    exit 1
  fi
  mkdir -p "$BUNDLE_STAGE/dependencies" "$BUNDLE_STAGE/cache"
  cp "$OUT_DIR/$TOOLS_MANIFEST" "$BUNDLE_STAGE/.aixfy-tools-manifest.json"
  cp "$OUT_DIR/$TOOLS_MANIFEST.sig" "$BUNDLE_STAGE/.aixfy-tools-manifest.json.sig"
  # Bundle-only prune (2026-12-07, APK slimming): files the
  # on-device CLI never reads, removed from the stage BEFORE the
  # bundle manifest is written below — the manifest is generated
  # from the stage, so the smoke test stays consistent, and the
  # repo tree is untouched (the desktop tools zip keeps them).
  # Evidence (bundle audit 2026-12-07, read the code, not guessed):
  #   - runtime/android-33.jar: AndroidJarPath's step-4 fallback
  #     looks for runtime/android-<highest>.jar (level 36);
  #     platform/android-36/android.jar always wins first.
  #   - runtime/kawa.jar, webrtc.jar, mpandroidchart.jar,
  #     osmdroid.jar, physicaloid.jar: byte-identical twins of
  #     the versioned names (same SHA-256); only the versioned
  #     names are ever referenced (apk.go resolves
  #     kawa-1.11-modified.jar); the classpath glob takes either.
  #   - tools/desugar_jdk_libs*.jar: zero production callers
  #     (the build runs D8 with no --desugared-lib; only doctor
  #     checks them — doctor skips them on Android now).
  #   - jdk/include, jdk/bin stubs (except java/javac/keytool),
  #     jdk/lib/jfr/*.jfc, jdk/lib/libjsig.so,
  #     jdk/etc/profile.d/java.sh: nothing on the phone execs or
  #     reads them (javac/keytool stay: `aixfy apk` execs them).
  #   - KEPT deliberately: jdk/legal (licence notices), the
  #     bundle-root `aixfy` binary, tools/aixfy-gradle-9.9.4.jar
  #     (Gradle on-device), jdk/lib/modules + libjvm.so (the JVM),
  #     compilers/*, tools/rt.jar (desugar bootclasspath).
  # Saves ~30.8 MB compressed off the bundle (~464 MB APK -> ~433 MB).
  # tools/native-{clang,lld,llvm-strip}: the on-device C/C++
  # compiler binaries exec from the APK's nativeLibraryDir
  # (libaixfy_clang.so etc., packed by package-apk from the repo
  # tools/ copies); the bundle copies could never exec from the
  # files dir, so they are dead weight here.
  rm -f "$BUNDLE_STAGE/tools/native-clang" \
    "$BUNDLE_STAGE/tools/native-lld" \
    "$BUNDLE_STAGE/tools/native-llvm-strip"
  rm -f "$BUNDLE_STAGE/runtime/android-33.jar" \
    "$BUNDLE_STAGE/runtime/kawa.jar" \
    "$BUNDLE_STAGE/runtime/webrtc.jar" \
    "$BUNDLE_STAGE/runtime/mpandroidchart.jar" \
    "$BUNDLE_STAGE/runtime/osmdroid.jar" \
    "$BUNDLE_STAGE/runtime/physicaloid.jar" \
    "$BUNDLE_STAGE/tools/desugar_jdk_libs-2.1.5.jar" \
    "$BUNDLE_STAGE/tools/desugar_jdk_libs_configuration-2.1.5.jar" \
    "$BUNDLE_STAGE/jdk/lib/jfr/default.jfc" \
    "$BUNDLE_STAGE/jdk/lib/jfr/profile.jfc" \
    "$BUNDLE_STAGE/jdk/lib/libjsig.so" \
    "$BUNDLE_STAGE/jdk/etc/profile.d/java.sh"
  rm -rf "$BUNDLE_STAGE/jdk/include"
  for stub in "$BUNDLE_STAGE/jdk/bin/"*; do
    case "$(basename "$stub")" in
      java|javac|keytool) ;;
      *) rm -f "$stub" ;;
    esac
  done
  # No dangling symlink may ship in the bundle: the manifest
  # writer lists regular files only and zip drops or stores
  # the link, so a broken link is a file silently missing on
  # the phone — exactly how jdk/lib/security/cacerts (a
  # Termux-absolute symlink) vanished and broke HTTPS. The
  # legal/ licence links are relative and resolve inside the
  # stage, so they pass; anything broken fails the release.
  if broken=$(find "$BUNDLE_STAGE" -xtype l | sort); [ -n "$broken" ]; then
    echo "Error: dangling symlinks in the Android bundle stage — materialise them as real files first:" >&2
    printf '%s\n' "$broken" >&2
    exit 1
  fi
  # Bundle manifest: every file in the stage, sorted, same shape
  # as the tools manifest (the writer above, reused by hand).
  # It cannot list itself or its own .sig: neither exists yet
  # when it is written (the .sig is created by the signing step
  # below, and the manifest is copied into the stage after that).
  # The zip therefore holds exactly the manifest's files plus
  # those two — the smoke test asserts exactly that, so a missing
  # or extra file in the bundle cannot slip through.
  {
    printf '{\n  "version": "%s",\n  "key_id": "%s",\n  "files": {\n' "$VERSION" "$(jarsec_kid)"
    first=1
    # find -L: the Termux JDK's legal/ LICENSE files are symlinks
    # to ../java.base/* — plain -type f skips them, but zip
    # dereferences them into real files, so the manifest would
    # otherwise cover fewer files than the zip contains.
    (cd "$BUNDLE_STAGE" && find -L . -type f | sort) | while IFS= read -r f; do
      rel="${f#./}"
      sum=$(sha256_file "$BUNDLE_STAGE/$rel")
      if [ "$first" -eq 1 ]; then first=0; else printf ',\n'; fi
      esc="${rel//\\/\\\\}"
      esc="${esc//\"/\\\"}"
      printf '    "%s": "%s"' "$esc" "$sum"
    done
    printf '\n  }\n}\n'
  } > "$OUT_DIR/$BUNDLE_MANIFEST"
  jarsec_sign_manifest "$OUT_DIR/$BUNDLE_MANIFEST"
  jarsec_verify_manifest "$OUT_DIR/$BUNDLE_MANIFEST"
  cp "$OUT_DIR/$BUNDLE_MANIFEST" "$BUNDLE_STAGE/$BUNDLE_MANIFEST"
  cp "$OUT_DIR/$BUNDLE_MANIFEST.sig" "$BUNDLE_STAGE/$BUNDLE_MANIFEST.sig"
  # Zip the stage. Empty dirs (dependencies/, cache/) are kept:
  # zip stores empty directories encountered during recursion.
  (cd "$BUNDLE_STAGE" && zip -qr "../$BUNDLE_ARCHIVE" .)
  echo "$(sha256_file "$OUT_DIR/$BUNDLE_ARCHIVE")  $BUNDLE_ARCHIVE" > "$OUT_DIR/$BUNDLE_ARCHIVE.sha256"
  BUNDLE_ASSETS=("$OUT_DIR/$BUNDLE_ARCHIVE" "$OUT_DIR/$BUNDLE_ARCHIVE.sha256")
  rm -rf "$BUNDLE_STAGE"
  echo "  android bundle: $(wc -c < "$OUT_DIR/$BUNDLE_ARCHIVE" | tr -d ' ') bytes"
fi

# Smoke test the archives that were actually built — not a separately
# built binary. Every zip must list cleanly and contain exactly the
# binary `aixfy upgrade` expects; the native Linux binary must start
# (Windows/macOS/arm64 binaries cannot run on this host, so they are
# verified by extraction only).
if command -v unzip >/dev/null 2>&1; then
  echo "Smoke-testing the zipped archives ..."
  SMOKE_DIR=$(mktemp -d)
  trap 'rm -rf "$SMOKE_DIR"' EXIT
  for archive in "${ARCHIVES[@]}"; do
    unzip -t -q "$OUT_DIR/$archive"
    # Exactly one entry, named the binary `aixfy upgrade` expects.
    want="aixfy"; case "$archive" in *windows*) want="aixfy.exe" ;; esac
    entries=$(unzip -Z1 "$OUT_DIR/$archive")
    if [ "$entries" != "$want" ]; then
      echo "Error: $archive must contain exactly one entry ($want), got:"
      printf '%s\n' "$entries"
      exit 1
    fi
    rm -rf "$SMOKE_DIR/extract"
    mkdir -p "$SMOKE_DIR/extract"
    unzip -q "$OUT_DIR/$archive" -d "$SMOKE_DIR/extract"
  done
  # Only the x86_64 Linux binary can execute on this host, so extract
  # it explicitly and run it.
  rm -rf "$SMOKE_DIR/extract"
  mkdir -p "$SMOKE_DIR/extract"
  unzip -q "$OUT_DIR/AIXFY-x86_64-linux.zip" -d "$SMOKE_DIR/extract"
  "$SMOKE_DIR/extract/aixfy" --version >/dev/null
  echo "  smoke test: all ${#ARCHIVES[@]} archives unzip cleanly, aixfy --version OK"
  # Tools archive: every file the manifest lists must be in the zip
  # with the manifest's hash, and nothing else may be in the zip.
  # (User data must never appear: no dependencies/, repository/ or
  # cache/ entries.)
  unzip -t -q "$OUT_DIR/$TOOLS_ARCHIVE"
  rm -rf "$SMOKE_DIR/tools"
  mkdir -p "$SMOKE_DIR/tools"
  unzip -q "$OUT_DIR/$TOOLS_ARCHIVE" -d "$SMOKE_DIR/tools"
  # C8-03: match on the name field — `unzip -l` lines start with
  # spaces before the name, so `^` never matched a top-level entry
  # (and a top-level entry has no `/` before its name either): the
  # old `(^|/)...` pattern only caught nested occurrences.
  if unzip -l "$OUT_DIR/$TOOLS_ARCHIVE" | grep -Eq '(^|[/ ])(dependencies|repository|cache)/'; then
    echo "Error: tools archive contains user-data entries (dependencies/, repository/ or cache/)."
    exit 1
  fi
  MANIFEST_COUNT=$(grep -c '^    "' "$OUT_DIR/$TOOLS_MANIFEST")
  ZIP_COUNT=$( (cd "$SMOKE_DIR/tools" && find . -type f | wc -l | tr -d ' ') )
  if [ "$MANIFEST_COUNT" != "$ZIP_COUNT" ]; then
    echo "Error: tools manifest lists $MANIFEST_COUNT files but the archive holds $ZIP_COUNT."
    exit 1
  fi
  # A count alone cannot catch a corrupt or swapped file, even though
  # the comment above promises "with the manifest's hash": verify
  # every manifest hash against the extracted file.
  HASH_BAD=0
  while IFS= read -r mline; do
    rel=$(printf '%s' "$mline" | sed -E -n 's/^    "((\\.|[^"\\])*)": "([0-9a-f]{64})",?$/\1/p')
    want=$(printf '%s' "$mline" | sed -E -n 's/^    "((\\.|[^"\\])*)": "([0-9a-f]{64})",?$/\3/p')
    if [ -z "$rel" ] || [ -z "$want" ]; then
      echo "Error: cannot parse tools manifest line: $mline"
      HASH_BAD=1
      continue
    fi
    # Unescape the \" and \\ the manifest writer produces
    # (\" first, then \\: the other order would eat a real
    # backslash before a quote).
    rel=$(printf '%s' "$rel" | sed -e 's/\\"/"/g' -e 's/\\\\/\\/g')
    if [ ! -f "$SMOKE_DIR/tools/$rel" ]; then
      echo "Error: tools manifest lists $rel but it is not in the archive."
      HASH_BAD=1
      continue
    fi
    got=$(sha256_file "$SMOKE_DIR/tools/$rel")
    if [ "$got" != "$want" ]; then
      echo "Error: $rel hash mismatch (manifest $want, archive $got)."
      HASH_BAD=1
    fi
  done < <(grep '^    "' "$OUT_DIR/$TOOLS_MANIFEST")
  if [ "$HASH_BAD" -ne 0 ]; then
    echo "Error: tools manifest hash check failed."
    exit 1
  fi
  echo "  smoke test: tools archive OK ($ZIP_COUNT files, manifest hashes match)"
  # Android bundle: the one artifact the Flutter app depends on.
  # Same checks as the tools archive, plus the entries the app
  # cannot run without. The bundle manifest cannot list itself
  # or its .sig (see the writer above), so the zip must hold
  # exactly the manifest's files plus those two.
  if $ANDROID_BUNDLE; then
    unzip -t -q "$OUT_DIR/$BUNDLE_ARCHIVE"
    rm -rf "$SMOKE_DIR/bundle"
    mkdir -p "$SMOKE_DIR/bundle"
    unzip -q "$OUT_DIR/$BUNDLE_ARCHIVE" -d "$SMOKE_DIR/bundle"
    for need in aixfy tools/aixfy-jvm-runner tools/deannotate/Deannotate.class tools/strip-debug/StripDebug.class tools/obfuscate-strings/ObfuscateStrings.class jdk/lib/server/libjvm.so platform/android-36/android.jar .aixfy-tools-manifest.json .aixfy-tools-manifest.json.sig "$BUNDLE_MANIFEST" "$BUNDLE_MANIFEST.sig"; do
      if [ ! -f "$SMOKE_DIR/bundle/$need" ]; then
        echo "Error: android bundle is missing $need."
        exit 1
      fi
    done
    BUNDLE_MANIFEST_COUNT=$(grep -c '^    "' "$OUT_DIR/$BUNDLE_MANIFEST")
    BUNDLE_ZIP_COUNT=$( (cd "$SMOKE_DIR/bundle" && find . -type f | wc -l | tr -d ' ') )
    if [ "$BUNDLE_ZIP_COUNT" -ne $((BUNDLE_MANIFEST_COUNT + 2)) ]; then
      echo "Error: bundle manifest lists $BUNDLE_MANIFEST_COUNT files but the archive holds $BUNDLE_ZIP_COUNT (want the manifest's files + the manifest + its .sig)."
      exit 1
    fi
    BUNDLE_HASH_BAD=0
    while IFS= read -r mline; do
      rel=$(printf '%s' "$mline" | sed -E -n 's/^    "((\\.|[^"\\])*)": "([0-9a-f]{64})",?$/\1/p')
      want=$(printf '%s' "$mline" | sed -E -n 's/^    "((\\.|[^"\\])*)": "([0-9a-f]{64})",?$/\3/p')
      if [ -z "$rel" ] || [ -z "$want" ]; then
        echo "Error: cannot parse bundle manifest line: $mline"
        BUNDLE_HASH_BAD=1
        continue
      fi
      rel=$(printf '%s' "$rel" | sed -e 's/\\"/"/g' -e 's/\\\\/\\/g')
      if [ ! -f "$SMOKE_DIR/bundle/$rel" ]; then
        echo "Error: bundle manifest lists $rel but it is not in the archive."
        BUNDLE_HASH_BAD=1
        continue
      fi
      got=$(sha256_file "$SMOKE_DIR/bundle/$rel")
      if [ "$got" != "$want" ]; then
        echo "Error: $rel hash mismatch (manifest $want, archive $got)."
        BUNDLE_HASH_BAD=1
      fi
    done < <(grep '^    "' "$OUT_DIR/$BUNDLE_MANIFEST")
    if [ "$BUNDLE_HASH_BAD" -ne 0 ]; then
      echo "Error: bundle manifest hash check failed."
      exit 1
    fi
    # unzip -t only checks CRCs, so a swapped manifest+sig pair
    # would pass it: verify the signature over the zipped copies.
    jarsec_verify_manifest "$SMOKE_DIR/bundle/$BUNDLE_MANIFEST"
    echo "  smoke test: android bundle OK ($BUNDLE_ZIP_COUNT files, manifest hashes + signature match)"
  fi
else
  echo "Warning: unzip not found — skipping the archive smoke test."
fi

# Aixfy Android app APK: built from the freshly smoke-tested Linux
# binary (the release binary, extracted above) with the hidden
# `aixfy package-apk` command — the APK embeds that same binary
# built for Android arm64, the bundle above, the Termux bootstrap
# and the Gradle launcher jar. It is built only with the bundle
# (--android-bundle): without the bundle there is nothing to
# embed, so a plain release has no APK step. The finished APK
# joins the release assets below (with its .sha256), next to the
# OS archives.
# Signing: the release keystore (signing/apk-release.keystore,
# never committed — see apk/Aixfy APK/packaging/signing.md) signs
# the release; its password comes from AIXFY_APK_KEYSTORE_PASS.
# Without the keystore the APK is debug-signed and MUST NOT be
# distributed as a release — the warning below says so loudly,
# and the file still ships so the owner can install and test it
# now and release-sign it later. --dry-run prints the step and
# builds nothing, like the publish below.
APK_ASSET=""
if $ANDROID_BUNDLE; then
  APK_OUT="$OUT_DIR/aixfy-android-$VERSION.apk"
  if $DRY_RUN; then
    echo "Dry run — would build the Aixfy APK at $APK_OUT (package-apk not run)."
  elif [ -z "${SMOKE_DIR:-}" ] || [ ! -x "$SMOKE_DIR/extract/aixfy" ]; then
    echo "Warning: no smoke-tested Linux binary to build the Aixfy APK from (unzip was not found, so the smoke test never extracted one) — skipping the APK step; the release itself is unaffected." >&2
  else
    echo "Building the Aixfy APK ..."
    if [ -f signing/apk-release.keystore ]; then
      "$SMOKE_DIR/extract/aixfy" package-apk --output "$APK_OUT" --bundle "$OUT_DIR/$BUNDLE_ARCHIVE" --keystore signing/apk-release.keystore
    else
      echo "WARNING: no release keystore at signing/apk-release.keystore — building a DEBUG-signed Aixfy APK. Do NOT distribute this APK as a release; re-run package-apk with the release keystore (see apk/Aixfy APK/packaging/signing.md) before shipping it." >&2
      "$SMOKE_DIR/extract/aixfy" package-apk --output "$APK_OUT" --bundle "$OUT_DIR/$BUNDLE_ARCHIVE" --debug
    fi
    echo "$(sha256_file "$APK_OUT")  aixfy-android-$VERSION.apk" > "$APK_OUT.sha256"
    APK_ASSET="$APK_OUT"
    echo "  aixfy apk: $(wc -c < "$APK_OUT" | tr -d ' ') bytes"
  fi
fi

ls -la "$OUT_DIR"

if $DRY_RUN; then
  echo "Dry run — archives built in $OUT_DIR/, nothing published."
  exit 0
fi

echo "Publishing release $VERSION ..."
# v1.0.0 description is a short intro only: no Added/Updated/Fixed,
# no commit IDs, no code explanations (mirror rule).
NOTES="# Aixfy CLI $VERSION

**Build MIT App Inventor extensions the easy way.**

Write your extension in Java, Kotlin, or Xtend — Aixfy turns it into a ready-to-use \`.aix\` file. Need native power? Add C/C++ libraries with built-in NDK support and call them straight from your extension.

Dependencies resolve with Gradle or Maven — your choice.

And the best part: extensions built with Aixfy come out much smaller than with other tools.

Available for Linux, Windows, macOS, and Android (Termux)."

# --- Mirror atomicity (C-P2-25) -------------------------------------------
# Publishing touches two repos in several steps (delete old releases,
# push the tag to both, create the release on both). A failure
# mid-way used to leave a half-published state behind — e.g. the
# source release created while the mirror create failed, or the
# source release deleted by --replace while the mirror delete
# failed. Everything below tracks what this run changed, and the
# ERR trap armed just before the first mutation rolls it back:
# releases this run created are deleted again, and tags this run
# pushed are restored to the commit they pointed at before the
# run (or deleted again when the run created them) — a tag the run
# re-pointed is never "left as-is" at its new target. A --replace
# deletion cannot be undone, so the failure message names exactly
# which repo lost its old release and says to re-run with --replace.
SOURCE_REPO="RiadDeveloper/aixfy-cli-go"
SOURCE_RELEASE_CREATED=false
MIRROR_RELEASE_CREATED=false
SOURCE_TAG_PUSHED=false
MIRROR_TAG_PUSHED=false
SOURCE_RELEASE_DELETED=false
MIRROR_RELEASE_DELETED=false
tag_exists() { gh api "repos/$1/git/ref/tags/$VERSION" >/dev/null 2>&1; }
# C5-L8: record each tag's pre-run target BEFORE anything
# changes. The old rollback keyed on "pre-existed" and left a
# pre-existing tag alone — but the run itself re-points the tag
# (git tag -f + push, in the --replace path after deleting the
# old tag, and in the normal path over the old target), so
# "pre-existing" did not mean "untouched": a mid-publish failure
# left the mirror tag re-pointed at the new HEAD with no release
# while reporting it was "left as-is". With the old target
# recorded, rollback restores it instead.
tag_sha() { gh api "repos/$1/git/ref/tags/$VERSION" --jq '.object.sha' 2>/dev/null || true; }
SOURCE_TAG_OLD_SHA="$(tag_sha "$SOURCE_REPO")"
MIRROR_TAG_OLD_SHA="$(tag_sha "$MIRROR_REPO")"
# C6-L5: fetch each pre-existing tag's target before anything
# changes, so rollback can restore it. The restore push needs
# the old commit object LOCALLY — that holds for tags this
# script itself pushed (they point at source commits in local
# history), but not for a tag created outside the script (e.g.
# a release created on the mirror through the GitHub web UI,
# whose tag points at the mirror repo's own HEAD, a commit this
# clone never fetched). Without the fetch the restore push
# fails with a missing object and rollback reports INCOMPLETE
# with the re-pointed tag left at the new HEAD. Fetching the
# tag ref with no destination refspec lands the object under
# FETCH_HEAD without touching any local ref; a failed fetch
# only warns (the restore may still work, or fail loudly
# later in rollback).
fetch_old_tag() {
  local repo="$1" sha="$2"
  if [ -n "$sha" ]; then
    git fetch "https://github.com/$repo.git" "refs/tags/$VERSION" >/dev/null 2>&1 || echo "Warning: could not fetch the pre-run target of tag $VERSION on $repo ($sha) — rollback may not be able to restore it." >&2
  fi
}
fetch_old_tag "$SOURCE_REPO" "$SOURCE_TAG_OLD_SHA"
fetch_old_tag "$MIRROR_REPO" "$MIRROR_TAG_OLD_SHA"
# Pre-flight: both repos must be reachable and authenticated BEFORE
# anything is deleted or pushed — a dead token or network must fail
# here, while nothing has changed yet, not halfway through.
for repo in "$SOURCE_REPO" "$MIRROR_REPO"; do
  if ! gh api "repos/$repo" >/dev/null 2>&1; then
    echo "Error: cannot reach GitHub repo $repo (check gh auth and the network) — nothing has been published or deleted."
    exit 1
  fi
done
rollback_publish() {
  # Best-effort only, and never fatal itself: the original failure
  # is what the run reports, this only cleans up after it.
  trap - ERR
  echo "Error: publishing release $VERSION failed — rolling back, so neither repo is left half-published." >&2
  local rb_failed=0
  if $SOURCE_RELEASE_CREATED; then
    echo "Rollback: deleting the release this run created on $SOURCE_REPO ..." >&2
    gh release delete "$VERSION" --repo "$SOURCE_REPO" --yes --cleanup-tag >/dev/null 2>&1 || { echo "Error: rollback could NOT delete release $VERSION on $SOURCE_REPO — it is still published there." >&2; rb_failed=1; }
  elif $SOURCE_TAG_PUSHED; then
    # The run re-pointed this tag at the new HEAD (and, in the
    # --replace path, deleted the old tag first) — restore the
    # pre-run target, or delete the tag when the run created it.
    # The old commit is in local history, so a force-push of the
    # recorded sha restores it exactly.
    if [ -n "$SOURCE_TAG_OLD_SHA" ]; then
      echo "Rollback: restoring tag $VERSION on $SOURCE_REPO to its pre-run target $SOURCE_TAG_OLD_SHA ..." >&2
      git push "https://github.com/$SOURCE_REPO.git" "$SOURCE_TAG_OLD_SHA:refs/tags/$VERSION" --force >/dev/null 2>&1 || { echo "Error: rollback could NOT restore tag $VERSION on $SOURCE_REPO to $SOURCE_TAG_OLD_SHA — it still points at HEAD with no release. Restore it by hand: git push https://github.com/$SOURCE_REPO.git $SOURCE_TAG_OLD_SHA:refs/tags/$VERSION --force" >&2; rb_failed=1; }
    else
      gh api -X DELETE "repos/$SOURCE_REPO/git/refs/tags/$VERSION" >/dev/null 2>&1 || { echo "Error: rollback could NOT delete tag $VERSION on $SOURCE_REPO — it still points at HEAD with no release." >&2; rb_failed=1; }
    fi
  fi
  if $MIRROR_RELEASE_CREATED; then
    echo "Rollback: deleting the release this run created on $MIRROR_REPO ..." >&2
    gh release delete "$VERSION" --repo "$MIRROR_REPO" --yes --cleanup-tag >/dev/null 2>&1 || { echo "Error: rollback could NOT delete release $VERSION on $MIRROR_REPO — it is still published there." >&2; rb_failed=1; }
  elif $MIRROR_TAG_PUSHED; then
    if [ -n "$MIRROR_TAG_OLD_SHA" ]; then
      echo "Rollback: restoring tag $VERSION on $MIRROR_REPO to its pre-run target $MIRROR_TAG_OLD_SHA ..." >&2
      git push "https://github.com/$MIRROR_REPO.git" "$MIRROR_TAG_OLD_SHA:refs/tags/$VERSION" --force >/dev/null 2>&1 || { echo "Error: rollback could NOT restore tag $VERSION on $MIRROR_REPO to $MIRROR_TAG_OLD_SHA — it still points at HEAD with no release. Restore it by hand: git push https://github.com/$MIRROR_REPO.git $MIRROR_TAG_OLD_SHA:refs/tags/$VERSION --force" >&2; rb_failed=1; }
    else
      gh api -X DELETE "repos/$MIRROR_REPO/git/refs/tags/$VERSION" >/dev/null 2>&1 || { echo "Error: rollback could NOT delete tag $VERSION on $MIRROR_REPO — it still points at HEAD with no release." >&2; rb_failed=1; }
    fi
  fi
  if $SOURCE_RELEASE_DELETED || $MIRROR_RELEASE_DELETED; then
    echo "Error: --replace had already deleted the previous release on$(if $SOURCE_RELEASE_DELETED; then echo " $SOURCE_REPO"; fi)$(if $MIRROR_RELEASE_DELETED; then echo " $MIRROR_REPO"; fi) — a deleted release cannot be restored by rollback. Re-run ./scripts/release.sh $VERSION --replace to recreate both releases from the freshly built archives in dist-release/." >&2
  fi
  if [ "$rb_failed" -ne 0 ]; then
    echo "Error: rollback was INCOMPLETE — see the lines above for what is still published. Fix that by hand (or re-run with --replace) before releasing again." >&2
  fi
  echo "Error: release $VERSION was NOT published (rolled back where possible)." >&2
}
# Arm the rollback for the mutation steps below; disarmed once both
# releases exist. (The build and smoke test above are not covered:
# they change nothing on either repo.)
trap 'rollback_publish' ERR
if $REPLACE; then
  for repo in "$SOURCE_REPO" "$MIRROR_REPO"; do
    if release_exists "$repo"; then
      echo "Deleting existing release $VERSION on $repo (--replace) ..."
      gh release delete "$VERSION" --repo "$repo" --yes --cleanup-tag
      if [ "$repo" = "$SOURCE_REPO" ]; then SOURCE_RELEASE_DELETED=true; else MIRROR_RELEASE_DELETED=true; fi
    elif tag_exists "$repo"; then
      gh api -X DELETE "repos/$repo/git/refs/tags/$VERSION" >/dev/null
    fi
  done
fi
# gh release create refuses a local tag that is not on the remote, and
# --replace deletes the remote tag first — so always (re)point the tag
# at HEAD (the release is built from the last commit) and push it
# before creating the release. Without this, a --replace run deletes
# both releases and then fails to recreate either of them.
git tag -f "$VERSION" HEAD
# C3-L7: push the tag to the explicit source repo URL, not
# `origin` — a clone whose origin is a fork would force-push the
# tag there while the mirror release went to the canonical mirror,
# a split-brain publish the ERR-trap rollback cannot repair (it
# deletes releases by --repo on the canonical repos, where nothing
# was created). Same shape as the mirror push below.
git push "https://github.com/$SOURCE_REPO.git" "$VERSION" --force
SOURCE_TAG_PUSHED=true
# The mirror release needs the same tag: gh release create on the
# mirror would otherwise create the tag at that repo's own HEAD,
# and the mirror's v1.0.0 would point at an unrelated commit instead
# of the released one (that is what happened to the live v1.0.0
# mirror tag — it points at the mirror's README-era HEAD, not the
# release commit). Pushing the tag also transfers the commit
# objects; the mirror's branches are untouched.
git push "https://github.com/RiadDeveloper/aixfy-cli.git" "$VERSION" --force
MIRROR_TAG_PUSHED=true
# C7-L7: the release asset list, built once for both repos.
# ARCHIVES holds the seven zips in build order; each ships with
# its .sha256 next to it, then the tools archive + manifest, then
# the bundle assets — but only when present. Expanding an empty
# array under `set -u` is a fatal "unbound variable" on bash 3.2
# (stock macOS /bin/bash) — "${arr[@]}" on an empty array only
# became safe in bash 4.4 (see the canonical_install_dir comment
# in install.sh) — and BUNDLE_ASSETS is empty on every normal
# release (it is only filled by --android-bundle), so the old
# "${BUNDLE_ASSETS[@]}" in both `gh release create` calls below
# died on macOS /bin/bash after both tags were pushed. The length
# check is safe on an empty array on every bash (it expands to
# 0), so the bundle assets are appended only when present, and
# RELEASE_ASSETS itself is non-empty by construction, so
# "${RELEASE_ASSETS[@]}" below is safe on 3.2 too.
RELEASE_ASSETS=()
for _archive in "${ARCHIVES[@]}"; do
  RELEASE_ASSETS+=("$OUT_DIR/$_archive" "$OUT_DIR/$_archive.sha256")
done
RELEASE_ASSETS+=(
  "$OUT_DIR/$TOOLS_ARCHIVE"
  "$OUT_DIR/$TOOLS_ARCHIVE.sha256"
  "$OUT_DIR/$TOOLS_MANIFEST"
  "$OUT_DIR/$TOOLS_MANIFEST.sig"
)
if [ "${#BUNDLE_ASSETS[@]}" -gt 0 ]; then
  RELEASE_ASSETS+=("${BUNDLE_ASSETS[@]}")
fi
if [ -n "$APK_ASSET" ]; then
  RELEASE_ASSETS+=("$APK_ASSET" "$APK_ASSET.sha256")
fi
gh release create "$VERSION" \
  "${RELEASE_ASSETS[@]}" \
  --repo "$SOURCE_REPO" \
  --title "AIXFY $VERSION" \
  --notes "$NOTES"
SOURCE_RELEASE_CREATED=true

# Mirror: the same assets on RiadDeveloper/aixfy-cli, which holds
# only release files. The tag was pushed to the mirror above, so it
# points at the released commit in both repos.
gh release create "$VERSION" \
  "${RELEASE_ASSETS[@]}" \
  --repo "$MIRROR_REPO" \
  --title "AIXFY $VERSION" \
  --notes "$NOTES"
MIRROR_RELEASE_CREATED=true
# Both releases exist: publishing succeeded, so a later failure
# (e.g. printing the URLs below) must NOT roll anything back.
trap - ERR

# C7-L8: both releases are published and the ERR trap is disarmed
# by now — these two `gh release view` calls are pure reporting,
# so a transient failure here must not fail the run: under
# `set -e` a failed command substitution would exit 1 and report
# failure after a successful publish. Tolerate the failure and
# fall back to the tag URL, which is deterministic.
src_url="$(gh release view "$VERSION" --repo "$SOURCE_REPO" --json url -q .url || true)"
mirror_url="$(gh release view "$VERSION" --repo "$MIRROR_REPO" --json url -q .url || true)"
echo "Done: ${src_url:-https://github.com/$SOURCE_REPO/releases/tag/$VERSION}"
echo "Mirror: ${mirror_url:-https://github.com/$MIRROR_REPO/releases/tag/$VERSION}"
