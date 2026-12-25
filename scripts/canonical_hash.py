#!/usr/bin/env python3
# Canonical hash of a file, same algorithm as
# pkg/jarsecurity/canonical.go: a zip-like file hashes its
# entry names and contents recursively, so the same jar packed
# stored, deflated, or rebuilt on the phone hashes the same.
# A plain file hashes as itself. Prints the hex digest.
import hashlib
import io
import sys
import zipfile


def canonical(data):
    if len(data) < 4 or data[:2] != b"PK":
        return hashlib.sha256(data).digest()
    try:
        z = zipfile.ZipFile(io.BytesIO(data))
        infos = z.infolist()
    except Exception:
        return hashlib.sha256(data).digest()
    if not infos:
        return hashlib.sha256(data).digest()
    h = hashlib.sha256()
    for info in infos:
        name = info.filename
        h.update(name.encode())
        h.update(b"\0")
        if name.endswith("/"):
            h.update(b"\0")
            continue
        try:
            content = z.read(info)
        except Exception:
            return hashlib.sha256(data).digest()
        h.update(canonical(content))
        h.update(b"\0")
    return h.digest()


if __name__ == "__main__":
    with open(sys.argv[1], "rb") as f:
        print(canonical(f.read()).hex())
