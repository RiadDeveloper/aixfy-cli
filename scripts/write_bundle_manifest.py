#!/usr/bin/env python3
# Writes a bundle manifest: every file under the given stage
# dirs (or the whole stage) with its canonical hash, sorted,
# same shape as the tools manifest. Canonical hashes let the
# phone rebuild jars from the compressed APK payload without
# the manifest calling them changed or tampered.
# Usage: write_bundle_manifest.py <stage> <version> <key_id> <out> [subdir...]
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from canonical_hash import canonical


def main():
    stage, version, key_id, out = sys.argv[1:5]
    subdirs = sys.argv[5:] or ["."]
    files = {}
    for sub in subdirs:
        root = os.path.join(stage, sub)
        for dirpath, _dirnames, filenames in os.walk(root, followlinks=True):
            for name in filenames:
                path = os.path.join(dirpath, name)
                rel = os.path.relpath(path, stage)
                with open(path, "rb") as f:
                    files[rel] = canonical(f.read()).hex()
    manifest = {
        "version": version,
        "key_id": key_id,
        "files": {k: files[k] for k in sorted(files)},
    }
    with open(out, "w") as f:
        json.dump(manifest, f, indent=2)
        f.write("\n")


if __name__ == "__main__":
    main()
