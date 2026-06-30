package com.google.appinventor.components.annotations

import com.google.appinventor.components.common.DefaultValueType

@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.VALUE_PARAMETER)
annotation class DefaultValue(
    val value: String = "",
    val type: DefaultValueType = DefaultValueType.Unknown
)
