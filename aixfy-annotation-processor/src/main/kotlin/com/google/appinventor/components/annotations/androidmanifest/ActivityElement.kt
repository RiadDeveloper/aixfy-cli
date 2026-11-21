package com.google.appinventor.components.annotations.androidmanifest

/**
 * Annotation modelling one `<activity>` element, copied
 * field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/androidmanifest/ActivityElement.java
 * in appinventor-sources). Only `name` is required; every other
 * String attribute defaults to "" except `exported`, which
 * defaults to "true" in MIT. MIT's processor renders the
 * attributes in declaration order, then the `<meta-data>` and
 * `<intent-filter>` subelements.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class ActivityElement(
    val intentFilters: Array<IntentFilterElement> = [],
    val metaDataElements: Array<MetaDataElement> = [],
    val name: String,
    val allowEmbedded: String = "",
    val allowTaskReparenting: String = "",
    val alwaysRetainTaskState: String = "",
    val autoRemoveFromRecents: String = "",
    val banner: String = "",
    val clearTaskOnLaunch: String = "",
    val colorMode: String = "",
    val configChanges: String = "",
    val directBootAware: String = "",
    val documentLaunchMode: String = "",
    val enabled: String = "",
    val excludeFromRecents: String = "",
    val exported: String = "true",
    val finishOnTaskLaunch: String = "",
    val hardwareAccelerated: String = "",
    val icon: String = "",
    val immersive: String = "",
    val label: String = "",
    val launchMode: String = "",
    val lockTaskMode: String = "",
    val maxRecents: String = "",
    val maxAspectRatio: String = "",
    val multiprocess: String = "",
    val noHistory: String = "",
    val parentActivityName: String = "",
    val persistableMode: String = "",
    val permission: String = "",
    val process: String = "",
    val relinquishTaskIdentity: String = "",
    val resizeableActivity: String = "",
    val screenOrientation: String = "",
    val showForAllUsers: String = "",
    val stateNotNeeded: String = "",
    val supportsPictureInPicture: String = "",
    val taskAffinity: String = "",
    val theme: String = "",
    val uiOptions: String = "",
    val windowSoftInputMode: String = ""
)
