package aixfy.compiler.processor.model

import aixfy.compiler.processor.block.DesignerProperty
import aixfy.compiler.processor.block.Event
import aixfy.compiler.processor.block.Function
import aixfy.compiler.processor.block.Property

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

