package com.google.appinventor.components.annotations

import com.google.appinventor.components.annotations.androidmanifest.FeatureElement

/**
 * Annotation declaring hardware or software features used by a
 * component, copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/UsesFeatures.java
 * in appinventor-sources). MIT dedups features by name within one
 * annotation, preferring `required = true`, and renders each as
 * a `<uses-feature>` string in the `"features"` build-info key.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class UsesFeatures(
    val features: Array<FeatureElement>
)
