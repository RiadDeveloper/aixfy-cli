package com.google.appinventor.components.annotations

/**
 * Short alias for [SimpleEvent]: marks Simple event definitions.
 * Accepts exactly the same attributes as [SimpleEvent]; the two must
 * never be used together on the same method (the processor reports
 * that as an error).
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.FUNCTION)
annotation class Event(
    val value: String = "",
    val description: String = "",
    val userVisible: Boolean = true
)
