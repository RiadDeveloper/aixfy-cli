# aapt2 native-lib closure

aapt2 as the app runs it: the binary ships as `lib/arm64-v8a/libaapt2.so`
in the APK (see `tools/aapt2`, packed by `aixfy package-apk`), and the
53 shared libraries in this directory are its reachable DT_NEEDED
closure. The app copies them into `<filesDir>/usr/lib/aapt2/` at setup
time and `aixfy apk` prepends that dir to `LD_LIBRARY_PATH` for the
aapt2 child only (via `AIXFY_AAPT2_LIBS`, set by `TermuxSetup.env()`).

## Why this exists

Android 10+ refuses to exec any file under the app's files dir, so the
old first-run apt install (`termux/first-run.sh`, deleted 2026-12-08)
could never run: its bash died with EACCES on the user's Galaxy A50
(`error=13, Permission denied`), and retrying it forever only failed
forever. aapt2 can therefore never come from the Termux prefix, and
shipping the binary alone is not enough either -- it dlopen-fails
without its closure. The closure is the full answer: every library
the loader needs, verified by `readelf`, nothing else.

## Provenance (2026-12-08)

Source: Termux `termux-main` repo, `stable` (`packages.termux.dev`),
aarch64. Exact versions + SHA-256 of the 9 `.deb` files:

| package | version | .deb SHA-256 |
|---|---|---|
| aapt2 | 16.0.0.4-4 | `1b3e4d71…3100050` |
| abseil-cpp | 20260817.0 | `b698963b…c6e2b0` |
| libc++ | 30 | `53d0b84a…99f2ca` |
| libprotobuf | 2:36.2-1 | `daa3b916…440815` |
| zlib | 1.4 | `e3027565…06b2598e` |
| fmt | 1:12.2.1 | `562111c1…9a0b537` |
| libexpat | 2.11.0 | `ac744cb7…fbf1` |
| libpng | 1.6.59 | `32d61f0b…94a10f2b2` |
| libzopfli | 1.0.3-5 | `95cd7cb2…fe40` |

(Full hashes live in `scripts/fetch-aapt2-libs.sh`, which re-fetches
and re-verifies all of this.)

## What ships, and what does not

The 9 `.deb` files hold 102 `.so` files. Only the 53 reachable from
the aapt2 binary over `DT_NEEDED` are here (6,877,064 bytes); the
other 49 are never loaded and were dropped (absl flags, absl
random/distributions, `libzopfli.so`, `libzopflipng.so`,
`libutf8_range.so`, ... -- about 1.8 MB saved). Each file is copied
under its SONAME, never as a symlink: `libexpat.so.1` is the real
`libexpat.so.1.14.0`, `libz.so.1` is the real `libz.so.1.4`. The four
system libs (`libc.so`, `libm.so`, `libdl.so`, `liblog.so`) come from
the device, not from here.

Verified at fetch time (2026-12-08, and re-checked by the fetch
script on every run):

- every `DT_NEEDED` of aapt2 and of every shipped lib resolves to a
  file in this directory or a system lib -- zero unresolved;
- aapt2 itself (3,595,544 bytes) and every shipped `.so` are 16 KB
  ELF aligned (`PT_LOAD p_align >= 0x4000`), the Android 15
  native-lib rule -- the APK build checks this again.

## Re-fetching

Run `scripts/fetch-aapt2-libs.sh "apk/Aixfy APK/aapt2-libs" tools`
from the repo root. It downloads the pinned `.deb` files, verifies
their hashes, recomputes the reachable closure, and rewrites this
directory + `tools/aapt2`. The Termux repo is rolling: when a pinned
`.deb` 404s, bump the versions in that script (and the table above)
to whatever is current and re-run it.

## What is NOT here

`clang`, `cmake`, `gradle`, `git`, `apksigner`, `adb` from the old
`packages.txt` are not in this directory and cannot be installed on
the phone at all (same exec restriction, no apt). `aixfy apk` uses
the bundled `apksigner.jar` through the JVM runner instead; `git`,
`clang`/`cmake` (on-device C/C++ compile) and `adb` are known
limitations until/unless a native-lib seam is built for each of
them the way aapt2 got one here.
