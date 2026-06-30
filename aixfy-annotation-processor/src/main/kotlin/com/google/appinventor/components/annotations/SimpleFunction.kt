package com.google.appinventor.components.annotations

/**
 * Annotation to mark Simple functions.
 *
 * Note that the Simple compiler will only recognize Java methods marked
 * with this annotation. All other methods will be ignored.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.FUNCTION)
annotation class SimpleFunction(
    val value: String = "",
    val description: String = "",
    val userVisible: Boolean = true
)
