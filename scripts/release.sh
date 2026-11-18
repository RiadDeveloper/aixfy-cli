#!/bin/bash
# release.sh — build AIXFY for Windows, Linux and macOS and publish it as a
# GitHub release, so `aixfy upgrade` can find and install it.
#
# Usage:
#   ./scripts/release.sh [version]        e.g. ./scripts/release.sh v1.0.0
#   ./scripts/release.sh --dry-run        build + zip only, do not publish
#   ./scripts/release.sh --yes            skip the confirmation prompts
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
#   ... plus a <name>.sha256 checksum file for each archive.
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
VERSION=""
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=true ;;
    --yes|--force) YES=true ;;
    -*) echo "Error: unknown option '$arg' (see --dry-run / --yes)."; exit 1 ;;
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
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

if ! $DRY_RUN; then
  if gh release view "$VERSION" >/dev/null 2>&1; then
    echo "Error: release $VERSION already exists. Bump the version in pkg/utils/constants.go first."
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
else
  echo "Warning: unzip not found — skipping the archive smoke test."
fi

ls -la "$OUT_DIR"

if $DRY_RUN; then
  echo "Dry run — archives built in $OUT_DIR/, nothing published."
  exit 0
fi

echo "Publishing release $VERSION ..."
NOTES="AIXFY $VERSION

Built from commit $(git rev-parse --short HEAD).

Install / upgrade:
  aixfy upgrade"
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
  --title "AIXFY $VERSION" \
  --notes "$NOTES"

echo "Done: $(gh release view "$VERSION" --json url -q .url)"
