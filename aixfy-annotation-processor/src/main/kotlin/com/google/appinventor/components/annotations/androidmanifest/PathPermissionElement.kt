package com.google.appinventor.components.annotations.androidmanifest

/**
 * Annotation modelling one `<path-permission>` subelement of a
 * `<provider>`, copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/androidmanifest/PathPermissionElement.java
 * in appinventor-sources).
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class PathPermissionElement(
    val path: String = "",
    val pathPrefix: String = "",
    val pathPattern: String = "",
    val permission: String = "",
    val readPermission: String = "",
    val writePermission: String = ""
)
