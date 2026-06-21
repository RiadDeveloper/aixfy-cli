#!/bin/bash
set -e

echo "============================================================"
echo "  Aixfy Go CLI - Packaging Tool (macOS / Linux)"
echo "============================================================"
echo

# 1. Build executable
echo "==> Compiling Go executable..."
go build -o aixfy main.go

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

# 3. Copy compiler & dependencies from project root
echo "==> Bundling local compilers and libraries..."
if [ -d "$AIXFY_HOME/lib" ]; then
    cp -R "$AIXFY_HOME/lib/"* "$DIST_DIR/lib/"
else
    echo "[WARNING] lib directory not found at $AIXFY_HOME/lib"
fi

echo
echo "============================================================"
echo "[SUCCESS] Portable Go CLI package created under dist/"
echo "Folder contains:"
echo "  - dist/aixfy"
echo "  - dist/lib/"
echo "============================================================"
