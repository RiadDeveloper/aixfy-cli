package com.google.appinventor.components.annotations

import com.google.appinventor.components.common.ComponentCategory

@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class DesignerComponent(
    // Defaults match MIT's DesignerComponent.java exactly
    // (appinventor-sources): category UNINITIALIZED, nonVisible
    // false. The processor maps an unset category to EXTENSION
    // itself (Engine.kt) and reads nonVisible through the
    // annotation, so a copy that defaults differently is a
    // landmine: whichever copy wins a classpath would silently
    // flip every default component's nonVisible/category.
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