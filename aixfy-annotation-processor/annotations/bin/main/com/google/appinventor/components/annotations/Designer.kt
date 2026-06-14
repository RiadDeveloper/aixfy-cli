package com.google.appinventor.components.annotations

import com.google.appinventor.components.common.PropertyTypeConstants

@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.FUNCTION)
annotation class Designer(
    val editorType: String = PropertyTypeConstants.PROPERTY_TYPE_TEXT,
    val value: String = "",
    val defaultValue: String = "",
    val alwaysSend: Boolean = false,
    val editorArgs: Array<String> = []
)
