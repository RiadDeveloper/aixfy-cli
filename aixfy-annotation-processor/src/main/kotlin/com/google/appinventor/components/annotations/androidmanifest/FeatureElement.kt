package com.google.appinventor.components.annotations.androidmanifest

/**
 * Annotation modelling one `<uses-feature>` element, copied
 * field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/androidmanifest/FeatureElement.java
 * in appinventor-sources). MIT's processor dedups features by
 * name, preferring `required = true`, and renders
 * `<uses-feature android:name="..." android:required="...">`,
 * adding `android:glEsVersion` only when it is not -1.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class FeatureElement(
    val name: String,
    val required: Boolean = false,
    val glEsVersion: Int = -1
)
