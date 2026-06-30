package com.google.appinventor.components.annotations

@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.VALUE_PARAMETER, AnnotationTarget.FUNCTION)
annotation class IsColor(
    val value: String = "#ffffff"
)
