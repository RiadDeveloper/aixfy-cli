#!/bin/bash
# release.sh — build AIXFY for Windows, Linux and macOS and publish it as a
# GitHub release, so `aixfy upgrade` can find and install it.
#
# Usage:
#   ./scripts/release.sh [version]        e.g. ./scripts/release.sh v1.0.0
#   ./scripts/release.sh --dry-run        build + zip only, do not publish
#   ./scripts/release.sh --yes            skip the confirmation prompts
#   ./scripts/release.sh --replace        delete an existing release of the
#                                         same version and recreate it from
#                                         the current HEAD (same version =
#                                         replace, per the mirror rule)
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
VERSION=""
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=true ;;
    --yes|--force) YES=true ;;
    --replace) REPLACE=true ;;
    -*) echo "Error: unknown option '$arg' (see --dry-run / --yes / --replace)."; exit 1 ;;
    *) VERSION="$arg" ;;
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
GRADLE_JAR="tools/aixfy-gradle-9.9.2.jar"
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
(cd "$TOOLS_STAGE" && zip -qr "../$TOOLS_ARCHIVE" .)
echo "$(sha256_file "$OUT_DIR/$TOOLS_ARCHIVE")  $TOOLS_ARCHIVE" > "$OUT_DIR/$TOOLS_ARCHIVE.sha256"
# The manifest carries the Ed25519 key id (docs/jar-security.md §1):
# the Go tool selects the verification key from it. Source the keys
# helper here so jarsec_kid is available to the writer; the check
# fails loudly when the keys are missing, before anything ships.
source scripts/jar-security-keys.sh
jarsec_check_keys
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
  if unzip -l "$OUT_DIR/$TOOLS_ARCHIVE" | grep -Eq '(^|/)(dependencies|repository|cache)/'; then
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
else
  echo "Warning: unzip not found — skipping the archive smoke test."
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
if $REPLACE; then
  for repo in "RiadDeveloper/aixfy-cli-go" "$MIRROR_REPO"; do
    if release_exists "$repo"; then
      echo "Deleting existing release $VERSION on $repo (--replace) ..."
      gh release delete "$VERSION" --repo "$repo" --yes --cleanup-tag
    elif gh api "repos/$repo/git/ref/tags/$VERSION" >/dev/null 2>&1; then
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
git push origin "$VERSION" --force
gh release create "$VERSION" \
  "$OUT_DIR/AIXFY-x86_64-windows.zip" \
  "$OUT_DIR/AIXFY-x86_64-windows.zip.sha256" \
  "$OUT_DIR/AIXFY-x86_64-linux.zip" \
  "$OUT_DIR/AIXFY-x86_64-linux.zip.sha256" \
  "$OUT_DIR/AIXFY-x86_64-apple-darwin.zip" \
  "$OUT_DIR/AIXFY-x86_64-apple-darwin.zip.sha256" \
  "$OUT_DIR/AIXFY-arm64-windows.zip" \
  "$OUT_DIR/AIXFY-arm64-windows.zip.sha256" \
  "$OUT_DIR/AIXFY-arm64-linux.zip" \
  "$OUT_DIR/AIXFY-arm64-linux.zip.sha256" \
  "$OUT_DIR/AIXFY-arm64-apple-darwin.zip" \
  "$OUT_DIR/AIXFY-arm64-apple-darwin.zip.sha256" \
  "$OUT_DIR/AIXFY-arm64-android.zip" \
  "$OUT_DIR/AIXFY-arm64-android.zip.sha256" \
  "$OUT_DIR/$TOOLS_ARCHIVE" \
  "$OUT_DIR/$TOOLS_ARCHIVE.sha256" \
  "$OUT_DIR/$TOOLS_MANIFEST" \
  "$OUT_DIR/$TOOLS_MANIFEST.sig" \
  --title "AIXFY $VERSION" \
  --notes "$NOTES"

# Mirror: the same 18 assets on RiadDeveloper/aixfy-cli, which holds
# only release files. The tag there points at that repo's own HEAD.
gh release create "$VERSION" \
  "$OUT_DIR/AIXFY-x86_64-windows.zip" \
  "$OUT_DIR/AIXFY-x86_64-windows.zip.sha256" \
  "$OUT_DIR/AIXFY-x86_64-linux.zip" \
  "$OUT_DIR/AIXFY-x86_64-linux.zip.sha256" \
  "$OUT_DIR/AIXFY-x86_64-apple-darwin.zip" \
  "$OUT_DIR/AIXFY-x86_64-apple-darwin.zip.sha256" \
  "$OUT_DIR/AIXFY-arm64-windows.zip" \
  "$OUT_DIR/AIXFY-arm64-windows.zip.sha256" \
  "$OUT_DIR/AIXFY-arm64-linux.zip" \
  "$OUT_DIR/AIXFY-arm64-linux.zip.sha256" \
  "$OUT_DIR/AIXFY-arm64-apple-darwin.zip" \
  "$OUT_DIR/AIXFY-arm64-apple-darwin.zip.sha256" \
  "$OUT_DIR/AIXFY-arm64-android.zip" \
  "$OUT_DIR/AIXFY-arm64-android.zip.sha256" \
  "$OUT_DIR/$TOOLS_ARCHIVE" \
  "$OUT_DIR/$TOOLS_ARCHIVE.sha256" \
  "$OUT_DIR/$TOOLS_MANIFEST" \
  "$OUT_DIR/$TOOLS_MANIFEST.sig" \
  --repo "$MIRROR_REPO" \
  --title "AIXFY $VERSION" \
  --notes "$NOTES"

echo "Done: $(gh release view "$VERSION" --json url -q .url)"
echo "Mirror: $(gh release view "$VERSION" --repo "$MIRROR_REPO" --json url -q .url)"
