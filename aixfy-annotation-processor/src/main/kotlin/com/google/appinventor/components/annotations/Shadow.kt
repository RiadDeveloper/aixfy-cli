package com.google.appinventor.components.annotations

import com.google.appinventor.components.common.ShadowType

@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.VALUE_PARAMETER)
annotation class Shadow(
    val value: String = "",
    val type: ShadowType = ShadowType.Any
)
