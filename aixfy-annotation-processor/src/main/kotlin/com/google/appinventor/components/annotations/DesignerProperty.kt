package com.google.appinventor.components.annotations

import com.google.appinventor.components.common.PropertyTypeConstants

/**
 * Annotation to mark properties to be visible in the ODE visual designer.
 *
 * Only the setter method of the property must be marked with this annotation.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.FUNCTION)
annotation class DesignerProperty(
    val editorType: String = PropertyTypeConstants.PROPERTY_TYPE_TEXT,
    val value: String = "",
    val defaultValue: String = "",
    val alwaysSend: Boolean = false,
    val editorArgs: Array<String> = []
)
