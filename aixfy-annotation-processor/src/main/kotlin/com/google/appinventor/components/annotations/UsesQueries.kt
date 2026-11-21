package com.google.appinventor.components.annotations

import com.google.appinventor.components.annotations.androidmanifest.IntentFilterElement
import com.google.appinventor.components.annotations.androidmanifest.ProviderElement

/**
 * Annotation to describe a `<queries>` entry required by Android
 * SDK 30, copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/UsesQueries.java
 * in appinventor-sources).
 *
 * Deliberate divergence from MIT: MIT's source declares this
 * annotation with NO `@Retention` and NO `@Target` at all, so in
 * Java it has CLASS retention (not RUNTIME, despite what the
 * research report's §4 table claims) and no target restriction.
 * Aixfy gives it RUNTIME retention and CLASS + FUNCTION targets
 * like its siblings, so it behaves the same way at the use sites
 * MIT supports (class-level, and method-level for the
 * conditional per-block form) and the processor reads it through
 * the same mirror path as every other @Uses* annotation.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS, AnnotationTarget.FUNCTION)
annotation class UsesQueries(
    val intents: Array<IntentFilterElement> = [],
    val packageNames: Array<String> = [],
    val providers: Array<ProviderElement> = []
)
