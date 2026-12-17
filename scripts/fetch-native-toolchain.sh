#!/bin/bash
# Fetch the on-device C/C++ toolchain (arm64 clang + lld +
# llvm-strip, their shared-library closure, the clang resource
# headers, and a trimmed NDK sysroot) and lay it out for the
# Android app build:
#   $1 = the native-toolchain dir (toolchain.zip lands here)
#   $2 = the tools dir (the three exec'd binaries land here as
#        native-clang / native-lld / native-llvm-strip)
#
# Usage (from the repo root):
#   scripts/fetch-native-toolchain.sh <native-toolchain-dir> <tools-dir>
#
# Why this exists: Android 10+ refuses to exec any file under the
# app's files dir, so clang/cmake can never be apt-installed into
# the Termux prefix. The three binaries ship as native libraries
# in the APK (libaixfy_clang.so / libaixfy_lld.so /
# libaixfy_llvm_strip.so, exec'd from nativeLibraryDir, same seam
# as aapt2); everything they only READ or dlopen -- the
# DT_NEEDED closure, the resource dir, the sysroot -- ships in
# toolchain.zip, which setup extracts into the prefix. The Go
# side drives clang directly (no CMake/Ninja on-device) and
# links with ld.lld itself: a renamed lld refuses to guess its
# flavor from argv[0], so Go sets argv[0]="ld.lld" and passes
# -flavor gnu.
#
# Sources, pinned: Termux termux-main "stable" aarch64 .debs for
# the host tools (clang/lld/llvm 21.1.8-3 and their closure),
# plus the local NDK r28c sysroot for the target side (headers,
# libc++_static, per-API stubs/crt for arm64-v8a + armeabi-v7a +
# x86_64, compiler-rt builtins). The NDK is NOT downloaded here:
# point AIXFY_NDK_DIR at an r28c install (default
# ~/workspace/tools/android-sdk/ndk/28.2.13676358). The sysroot
# archives are debug-stripped (libc++_static.a 15 MB -> 2.4 MB;
# the shipped .so is stripped at staging anyway).
#
# Licenses ship inside toolchain.zip under LICENSES/: LLVM is
# Apache-2.0 with the LLVM exception, the NDK sysroot carries
# its NOTICE, and every Termux package's copyright file is
# included unmodified.
#
# The Termux repo is rolling: when a pinned .deb 404s, bump the
# versions below to whatever is current and re-run; every .deb
# is SHA-256 checked before anything is used.
#
# Requires: curl, ar, tar, readelf, python3, an NDK r28c.
set -euo pipefail

TOOLCHAIN_DIR="${1:?usage: $0 <native-toolchain-dir> <tools-dir>}"
TOOLS_DIR="${2:?usage: $0 <native-toolchain-dir> <tools-dir>}"
# Absolutize: the script cds into its work dir below.
mkdir -p "$TOOLCHAIN_DIR" "$TOOLS_DIR"
TOOLCHAIN_DIR="$(cd "$TOOLCHAIN_DIR" && pwd)"
TOOLS_DIR="$(cd "$TOOLS_DIR" && pwd)"
BASE="https://packages.termux.dev/apt/termux-main"
NDK_DIR="${AIXFY_NDK_DIR:-$HOME/workspace/tools/android-sdk/ndk/28.2.13676358}"
NDK_LLVM="$NDK_DIR/toolchains/llvm/prebuilt/linux-x86_64"

if [ ! -f "$NDK_LLVM/sysroot/usr/include/jni.h" ]; then
    echo "fetch-native-toolchain: NDK sysroot not found under $NDK_DIR" >&2
    echo "  install NDK r28c (https://dl.google.com/android/repository/android-ndk-r28c-linux.zip)" >&2
    echo "  and set AIXFY_NDK_DIR to the extracted directory." >&2
    exit 1
fi

