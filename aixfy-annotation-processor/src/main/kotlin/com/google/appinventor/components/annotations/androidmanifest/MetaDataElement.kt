package com.google.appinventor.components.annotations.androidmanifest

/**
 * Annotation modelling one `<meta-data>` element, copied
 * field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/androidmanifest/MetaDataElement.java
 * in appinventor-sources).
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class MetaDataElement(
    val name: String,
    val resource: String = "",
    val value: String = ""
)
