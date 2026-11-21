package com.google.appinventor.components.annotations.androidmanifest

/**
 * Annotation modelling one `<service>` element, copied
 * field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/androidmanifest/ServiceElement.java
 * in appinventor-sources). Only `name` is required; `exported`
 * defaults to "true" in MIT, the rest to "".
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class ServiceElement(
    val intentFilters: Array<IntentFilterElement> = [],
    val metaDataElements: Array<MetaDataElement> = [],
    val name: String,
    val isolatedProcess: String = "",
    val foregroundServiceType: String = "",
    val description: String = "",
    val directBootAware: String = "",
    val enabled: String = "",
    val exported: String = "true",
    val icon: String = "",
    val label: String = "",
    val permission: String = "",
    val process: String = ""
)
