package com.google.appinventor.components.annotations

import com.google.appinventor.components.annotations.androidmanifest.ProviderElement

/**
 * Annotation to indicate content providers used by a component,
 * copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/UsesContentProviders.java
 * in appinventor-sources). Class-level and method-level (the
 * method form is the conditional, per-block form). Rendered to
 * `<provider>` XML strings in the `"contentProviders"`
 * build-info key.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS, AnnotationTarget.FUNCTION)
annotation class UsesContentProviders(
    val providers: Array<ProviderElement>
)
