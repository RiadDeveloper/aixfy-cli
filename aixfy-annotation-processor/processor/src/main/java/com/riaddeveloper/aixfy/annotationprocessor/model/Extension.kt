package com.riaddeveloper.aixfy.annotationprocessor.model

import com.riaddeveloper.aixfy.annotationprocessor.block.DesignerProperty
import com.riaddeveloper.aixfy.annotationprocessor.block.Event
import com.riaddeveloper.aixfy.annotationprocessor.block.Function
import com.riaddeveloper.aixfy.annotationprocessor.block.Property

data class Extension(
    val name: String,
    val description: String,
    val icon: String,
    val fqcn: String,
    val version: Int,
    val versionName: String,
    val showOnPalette: Boolean,
    val nonVisible: Boolean,
    val helpUrl: String,
    val licenseName: String,
    val androidMinSdk: Int,
    val events: List<Event>,
    val functions: List<Function>,
    val properties: List<Property>,
    val designerProperties: List<DesignerProperty>,
)

