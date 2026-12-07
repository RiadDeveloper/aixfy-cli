# build-tools/ — bundled Android SDK build-tools (Android fallback only)

`36.0.0/lib/apksigner.jar` (1,100,545 bytes, SHA-256
`3716d9311e55d2b0918a2fd9d54ba9e406c5f6abeea700b287f11259bc163dec`)
is the apksigner jar from Android SDK build-tools 36.0.0
(`~/workspace/tools/android-sdk/build-tools/36.0.0/lib/apksigner.jar`),
copied verbatim. It is pure Java — no native code — and `aixfy apk`
runs it with `java -jar` through the JVM runner, so there is no exec
hazard on the phone.

Why it is here: on Android the CLI's apksigner resolution had no
bundled fallback — it depended on `$PREFIX/share/java/apksigner.jar`,
i.e. on first-run apt having installed the apksigner package. The
existing bundled build-tools probe in `findBuildToolsPathForGOOS`
(`pkg/commands/apk.go`) already checks a `build-tools/` dir in the
tool tree first, so this jar resolves on the phone with no Go change;
`scripts/release.sh` copies `build-tools/` into the Android bundle
stage (the desktop tools archive deliberately does NOT include it —
that archive is exactly the five manifest-managed dirs).

Deliberately NOT bundled here: `aapt2` (and its 51 apt-only shared
libraries — libfmt, libprotobuf, libpng16, libexpat and the absl
closure — see the 2026-12-08 aapt2 report to the coordinator). Only
the jar ships; binaries stay out.

NOT a managed tool dir (`pkg/commands/upgrade_tools.go`
`managedToolDirs` stays the five dirs): the tools manifest does not
list this jar and `aixfy upgrade` leaves it alone. On the phone it
refreshes with the bundle on every app update. To bump the version,
replace this file with the same path from a newer build-tools and
update the hash above.
