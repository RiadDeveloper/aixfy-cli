package com.google.appinventor.components.annotations

/**
 * Annotation to mark Simple properties.
 *
 * Both the getter and the setter method of the property need to be marked
 * with this annotation.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.FUNCTION)
annotation class SimpleProperty(
    val value: String = "",
    val description: String = "",
    val category: PropertyCategory = PropertyCategory.UNSET,
    val userVisible: Boolean = true
)
