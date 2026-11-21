package com.google.appinventor.components.annotations

/**
 * Annotation to indicate library files required by a component,
 * copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/UsesLibraries.java
 * in appinventor-sources). The names go verbatim into the
 * `"libraries"` build-info key. MIT's build server reads `.aar`
 * entries from the extension's `aars/` directory and `.jar`
 * entries from its `files/` directory, so a name listed here must
 * name a file the extension actually ships (a shipped AAR, or a
 * plain jar shipped whole via `shared_deps:`) — a name with no
 * file behind it fails the aixfy build loudly instead of failing
 * later, generically, at app-build time.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class UsesLibraries(
    val libraries: String = "",
    val value: Array<String> = []
)
