#!/bin/bash
# regenerate-tools-manifest.sh — regenerate + sign the local
# .aixfy-tools-manifest.json at an install root (default: this repo).
#
# The local manifest is the older {"files": {path: sha256}} shape
# (no version/key_id — that shape is the release manifest's); the
# Go verifier reads this one. It covers the five managed tool dirs
# (platform, runtime, compilers, optimizers, tools) — the same set
# upgrade_tools.go calls managedToolDirs. Run it after rebuilding
# any own jar (the rebuild scripts say so), and after any other
# change to the tool tree. The manifest is gitignored install
# state: it is never committed.
#
# Needs: python3 (hashing + JSON) and the jar-signing keys
# (~/.config/aixfy/jar-security/, see docs/jar-security.md).
set -euo pipefail

# Shared JDK bootstrap (repo root, sandbox JDK fallback): scripts/common.sh.
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

ROOT="${1:-$REPO_ROOT}"
MANIFEST="$ROOT/.aixfy-tools-manifest.json"

source "$REPO_ROOT/scripts/jar-security-keys.sh"
# C8R2-02: the manifest path needs only the Ed25519 keypair — the
# manifest-only check, not the full six-file check (which also
# requires the jarsigner keystore + HMAC files that this step never
# uses). A machine with Ed25519 keys but no keystore must still
# get a signed manifest.
jarsec_check_manifest_keys

python3 - "$ROOT" "$MANIFEST" <<'EOF'
import hashlib, json, os, sys
root, manifest = sys.argv[1], sys.argv[2]
files = {}
for d in ["platform", "runtime", "compilers", "optimizers", "tools"]:
    base = os.path.join(root, d)
    for dirpath, _, names in os.walk(base):
        for n in names:
            p = os.path.join(dirpath, n)
            rel = os.path.relpath(p, root).replace(os.sep, "/")
            files[rel] = hashlib.sha256(open(p, "rb").read()).hexdigest()
with open(manifest, "w") as f:
    json.dump({"files": dict(sorted(files.items()))}, f, indent=2)
    f.write("\n")
print(f"wrote {manifest}: {len(files)} entries")
EOF

jarsec_sign_manifest "$MANIFEST"
jarsec_verify_manifest "$MANIFEST"
