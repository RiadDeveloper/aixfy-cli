package com.google.appinventor.components.annotations.androidmanifest

/**
 * Annotation modelling one `<category>` subelement of an
 * `<intent-filter>`, copied field-for-field from MIT's own
 * annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/androidmanifest/CategoryElement.java
 * in appinventor-sources).
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class CategoryElement(
    val name: String
)
