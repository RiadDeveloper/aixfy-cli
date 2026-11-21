package com.google.appinventor.components.annotations.androidmanifest

/**
 * Annotation modelling one `<data>` subelement of an
 * `<intent-filter>`, copied field-for-field from MIT's own
 * annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/androidmanifest/DataElement.java
 * in appinventor-sources). Every field is a String attribute of the
 * `<data>` element; MIT's processor emits only the non-empty ones
 * (elementAttributesToString skips empty values).
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class DataElement(
    val scheme: String = "",
    val host: String = "",
    val port: String = "",
    val path: String = "",
    val pathPrefix: String = "",
    val pathPattern: String = "",
    val mimeType: String = ""
)
