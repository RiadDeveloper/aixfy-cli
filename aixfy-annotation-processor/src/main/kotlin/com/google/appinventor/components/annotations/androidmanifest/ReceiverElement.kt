package com.google.appinventor.components.annotations.androidmanifest

/**
 * Annotation modelling one `<receiver>` element, copied
 * field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/androidmanifest/ReceiverElement.java
 * in appinventor-sources). Only `name` is required; `exported`
 * defaults to "true" in MIT, the rest to "".
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class ReceiverElement(
    val intentFilters: Array<IntentFilterElement> = [],
    val metaDataElements: Array<MetaDataElement> = [],
    val name: String,
    val enabled: String = "",
    val exported: String = "true",
    val directBootAware: String = "",
    val icon: String = "",
    val label: String = "",
    val permission: String = "",
    val process: String = ""
)
