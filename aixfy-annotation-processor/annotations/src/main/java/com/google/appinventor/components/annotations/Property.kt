package com.google.appinventor.components.annotations

@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.FUNCTION)
annotation class Property(
    val value: String = "",
    val description: String = "",
    val category: PropertyCategory = PropertyCategory.UNSET,
    val userVisible: Boolean = true
)
