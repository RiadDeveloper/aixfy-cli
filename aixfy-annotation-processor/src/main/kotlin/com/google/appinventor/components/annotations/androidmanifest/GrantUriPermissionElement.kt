package com.google.appinventor.components.annotations.androidmanifest

/**
 * Annotation modelling one `<grant-uri-permission>` subelement of
 * a `<provider>`, copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/androidmanifest/GrantUriPermissionElement.java
 * in appinventor-sources).
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class GrantUriPermissionElement(
    val path: String = "",
    val pathPrefix: String = "",
    val pathPattern: String = ""
)
