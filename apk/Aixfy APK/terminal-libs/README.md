# Terminal native-lib closure

The editor's terminal panel runs a real bash on a PTY, inside the
app. The exec'd binaries ship as native libraries in the APK
(`lib/arm64-v8a/libaixfy_bash.so`, `libaixfy_busybox.so`,
`libaixfy_pty.so` — see `tools/native-bash`, `tools/native-busybox`,
`tools/aixfy-pty`, packed by `aixfy package-apk`), and the shared
libraries in this directory are their reachable DT_NEEDED closure.
The app copies them into `<filesDir>/usr/lib/terminal/` at setup
time and the shell puts that dir first on `LD_LIBRARY_PATH`.

Android 10+ refuses to exec any file under the app's files dir, so
bash/busybox can never come from the Termux prefix; shipping the
binaries alone is not enough either — they dlopen-fail without
their closure.

Regenerate with:

    scripts/fetch-terminal.sh "apk/Aixfy APK/terminal-libs" tools

Licenses for every fetched package are in `LICENSES/`, unmodified.
