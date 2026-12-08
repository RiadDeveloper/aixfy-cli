#!/bin/bash
# Fetch the aapt2 binary + its shared-library closure from the Termux
# package repo, and lay them out for the Android app build:
#   $1 = the aapt2-libs dir (the .so files, one per SONAME)
#   $2 = the tools dir (the aapt2 binary itself)
#
# Usage (from the repo root):
#   scripts/fetch-aapt2-libs.sh <aapt2-libs-dir> <tools-dir>
# (the two directories are the template's aapt2-libs dir and the
# repo's tools dir, in that order).
#
# The two directories are arguments (not literals) on purpose: this
# script must not name the template dir, so it stays out of the
# removability seam the APK test enforces.
#
# Why this exists: Android 10+ refuses to exec any file under the
# app's files dir, so the old first-run apt install can never run
# and aapt2 can never come from the Termux prefix. aapt2 ships
# instead as a native library in the APK (the binary, $2/aapt2)
# plus its DT_NEEDED closure (the .so files, $1), which the app
# copies into <filesDir>/usr/lib/aapt2 at setup time. Only the
# reachable closure ships -- the .debs hold 102 .so files and 49
# of them are never loaded by aapt2 (absl flags, zopfli, ...).
#
# Pins: exact package versions + SHA-256, from the termux-main
# "stable" repo on 2026-12-08. The repo is rolling, so a pinned
# .deb disappears once its version rolls out: when this script
# 404s, bump the versions here (and in the aapt2-libs README) to
# whatever is current, re-run it, and re-verify the closure below.
# The downloaded .debs are hash-checked before anything is used.
#
# Requires: curl, ar, tar (or bsdtar), readelf, python3.
set -euo pipefail

LIBS_DIR="${1:?usage: $0 <aapt2-libs-dir> <tools-dir>}"
TOOLS_DIR="${2:?usage: $0 <aapt2-libs-dir> <tools-dir>}"
BASE="https://packages.termux.dev/apt/termux-main"

# name|version|filename|sha256 -- in dependency order (aapt2 first).
PKGS=(
"aapt2|16.0.0.4-4|pool/main/a/aapt2/aapt2_16.0.0.4-4_aarch64.deb|1b3e4d716670d78fed4a66e04a1ba92827a36fe3000e9bef98208392f3100050"
"abseil-cpp|20260817.0|pool/main/a/abseil-cpp/abseil-cpp_20260817.0_aarch64.deb|b698963bb7096494ad928ce89cd869a53e6adf0b05f5f407b40fda9c85c6e2b0"
"libc++|30|pool/main/libc/libc++/libc++_30_aarch64.deb|53d0b84a7ba7459024257cb94d5b136fe13ef858567f65a8064b35950799f2ca"
"libprotobuf|2:36.2-1|pool/main/libp/libprotobuf/libprotobuf_2:36.2-1_aarch64.deb|daa3b9169e094644ba95c35d40a5cc283473144decc7dae8396c49cc51440815"
"zlib|1.4|pool/main/z/zlib/zlib_1.4_aarch64.deb|e3027565ae50bcd8ba5113c988b589754ae192c9cc3e6afbe3e4ed7c06b2598e"
"fmt|1:12.2.1|pool/main/f/fmt/fmt_1:12.2.1_aarch64.deb|562111c110ef5b8ebdfd0688c8d63c890aa255e0091567d2fabbe86f49a0b537"
"libexpat|2.11.0|pool/main/libe/libexpat/libexpat_2.11.0_aarch64.deb|ac744cb7cd047997da4410ca11d356ca9c952aa474b14a0032414d5677e0fbf1"
"libpng|1.6.59|pool/main/libp/libpng/libpng_1.6.59_aarch64.deb|32d61f0b1a60cf7283aa3a80e288737493df2c6b84c8c749606b77c94a10f2b2"
"libzopfli|1.0.3-5|pool/main/libz/libzopfli/libzopfli_1.0.3-5_aarch64.deb|95cd7cb2209fbafb25825f5fcd4f86f021512175608e038b1c3d8d3fa0a4fe40"
)

