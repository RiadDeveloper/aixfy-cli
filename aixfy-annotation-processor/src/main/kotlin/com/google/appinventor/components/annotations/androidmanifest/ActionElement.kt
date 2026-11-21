package com.google.appinventor.components.annotations.androidmanifest

/**
 * Annotation modelling one `<action>` subelement of an
 * `<intent-filter>`, copied field-for-field from MIT's own
 * annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/androidmanifest/ActionElement.java
 * in appinventor-sources).
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class ActionElement(
    val name: String
)