# name|version|filename|sha256
PKGS=(
"clang|21.1.8-3|pool/main/c/clang/clang_21.1.8-3_aarch64.deb|9fb565013b96ce10abd8f8f217aaebb48f72873f53acbf8886329bcea841a21c"
"lld|21.1.8-3|pool/main/l/lld/lld_21.1.8-3_aarch64.deb|6299c8fdff59dcff972f6b444805bcdb211c2bd797a64d2ddb3875e699f30630"
"llvm|21.1.8-3|pool/main/l/llvm/llvm_21.1.8-3_aarch64.deb|2d17e4dde485cae71e6872d19ce1d44555789208708b4e0fd15ebf6818a146d3"
"libllvm|21.1.8-3|pool/main/libl/libllvm/libllvm_21.1.8-3_aarch64.deb|5056a73f2645fc9c0759e6f94a1bd6edcf36305acaef58dc685211ced9cc2a02"
"libc++|30|pool/main/libc/libc++/libc++_30_aarch64.deb|53d0b84a7ba7459024257cb94d5b136fe13ef858567f65a8064b35950799f2ca"
"libffi|3.8.3|pool/main/libf/libffi/libffi_3.8.3_aarch64.deb|b02d4d1ce52c70c621f2c550d4b79b465b5ab4b89a0f29719657ccef946de73b"
"libxml2|2.15.4-1|pool/main/libx/libxml2/libxml2_2.15.4-1_aarch64.deb|d315861bbcf716cfb088f53cddab9fb6a96430cc66769f79774cc69c2f53bcff"
"libiconv|1.19.1|pool/main/libi/libiconv/libiconv_1.19.1_aarch64.deb|a1c6323eff4f660e16ae6f5832356444b3269c19a4f61146355a49e7c4be5ed1"
"libandroid-glob|0.6-3|pool/main/liba/libandroid-glob/libandroid-glob_0.6-3_aarch64.deb|2276ae8adedf0db76c2f4ffc94cc4cceb2f4f5d78e021b54e2e046d1233e7826"
"zlib|1.4|pool/main/z/zlib/zlib_1.4_aarch64.deb|e3027565ae50bcd8ba5113c988b589754ae192c9cc3e6afbe3e4ed7c06b2598e"
"zstd|1.6.0|pool/main/z/zstd/zstd_1.6.0_aarch64.deb|c487af7d68664585cc5187330acc7a7a054614cb742fcbb1d8a62e214bb3368a"
)

for cmd in curl ar tar readelf python3; do
    command -v "$cmd" >/dev/null 2>&1 || { echo "fetch-native-toolchain: missing required tool: $cmd" >&2; exit 1; }
done

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$TOOLCHAIN_DIR" "$TOOLS_DIR"

cd "$WORK"
for spec in "${PKGS[@]}"; do
    name="${spec%%|*}"; rest="${spec#*|}"
    version="${rest%%|*}"; rest="${rest#*|}"
    file="${rest%%|*}"; sha="${rest#*|}"
    deb="$(basename "$file")"
    echo "fetch: $name $version"
    curl -sSL --max-time 300 -o "$deb" "$BASE/$file"
    echo "$sha  $deb" | sha256sum -c -
    dir="x-$name"
    mkdir -p "$dir"
    (cd "$dir" && ar x "../$deb" && tar -xf data.tar.xz)
done

# Assemble the trimmed tree + deterministic toolchain.zip, copy
# the three exec'd binaries to the tools dir, and verify: the
# DT_NEEDED closure resolves inside the tree (or to a system
# lib), and every shipped ELF is 16 KB aligned.
python3 - "$WORK" "$TOOLCHAIN_DIR" "$TOOLS_DIR" "$NDK_LLVM" <<'PYEOF'
import os, shutil, subprocess, sys, zipfile

work, toolchain_dir, tools_dir, ndk_llvm = sys.argv[1:5]
prefix = "data/data/com.termux/files/usr"

def pkg_file(pkg, rel):
    p = os.path.join(work, "x-" + pkg, prefix, rel)
    if not os.path.exists(p):
        sys.exit(f"fetch-native-toolchain: {pkg} has no {rel}")
    return p

tree = os.path.join(work, "tree")
os.makedirs(tree)

# The three binaries the app execs from nativeLibraryDir.
binaries = {
    "native-clang": pkg_file("clang", "bin/clang-21"),
    "native-lld": pkg_file("lld", "bin/lld"),
    # llvm-strip is a symlink to llvm-objcopy; argv[0] decides.
    "native-llvm-strip": pkg_file("llvm", "bin/llvm-objcopy"),
}
for name, src in binaries.items():
    shutil.copy(src, os.path.join(tools_dir, name))
    os.chmod(os.path.join(tools_dir, name), 0o755)

# DT_NEEDED closure of the three binaries, one file per SONAME.
# (BFS verified below; this list is what the BFS must find.)
closure = [
    ("clang", "lib/libclang-cpp.so", "libclang-cpp.so"),
    ("libllvm", "lib/libLLVM.so", "libLLVM.so"),
    ("libc++", "lib/libc++_shared.so", "libc++_shared.so"),
    ("libffi", "lib/libffi.so", "libffi.so"),
    ("zlib", "lib/libz.so.1.4", "libz.so.1"),
    ("zstd", "lib/libzstd.so.1.6.0", "libzstd.so.1"),
    ("libxml2", "lib/libxml2.so.16", "libxml2.so.16"),
    ("libiconv", "lib/libiconv.so", "libiconv.so"),
    ("libandroid-glob", "lib/libandroid-glob.so", "libandroid-glob.so"),
]
os.makedirs(os.path.join(tree, "lib"))
for pkg, rel, soname in closure:
    shutil.copy(pkg_file(pkg, rel), os.path.join(tree, "lib", soname))

# Clang resource dir: builtin headers from the Termux clang
# package, compiler-rt builtins per target ABI from the NDK
# (Termux's compiler-rt only covers the aarch64 host target).
shutil.copytree(pkg_file("clang", "lib/clang/21/include"),
                os.path.join(tree, "resource", "include"))
