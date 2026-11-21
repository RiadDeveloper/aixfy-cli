package com.google.appinventor.components.annotations

import com.google.appinventor.components.annotations.androidmanifest.ReceiverElement

/**
 * Annotation to indicate broadcast receivers used by a
 * component, copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/UsesBroadcastReceivers.java
 * in appinventor-sources). Class-level and method-level (the
 * method form is the conditional, per-block form). Rendered to
 * `<receiver>` XML strings in the `"broadcastReceivers"`
 * build-info key.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS, AnnotationTarget.FUNCTION)
annotation class UsesBroadcastReceivers(
    val receivers: Array<ReceiverElement>
)
