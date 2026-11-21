package com.google.appinventor.components.annotations

import com.google.appinventor.components.annotations.androidmanifest.ActivityElement

/**
 * Annotation to indicate additional activities required by a
 * component, copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/UsesActivities.java
 * in appinventor-sources). Each element is rendered to an
 * `<activity>` XML string in the `"activities"` build-info key,
 * exactly the way MIT's ComponentProcessor renders it.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class UsesActivities(
    val activities: Array<ActivityElement>
)
