# On-device C/C++ toolchain

C/C++ extension code compiles on the phone with a bundled
clang/lld, driven directly by the Go CLI (no CMake/Ninja
on-device). This directory holds `toolchain.zip`
(83,342,684 bytes, 4,216 files, 275,644,506 bytes raw): the
shared-library closure, the clang resource headers, and a
trimmed NDK sysroot. Setup extracts it into
`<filesDir>/usr/lib/native-toolchain/`; the three binaries the
app execs ship as native libraries in the APK
(`libaixfy_clang.so`, `libaixfy_lld.so`,
`libaixfy_llvm_strip.so`, from `tools/native-clang`,
`tools/native-lld`, `tools/native-llvm-strip`), because
Android 10+ only lets an app exec from `nativeLibraryDir` —
the same seam as aapt2. `TermuxSetup.env()` points
`AIXFY_CLANG` / `AIXFY_LLD` / `AIXFY_LLVM_STRIP` at those
libraries and `AIXFY_NATIVE_TOOLCHAIN` at the extracted tree;
the CLI prepends `<tree>/lib` to `LD_LIBRARY_PATH` for the
compiler children only.

## What is inside

- `lib/` — the reachable `DT_NEEDED` closure of the three
  binaries (61 MB zipped): `libclang-cpp.so`, `libLLVM.so`,
  `libc++_shared.so`, `libffi.so`, `libz.so.1`,
  `libzstd.so.1`, `libxml2.so.16`, `libiconv.so`,
  `libandroid-glob.so`. System libs (`libc`/`libm`/`libdl`)
  come from the device.
- `resource/` — clang 21 builtin headers plus compiler-rt
  builtins for aarch64/arm/x86_64 Android targets.
- `sysroot/` — trimmed NDK r28c sysroot: all headers
  (including libc++ and `jni.h`); per ABI (arm64-v8a,
  armeabi-v7a, x86_64) the static C++ runtime
  (`libc++_static.a` + `libc++abi.a`, debug-stripped) and
  the per-API 21–35 stubs/crt objects. No static libc/libm,
  no `libc++_shared` (c++_static only, like desktop).
- `LICENSES/` — LLVM license (Apache-2.0 with the LLVM
  exception), the NDK sysroot/toolchain NOTICEs, and every
  Termux package copyright file, unmodified.

## Provenance (2026-12-17)

Host tools from the Termux `termux-main` repo, `stable`,
aarch64: clang/lld/llvm/libllvm 21.1.8-3, libc++ 30,
libffi 3.8.3, libxml2 2.15.4-1, libiconv 1.19.1,
libandroid-glob 0.6-3, zlib 1.4, zstd 1.6.0. Exact `.deb`
SHA-256 pins live in `scripts/fetch-native-toolchain.sh`,
which re-fetches, hash-checks, recomputes the closure,
verifies 16 KB ELF alignment on every shipped binary/lib,
and rewrites this zip deterministically (sorted entries,
1980-01-01 timestamps) plus the three `tools/native-*`
binaries. It needs a local NDK r28c for the sysroot
(`AIXFY_NDK_DIR`). The Termux repo is rolling: when a pinned
`.deb` 404s, bump the versions in that script and re-run it.

## Why direct clang, not CMake

CMake + Ninja on-device would mean two more exec'd binaries
spawning compiler processes through `nativeLibraryDir`, for
the same compile. The CLI instead parses the documented
CMakeLists subset (targets, sources, include dirs,
definitions, compile options, link libraries) and invokes
clang per source, then links with ld.lld itself — a renamed
lld refuses to guess its flavor from argv[0], so Go sets
argv[0]=`ld.lld` and passes `-flavor gnu`. Flags match the
desktop CMake path: `-Oz -flto`, section GC, hidden
visibility, 16 KB page-size linker flags, c++_static.
Unsupported CMake constructs fail loudly on-device naming
the construct; desktop CMake is unchanged.
