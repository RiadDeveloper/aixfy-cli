package com.google.appinventor.components.annotations

/**
 * Short alias for [SimpleProperty]: marks Simple properties. Accepts
 * exactly the same attributes as [SimpleProperty]; the two must never
 * be used together on the same method (the processor reports that as
 * an error).
 *
 * Both the getter and the setter method of the property need to be marked
 * with this annotation.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.FUNCTION)
annotation class Property(
    val value: String = "",
    val description: String = "",
    val category: PropertyCategory = PropertyCategory.UNSET,
    val userVisible: Boolean = true
)
