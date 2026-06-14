package com.google.appinventor.components.annotations

@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.FUNCTION)
annotation class Function(
    val value: String = "",
    val description: String = "",
    val userVisible: Boolean = true
)
