package com.google.appinventor.components.annotations.androidmanifest

/**
 * Annotation modelling one `<provider>` element, copied
 * field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/androidmanifest/ProviderElement.java
 * in appinventor-sources). `authorities` and `name` are required;
 * every other String attribute defaults to "" except
 * `directBootAware`, which defaults to "false" in MIT.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class ProviderElement(
    val metaDataElements: Array<MetaDataElement> = [],
    val pathPermissionElement: Array<PathPermissionElement> = [],
    val grantUriPermissionElement: Array<GrantUriPermissionElement> = [],
    val authorities: String,
    val enabled: String = "",
    val directBootAware: String = "false",
    val exported: String = "",
    val grantUriPermissions: String = "",
    val icon: String = "",
    val initOrder: String = "",
    val label: String = "",
    val multiprocess: String = "",
    val name: String,
    val permission: String = "",
    val process: String = "",
    val readPermission: String = "",
    val syncable: String = "",
    val writePermission: String = ""
)
