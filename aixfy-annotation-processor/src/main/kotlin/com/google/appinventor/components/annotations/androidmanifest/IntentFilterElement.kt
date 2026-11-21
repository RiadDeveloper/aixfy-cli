package com.google.appinventor.components.annotations.androidmanifest

/**
 * Annotation modelling one `<intent-filter>` element, copied
 * field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/androidmanifest/IntentFilterElement.java
 * in appinventor-sources). Note `actionElements` has NO default
 * in MIT — it is required — while the other arrays and the String
 * attributes default to empty.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class IntentFilterElement(
    val actionElements: Array<ActionElement>,
    val categoryElements: Array<CategoryElement> = [],
    val dataElements: Array<DataElement> = [],
    val icon: String = "",
    val label: String = "",
    val priority: String = "",
    val order: String = ""
)
