package com.google.appinventor.components.annotations

/**
 * Deprecated annotation marking a class as a BroadcastReceiver,
 * copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/SimpleBroadcastReceiver.java
 * in appinventor-sources). MIT's processor still honours it
 * (ComponentProcessor.java ~1923, kept "otherwise we'll break
 * extensions currently using @SimpleBroadcastReceiver"), so
 * aixfy does too: the first class name plus its comma-separated
 * actions go into the legacy singular `"broadcastReceiver"`
 * build-info key as one `"ClassName,action1,action2"` string.
 * New code should use @UsesBroadcastReceivers instead.
 */
@Deprecated("Use @UsesBroadcastReceivers instead.")
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class SimpleBroadcastReceiver(
    val className: String = "",
    val actions: String = ""
)
