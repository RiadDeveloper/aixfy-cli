package com.google.appinventor.components.annotations

import com.google.appinventor.components.annotations.androidmanifest.MetaDataElement

/**
 * Annotation to indicate additional `<meta-data>` elements for
 * an `<activity>` element, copied field-for-field from MIT's own
 * annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/UsesActivityMetadata.java
 * in appinventor-sources). Rendered to `<meta-data>` XML strings
 * in the `"activityMetadata"` build-info key.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class UsesActivityMetadata(
    val metaDataElements: Array<MetaDataElement>
)
