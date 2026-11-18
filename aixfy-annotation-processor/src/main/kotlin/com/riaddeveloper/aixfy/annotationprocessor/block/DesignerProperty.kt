package com.riaddeveloper.aixfy.annotationprocessor.block

import com.google.appinventor.components.annotations.DesignerProperty
import com.google.appinventor.components.annotations.PropertyCategory
import shaded.org.json.JSONObject
import javax.annotation.processing.Messager
import javax.lang.model.element.Element
import javax.lang.model.element.ExecutableElement
import javax.tools.Diagnostic

class DesignerProperty(
    element: ExecutableElement,
    private val messager: Messager,
    private val properties: List<Property>,
) : Block(element) {
    init {
        runChecks()
    }

    override val description: Nothing? = null

    override fun runChecks() {
        // Check if the corresponding setter simple property exists.
        val setterExist = properties.any { it.name == name }
        if (!setterExist) {
            messager.printMessage(
                Diagnostic.Kind.ERROR,
                "Unable to find corresponding @SimpleProperty annotation for designer property '$name'."
            )
        }
        // MIT (ComponentDescriptorGenerator.outputBlockProperty): a
        // DesignerProperty-backed property with no category is a
        // compiler ERROR, not a silent UNSET in the JSON. A property
        // may have a getter and a setter entry; the check is on the
        // merged property, so it only fires when none of them sets a
        // category.
        val matchingProps = properties.filter { it.name == name }
        if (matchingProps.isNotEmpty() && matchingProps.all { it.category == PropertyCategory.UNSET }) {
            val componentName = element.enclosingElement?.simpleName?.toString() ?: ""
            messager.printMessage(
                Diagnostic.Kind.ERROR,
                "Property $componentName.$name has no category."
            )
        }
    }

    /**
     * Applies this designer property's flags to the matching @SimpleProperty
     * block (alwaysSend / defaultValue). Called both from [asJsonObject] and
     * explicitly by MetadataGenerator before blockProperties are serialised,
     * so the flags always land in the block JSON regardless of evaluation
     * order (serialising blockProperties first used to silently drop them).
     */
    fun applyToProperty() {
        val dp = element.getAnnotation(DesignerProperty::class.java)
        val alwaysSend = dp?.alwaysSend ?: false
        val value = dp?.value ?: ""
        val defaultValue = dp?.defaultValue ?: ""
        val finalDefaultValue = value.ifBlank { defaultValue }

        // Find corresponding property and set designer properties on it
        val matchingProp = properties.firstOrNull { it.name == name }
        if (matchingProp != null) {
            matchingProp.designerAlwaysSend = alwaysSend
            matchingProp.designerDefaultValue = finalDefaultValue
        }
    }

    /**
     * @return JSON representation of this designer property.
     */
    override fun asJsonObject(): JSONObject {
        val dp = element.getAnnotation(DesignerProperty::class.java)

        val editorType = dp?.editorType ?: "text"
        val editorArgs = dp?.editorArgs ?: emptyArray()
        val alwaysSend = dp?.alwaysSend ?: false

        val value = dp?.value ?: ""
        val defaultValue = dp?.defaultValue ?: ""
        val finalDefaultValue = value.ifBlank { defaultValue }

        applyToProperty()

        val jsonObj = JSONObject()
            .put("name", name)
            .put("editorType", editorType)
            .put("editorArgs", shaded.org.json.JSONArray(editorArgs.toList()))
            .put("defaultValue", finalDefaultValue)

        if (alwaysSend) {
            jsonObj.put("alwaysSend", true)
        }
        return jsonObj
    }
}
