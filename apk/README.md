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
on a background thread: template, then CLI bundle, then — only
once the prefix exists — `first-run.sh` (apt install of
`packages.txt`). Completion is marked by
`<filesDir>/termux-setup/.first-run-ok`, holding the APK's
versionCode and written ONLY when first-run.sh exits 0 (same
scheme as `.template-version` / `.bundle-version`). The marker
is checked on every launch: absent or stale means first-run
re-runs, even when the prefix is already installed — a failed
first run is never sticky again. The cause of the last failure
is persisted next to it in
`<filesDir>/termux-setup/.first-run-status` (one line,
`FAILED_TO_START` when the prefix bash could not be spawned,
`FAILED` with the exit code when the script itself failed) and
cleared on success; a failure is also shown as a Toast naming
the cause and that it will retry on next launch, and the
terminal prints one setup-status line while the marker is
absent.
- `Aixfy APK/packaging/` — `version.txt` (versionCode /
  versionName, bumped per release) and `signing.md` (where the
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
version-marked so an app update re-extracts once) and exports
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
