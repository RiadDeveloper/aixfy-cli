#!/bin/bash
# release.sh — build AIXFY for Windows, Linux and macOS and publish it as a
# GitHub release, so `aixfy upgrade` can find and install it.
#
# Usage:
#   ./scripts/release.sh [version]        e.g. ./scripts/release.sh v1.0.0
#   ./scripts/release.sh --dry-run        build + zip only, do not publish
#
# Without a version argument the version is read from
# pkg/utils/constants.go (PackageVersion) and prefixed with "v".
#
# What it publishes (exactly what `aixfy upgrade` looks for):
#   AIXFY-x86_64-windows.zip       (contains aixfy.exe)
#   AIXFY-x86_64-linux.zip         (contains aixfy)
#   AIXFY-x86_64-apple-darwin.zip  (contains aixfy)
#   ... plus a <name>.sha256 checksum file for each archive.
#
# Requirements: go, zip, sha256sum (or shasum), gh (authenticated).
set -euo pipefail

cd "$(dirname "$0")/.."

DRY_RUN=false
VERSION=""
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=true ;;
    *) VERSION="$arg" ;;
  esac
done

PKG_VERSION=$(grep -E 'PackageVersion\s*=' pkg/utils/constants.go | sed -E 's/.*"([^"]+)".*/\1/')
if [ -z "$VERSION" ]; then
  VERSION="v$PKG_VERSION"
fi

# The tag must be "v" + PackageVersion, or `aixfy upgrade` will not
# recognise it as the current version after installing.
if [ "$VERSION" != "v$PKG_VERSION" ]; then
  echo "Warning: tag $VERSION does not match PackageVersion $PKG_VERSION."
  echo "         After upgrading, aixfy will still report v$PKG_VERSION."
  echo "         Bump pkg/utils/constants.go first, or pass v$PKG_VERSION."
  read -r -p "Continue anyway? [y/N] " answer
  case "$answer" in
    y|Y) ;;
    *) echo "Aborted."; exit 1 ;;
  esac
fi

for tool in go zip gh; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "Error: required tool '$tool' is not installed or not on PATH."
    exit 1
  fi
done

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
    read -r -p "Continue anyway? [y/N] " answer
    case "$answer" in
      y|Y) ;;
      *) echo "Aborted."; exit 1 ;;
    esac
  fi
fi

OUT_DIR="dist-release"
rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR"

echo "Building AIXFY $VERSION ..."
# CGO is off: the binary must run on any machine without extra libraries.
# Each OS binary is staged in its own folder so the zip entry is named
# exactly "aixfy" (or "aixfy.exe") at the zip root — that is where
# `aixfy upgrade` looks for it after extracting.
build_and_zip() {
  local goos="$1" archive="$2" binname="$3"
  local stage="$OUT_DIR/stage-$goos"
  mkdir -p "$stage"
  echo "  $goos -> $archive"
  CGO_ENABLED=0 GOOS="$goos" GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o "$stage/$binname" .
  (cd "$stage" && zip -q "../$archive" "$binname")
  echo "$(sha256_file "$OUT_DIR/$archive")  $archive" > "$OUT_DIR/$archive.sha256"
  rm -rf "$stage"
}

build_and_zip windows "AIXFY-x86_64-windows.zip"      "aixfy.exe"
build_and_zip linux   "AIXFY-x86_64-linux.zip"        "aixfy"
build_and_zip darwin  "AIXFY-x86_64-apple-darwin.zip" "aixfy"

# Smoke test: the Linux binary (this machine) must at least start.
# (Rebuild it plainly for the check; the zipped one is identical.)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o "$OUT_DIR/aixfy-smoke" .
"$OUT_DIR/aixfy-smoke" --version >/dev/null
rm -f "$OUT_DIR/aixfy-smoke"
echo "  smoke test: aixfy --version OK"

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
  --title "AIXFY $VERSION" \
  --notes "$NOTES"

echo "Done: $(gh release view "$VERSION" --json url -q .url)"
