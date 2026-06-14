package com.google.appinventor.components.annotations

/**
 * Annotation to mark Simple event definitions.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.FUNCTION)
annotation class SimpleEvent(
    val value: String = "",
    val description: String = "",
    val userVisible: Boolean = true
)