os.makedirs(os.path.join(tree, "resource", "lib", "linux"))
for arch in ("aarch64", "arm", "x86_64"):
    name = f"libclang_rt.builtins-{arch}-android.a"
    shutil.copy(os.path.join(ndk_llvm, "lib/clang/19/lib/linux", name),
                os.path.join(tree, "resource", "lib", "linux", name))

# Trimmed NDK sysroot: all headers; per triple the static C++
# runtime + per-API stubs/crt (21-35). No static libc/libm, no
# libc++_shared (c++_static only, like desktop), no riscv/i686.
shutil.copytree(os.path.join(ndk_llvm, "sysroot/usr/include"),
                os.path.join(tree, "sysroot", "usr", "include"))
strip = os.path.join(ndk_llvm, "bin", "llvm-strip")
for triple in ("aarch64-linux-android", "arm-linux-androideabi",
               "x86_64-linux-android"):
    src = os.path.join(ndk_llvm, "sysroot/usr/lib", triple)
    dst = os.path.join(tree, "sysroot", "usr", "lib", triple)
    os.makedirs(dst)
    for f in ("libc++_static.a", "libc++abi.a", "libstdc++.a",
              "libcompiler_rt-extras.a"):
        if os.path.exists(os.path.join(src, f)):
            shutil.copy(os.path.join(src, f), dst)
            subprocess.run([strip, "--strip-debug",
                            os.path.join(dst, f)], check=True)
    for api in range(21, 36):
        if os.path.isdir(os.path.join(src, str(api))):
            shutil.copytree(os.path.join(src, str(api)),
                            os.path.join(dst, str(api)))

# Licenses: LLVM + NDK NOTICE + every package copyright file.
lic = os.path.join(tree, "LICENSES")
os.makedirs(lic)
shutil.copy(pkg_file("libllvm", "share/doc/libllvm/LICENSE.TXT"),
            os.path.join(lic, "llvm-LICENSE.txt"))
shutil.copy(os.path.join(ndk_llvm, "sysroot", "NOTICE"),
            os.path.join(lic, "ndk-sysroot-NOTICE.txt"))
shutil.copy(os.path.join(ndk_llvm, "NOTICE"),
            os.path.join(lic, "ndk-toolchain-NOTICE.txt"))
for pkg in ("clang", "lld", "llvm", "libllvm", "libc++", "libffi",
            "libxml2", "libiconv", "libandroid-glob", "zlib", "zstd"):
    for rel in (f"share/doc/{pkg}/copyright",):
        p = os.path.join(work, "x-" + pkg, prefix, rel)
        if os.path.exists(p):
            shutil.copy(p, os.path.join(lic, pkg + "-copyright.txt"))

# Verify closure + 16 KB alignment on every shipped ELF.
system_libs = {"libc.so", "libm.so", "libdl.so", "liblog.so"}
shipped = {soname for _, _, soname in closure}
def needed_and_align(path):
    out = subprocess.run(["readelf", "-d", "-lW", path],
                         capture_output=True, text=True).stdout
    needed, aligns = [], []
    for line in out.splitlines():
        if "(NEEDED)" in line:
            needed.append(line.split("[")[1].rstrip("]"))
        if line.strip().startswith("LOAD"):
            aligns.append(int(line.split()[-1], 16))
    return needed, aligns

elfs = [os.path.join(tools_dir, n) for n in binaries]
elfs += [os.path.join(tree, "lib", s) for s in shipped]
for path in elfs:
    needed, aligns = needed_and_align(path)
    for n in needed:
        if n not in shipped and n not in system_libs:
            sys.exit(f"fetch-native-toolchain: {path} needs {n}, "
                     "which is not in the closure")
    if not aligns or min(aligns) < 0x4000:
        sys.exit(f"fetch-native-toolchain: {path} is not 16 KB aligned")

# Deterministic zip: sorted entries, fixed timestamp.
zip_path = os.path.join(toolchain_dir, "toolchain.zip")
entries = []
for root, dirs, files in os.walk(tree):
    dirs.sort()
    for f in sorted(files):
        full = os.path.join(root, f)
        entries.append((os.path.relpath(full, tree), full))
with zipfile.ZipFile(zip_path, "w", zipfile.ZIP_DEFLATED,
                     compresslevel=9) as z:
    for rel, full in entries:
        info = zipfile.ZipInfo(rel, date_time=(1980, 1, 1, 0, 0, 0))
        info.compress_type = zipfile.ZIP_DEFLATED
        info.external_attr = 0o644 << 16
        with open(full, "rb") as fh:
            z.writestr(info, fh.read())

total = sum(os.path.getsize(f) for _, f in entries)
print(f"toolchain.zip: {len(entries)} files, {total} bytes raw, "
      f"{os.path.getsize(zip_path)} bytes zipped")
for name in binaries:
    print(f"{name}: {os.path.getsize(os.path.join(tools_dir, name))} bytes")
PYEOF
echo "done: $TOOLCHAIN_DIR/toolchain.zip + $TOOLS_DIR/native-{clang,lld,llvm-strip}"
