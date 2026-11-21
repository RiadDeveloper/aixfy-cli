package com.google.appinventor.components.annotations

/**
 * Annotation describing one XML resource file (its directory,
 * file name and contents), copied field-for-field from MIT's own
 * annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/XmlElement.java
 * in appinventor-sources). All three members are required in MIT.
 * MIT renders it as `"dir/name:content"` (xmlElementToString).
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class XmlElement(
    val dir: String,
    val name: String,
    val content: String
)
