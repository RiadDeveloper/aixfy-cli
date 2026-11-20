#!/bin/bash
# test-install-asset-url.sh — unit-style check of install.sh's asset_url
# parsing against a canned GitHub release JSON. No network, no real
# release: it extracts just the asset_url function from install.sh
# (sourcing install.sh whole would run the installer) and calls it on
# a fixed release payload. Run by CI; run locally with
# ./scripts/test-install-asset-url.sh
set -euo pipefail
cd "$(dirname "$0")/.."

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

# Extract only the asset_url function definition.
sed -n '/^asset_url() {/,/^}/p' install.sh > "$TMP/asset_url.sh"
if ! grep -q "asset_url()" "$TMP/asset_url.sh"; then
  echo "FAIL: could not extract asset_url from install.sh"
  exit 1
fi
# shellcheck disable=SC1091
source "$TMP/asset_url.sh"

# Canned release JSON in the shape the GitHub API returns: each asset
# carries its API "url" before its "name".
cat > "$TMP/release.json" <<'JSON'
{
  "tag_name": "v1.0.0",
  "assets": [
    {"url": "https://api.github.com/repos/RiadDeveloper/aixfy-cli-go/releases/assets/111", "name": "AIXFY-x86_64-linux.zip"},
    {"url": "https://api.github.com/repos/RiadDeveloper/aixfy-cli-go/releases/assets/112", "name": "AIXFY-x86_64-linux.zip.sha256"},
    {"url": "https://api.github.com/repos/RiadDeveloper/aixfy-cli-go/releases/assets/113", "name": "AIXFY-tools-v1.0.0.zip"},
    {"url": "https://api.github.com/repos/RiadDeveloper/aixfy-cli-go/releases/assets/114", "name": "AIXFY-tools-v1.0.0.zip.sha256"}
  ]
}
JSON

check() {
  local got want="$2"
  got=$(asset_url "$TMP/release.json" "$1")
  if [ "$got" != "$want" ]; then
    echo "FAIL: asset_url '$1' returned '$got', want '$want'"
    exit 1
  fi
}

check "AIXFY-x86_64-linux.zip" "https://api.github.com/repos/RiadDeveloper/aixfy-cli-go/releases/assets/111"
check "AIXFY-x86_64-linux.zip.sha256" "https://api.github.com/repos/RiadDeveloper/aixfy-cli-go/releases/assets/112"
check "AIXFY-tools-v1.0.0.zip" "https://api.github.com/repos/RiadDeveloper/aixfy-cli-go/releases/assets/113"
check "AIXFY-tools-v1.0.0.zip.sha256" "https://api.github.com/repos/RiadDeveloper/aixfy-cli-go/releases/assets/114"
# A missing asset must resolve to empty, not to another asset's URL.
check "AIXFY-no-such-asset.zip" ""

echo "asset_url parsing OK (5 checks)"