for cmd in curl ar tar readelf python3; do
    command -v "$cmd" >/dev/null 2>&1 || { echo "fetch-aapt2-libs: missing required tool: $cmd" >&2; exit 1; }
done

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

mkdir -p "$LIBS_DIR" "$TOOLS_DIR"
cd "$WORK"

for spec in "${PKGS[@]}"; do
    name="${spec%%|*}"; rest="${spec#*|}"
    version="${rest%%|*}"; rest="${rest#*|}"
    file="${rest%%|*}"; sha="${rest#*|}"
    deb="$(basename "$file")"
    echo "fetch: $name $version"
    curl -sSL --max-time 120 -o "$deb" "$BASE/$file"
    echo "$sha  $deb" | sha256sum -c -
    dir="x-$name"
    mkdir -p "$dir"
    (cd "$dir" && ar x "../$deb" && tar -xf data.tar.xz)
done

# Reachable closure: BFS from the aapt2 binary over DT_NEEDED,
# each file copied under its SONAME; every shipped file must be
# 16 KB aligned (Android 15 native-lib rule). The python step
# prints the manifest and fails on any missing lib or misalignment.
AAPT2_BIN="$WORK/x-aapt2/data/data/com.termux/files/usr/bin/aapt2"
python3 - "$WORK" "$LIBS_DIR" "$TOOLS_DIR" "$AAPT2_BIN" <<'PYEOF'
import glob, os, re, shutil, subprocess, sys

work, libs_dir, tools_dir, aapt2 = sys.argv[1:5]

def sh(cmd):
    return subprocess.run(cmd, shell=True, capture_output=True, text=True).stdout

def soname(path):
    out = sh(f"readelf -d {path}")
    m = re.search(r'\(SONAME\)[^[]*\[([^\]]+)\]', out)
    return m.group(1) if m else os.path.basename(path)

def needed(path):
    return re.findall(r'\(NEEDED\)[^[]*\[([^\]]+)\]', sh(f"readelf -d {path}"))

def aligned(path):
    for line in sh(f"readelf -lW {path}").splitlines():
        if 'LOAD' in line:
            parts = line.split()
            if len(parts) >= 7:
                try:
                    if int(parts[-1], 16) < 0x4000:
                        return False
                except ValueError:
                    pass
    return True

libs = {}
for p in glob.glob(f'{work}/x-*/data/data/com.termux/files/usr/lib/*.so*'):
    if os.path.islink(p) or not os.path.isfile(p):
        continue
    libs[soname(p)] = p

SYSTEM = {'libc.so', 'libm.so', 'libdl.so', 'liblog.so', 'libandroid.so'}
reach, stack = set(), needed(aapt2)
while stack:
    n = stack.pop()
    if n in reach:
        continue
    reach.add(n)
    if n in libs:
        stack += needed(libs[n])

missing = [n for n in reach if n not in libs and n not in SYSTEM]
if missing:
    print(f"fetch-aapt2-libs: UNRESOLVED libs: {missing}", file=sys.stderr)
    sys.exit(1)

for f in glob.glob(os.path.join(libs_dir, '*.so*')):
    os.remove(f)
total = 0
for name in sorted(n for n in reach if n in libs):
    src = libs[name]
    dst = os.path.join(libs_dir, name)
    shutil.copyfile(src, dst)
    os.chmod(dst, 0o644)
    if not aligned(dst):
        print(f"fetch-aapt2-libs: {name} is not 16 KB aligned", file=sys.stderr)
        sys.exit(1)
    total += os.path.getsize(dst)
    print(f"  {name} {os.path.getsize(dst)}")

shutil.copyfile(aapt2, os.path.join(tools_dir, 'aapt2'))
os.chmod(os.path.join(tools_dir, 'aapt2'), 0o755)
if not aligned(aapt2):
    print("fetch-aapt2-libs: aapt2 is not 16 KB aligned", file=sys.stderr)
    sys.exit(1)
print(f"aapt2 {os.path.getsize(aapt2)} -> {tools_dir}/aapt2")
print(f"shipped {len([n for n in reach if n in libs])} libs, {total} bytes + aapt2")
PYEOF

echo "fetch-aapt2-libs: done."
