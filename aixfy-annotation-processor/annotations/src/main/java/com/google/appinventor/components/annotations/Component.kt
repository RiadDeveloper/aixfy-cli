package com.google.appinventor.components.annotations

import com.google.appinventor.components.common.ComponentCategory

@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class Component(
    @Deprecated("Use category within DesignerComponent instead")
    val category: ComponentCategory = ComponentCategory.EXTENSION,
    val description: String = "",
    val designerHelpDescription: String = "",
    val showOnPalette: Boolean = true,
    val nonVisible: Boolean = true,
    val iconName: String = "",
    val version: Int = 1,
    val helpUrl: String = "",
    val androidMinSdk: Int = 14,
    val versionName: String = "",
    val dateBuilt: String = "",
    val licenseName: String = ""
)
