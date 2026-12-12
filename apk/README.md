# apk/ — the Aixfy Android app

This folder holds everything the Aixfy Android app is built
from, and nothing else. The app is packaged by the hidden
`aixfy package-apk` command (see `pkg/commands/package_apk.go`),
which embeds the CLI itself — built for Android arm64 — plus the
files below.

## What lives here

- `Aixfy APK/shell/` — the app shell: `AndroidManifest.xml`, the
  Java sources (`*.java`, package `com.riaddeveloper.aixfy`),
  and `res/` (layouts, values, drawables). `LoopbackProxy.java`
  is the localhost proxy the CLI needs for DNS; `MainActivity`
  starts it and the Termux setup on a background thread at launch.
- `Aixfy APK/termux/` — the Termux environment the app sets up
  on first run: `bootstrap/bootstrap-aarch64.zip`,
  `packages.txt`, `first-run.sh`, `TermuxSetup.java`, and
  `cmake/aarch64-termux.cmake` (the toolchain file the CLI's
  Termux-clang native mode uses). `TermuxSetup` also extracts
  the CLI bundle (tool tree + bundled JDK + `aixfy` binary, from
  the `cli/aixfy-android-bundle.zip` asset) into the files
  directory (`AIXFY_HOME`) and the app template (below), and
  exports `AIXFY_APK_TEMPLATE` and `AIXFY_AAPT2` (aapt2 as
  `libaapt2.so` in the native-library dir, shipped by
  `package-apk`, so `aixfy apk` never depends on the
  apt-installed aapt2).

## First-run setup contract

On every launch `MainActivity` runs `TermuxSetup.setupIfNeeded`
on a background thread: template, CLI bundle, Termux bootstrap
prefix, aapt2 library closure — all plain file extraction, no
exec from the prefix (Android 10+ refuses it). Freshness is
decided by CONTENT, not versionCode: `package-apk` stamps the
APK with `assets/cli/aixfy-content.identity` (one
`key=sha256hex` line per extracted payload; the bundle hash
covers the bundle's signed manifest, which hashes every bundle
file), and each extracted tree carries a marker naming the
identity it was extracted from (`.bundle-version`,
`.template-version`, `.aapt2-libs-version`,
`termux-setup/.bootstrap-identity`, and
`termux-setup/.setup-ok` for the whole). Same content skips,
changed content re-extracts exactly once — versionCode is
frozen at 2 across v1.0.0 replace releases, so the old
versionCode markers left every extracted tree stale across
updates. Markers are deleted before extraction and written
last, user data (`dependencies/`, `cache/`, `temp/`, prefix
`home/`) is never deleted, and running compiler daemons are
stopped best-effort before the bundle tree is replaced. The
cause of the last setup failure is persisted in
`<filesDir>/termux-setup/.setup-status` and cleared on success.
- `Aixfy APK/packaging/` — `version.txt` (versionCode 2 /
  versionName 1.0.0, both frozen) and `signing.md` (where the
  release keystore plugs in).

## What does NOT live here

- The CLI source itself (`pkg/`, repo root) — the APK embeds a
  binary built from it at release time.
- The CLI bundle zip (`dist-release/aixfy-android-bundle.zip`,
  built by `scripts/release.sh --android-bundle`) — shipped as
  an APK asset. The Gradle launcher jar
  (`tools/aixfy-gradle-9.9.3.jar`) is shipped as its own asset
  only when the bundle does not already carry it (newer bundles
  include it under `tools/`; the released v1.0.0 bundle does not,
  so the standalone copy is used there).
- Any keystore. The release keystore lives at
  `signing/apk-release.keystore` (repo root, gitignored, never
  committed); the debug keystore at
  `~/.aixfy/apk-debug.keystore`. Nothing under `apk/` is ever a
  key.
- Build outputs. `package-apk` builds in a fresh temp dir and
  writes only the finished APK (default `out/aixfy.apk`).

## On-device rebuild

`package-apk` also embeds the whole template (shell + Termux
files + packaging, except the bootstrap zip, which already
ships as its own asset) under `assets/apk-template/` in the
APK. On first run the app extracts it to
`<filesDir>/apk-template` (`TermuxSetup.installTemplate`,
identity-marked so a changed template re-extracts once) and exports
`AIXFY_APK_TEMPLATE` to every CLI run, so `aixfy package-apk`
works on the phone too — it resolves the template from that
env var instead of the install tree.

## Auto-pickup

The APK embeds the CLI binary built from the repo at release
time, and the shell discovers the CLI's commands at runtime
(`libaixfy.so __complete ""`). When new functions are added to
the CLI later, the app picks them up automatically on the next
build — no app-side change is needed for new commands.

## Removal

To remove the APK entirely:

1. Delete this `apk/` folder.
2. Delete `pkg/commands/package_apk.go`,
   `pkg/commands/package_apk_test.go`, `pkg/commands/zipalign.go`
   and `pkg/commands/zipalign_test.go`.
3. Remove the `newPackageApkCmd()` call from the `AddCommand`
   line in `pkg/commands/runner.go`.
4. Remove the APK step (and the `APK_ASSET` lines) from
   `scripts/release.sh`.

That is the whole seam: no other file imports anything from the
APK code, so the CLI still compiles after steps 1–4. Two things
may stay or go with it, one line each: the Termux-like Gradle
exception in `pkg/commands/deps.go`, the Termux-clang mode in
`pkg/commands/native_cpp.go`, and the Termux-env check in
`pkg/commands/doctor.go` all hang off `termuxLikeEnv()` in
`doctor.go` and keep compiling either way — reverting them is
optional. If the bundle should go back to Maven-only, restore
the `rm -f "$BUNDLE_STAGE/tools/aixfy-gradle-9.9.3.jar"` line in
`scripts/release.sh` (the bundle grows ~134 MB while the jar is
included).
