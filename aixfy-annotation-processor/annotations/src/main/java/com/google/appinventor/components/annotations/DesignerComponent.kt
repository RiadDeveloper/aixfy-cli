package com.google.appinventor.components.annotations

import com.google.appinventor.components.common.ComponentCategory

@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class DesignerComponent(
    val category: ComponentCategory = ComponentCategory.EXTENSION,
    val description: String = "",
    val designerHelpDescription: String = "",
    val showOnPalette: Boolean = true,
    val nonVisible: Boolean = true,
    val iconName: String = "",
    val version: Int = 1,
    val helpUrl: String = "",
    val androidMinSdk: Int = 7,
    val versionName: String = "",
    val dateBuilt: String = "",
    val licenseName: String = ""
)
