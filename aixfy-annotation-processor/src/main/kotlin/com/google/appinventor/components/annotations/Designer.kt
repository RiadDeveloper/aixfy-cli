package com.google.appinventor.components.annotations

import com.google.appinventor.components.common.PropertyTypeConstants

/**
 * Short alias for [DesignerProperty]: marks a property as settable in
 * the ODE visual designer. Accepts exactly the same attributes as
 * [DesignerProperty]; the two must never be used together on the same
 * method (the processor reports that as an error).
 *
 * Only the setter method of the property must be marked with this annotation.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.FUNCTION)
annotation class Designer(
    val editorType: String = PropertyTypeConstants.PROPERTY_TYPE_TEXT,
    val value: String = "",
    val defaultValue: String = "",
    val alwaysSend: Boolean = false,
    val editorArgs: Array<String> = []
)
