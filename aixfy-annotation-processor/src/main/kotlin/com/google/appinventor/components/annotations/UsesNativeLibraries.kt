package com.google.appinventor.components.annotations

/**
 * Annotation to declare the native libraries (.so files) a component
 * needs at app-build time, copied verbatim in shape from MIT's own
 * annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/UsesNativeLibraries.java
 * in appinventor-sources): the same four fields, the same defaults,
 * the same class-level-only target.
 *
 * Each field is a comma-separated list of `.so` file names. The
 * build-info entries MIT's build server reads are the file name
 * plus an ABI suffix appended *after* `.so` — `libraries()` stays
 * unsuffixed (it maps to the `armeabi/` directory), `v7aLibraries()`
 * gains `-v7a` (`armeabi-v7a/`), `v8aLibraries()` gains `-v8a`
 * (`arm64-v8a/`), `x86_64Libraries()` gains `-x8a` (`x86_64/`).
 * There is no x86 (32-bit) field and no plain-`armeabi` suffix.
 * The physical files ship in the `.aix` at
 * `files/<abi>/<lib>.so`, without any suffix.
 *
 * Native libraries only enter at APK/AAB build time
 * (`AttachNativeLibs` on MIT's build server) — there is no
 * Companion/live-test path for them, so a component that loads one
 * must not do so where the Companion would run it.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class UsesNativeLibraries(
    val libraries: String = "",
    val v7aLibraries: String = "",
    val v8aLibraries: String = "",
    val x86_64Libraries: String = ""
)
