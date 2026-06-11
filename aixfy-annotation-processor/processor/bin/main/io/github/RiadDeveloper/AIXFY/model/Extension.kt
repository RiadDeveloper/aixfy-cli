package io.github.RiadDeveloper.AIXFY.model

import io.github.RiadDeveloper.AIXFY.block.DesignerProperty
import io.github.RiadDeveloper.AIXFY.block.Event
import io.github.RiadDeveloper.AIXFY.block.Function
import io.github.RiadDeveloper.AIXFY.block.Property

data class Extension(
    val name: String,
    val description: String,
    val icon: String,
    val fqcn: String,
    val events: List<Event>,
    val functions: List<Function>,
    val properties: List<Property>,
    val designerProperties: List<DesignerProperty>,
)

