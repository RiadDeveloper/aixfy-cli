package com.google.appinventor.components.annotations

import com.google.appinventor.components.common.ComponentCategory

/**
 * Short alias for [DesignerComponent]: marks a class as an App
 * Inventor extension component. Accepts exactly the same attributes
 * as [DesignerComponent]; the two must never be used together on the
 * same class (the processor reports that as an error).
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class Component(
    // Same defaults as DesignerComponent (which matches MIT's
    // DesignerComponent.java): category UNINITIALIZED, nonVisible
    // false. This is the short alias for DesignerComponent and
    // must never drift from it.
    val category: ComponentCategory = ComponentCategory.UNINITIALIZED,
    val description: String = "",
    val designerHelpDescription: String = "",
    val showOnPalette: Boolean = true,
    val nonVisible: Boolean = false,
    val iconName: String = "",
    val version: Int = 1,
    val helpUrl: String = "",
    val androidMinSdk: Int = 14,
    val versionName: String = "",
    val dateBuilt: String = "",
    val licenseName: String = ""
)
