package com.google.appinventor.components.annotations

/**
 * Short alias for [SimpleFunction]: marks Simple functions. Accepts
 * exactly the same attributes as [SimpleFunction]; the two must never
 * be used together on the same method (the processor reports that as
 * an error).
 *
 * Note that the Simple compiler will only recognize Java methods marked
 * with this annotation. All other methods will be ignored.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.FUNCTION)
annotation class Function(
    val value: String = "",
    val description: String = "",
    val userVisible: Boolean = true
)
