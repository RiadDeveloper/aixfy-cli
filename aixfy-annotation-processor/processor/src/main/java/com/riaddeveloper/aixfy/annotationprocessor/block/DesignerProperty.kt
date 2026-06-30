package com.riaddeveloper.aixfy.annotationprocessor.block

import com.google.appinventor.components.annotations.DesignerProperty
import com.google.appinventor.components.annotations.Designer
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
    }

    /**
     * @return JSON representation of this designer property.
     */
    override fun asJsonObject(): JSONObject {
        val dp = element.getAnnotation(DesignerProperty::class.java)
        val d = element.getAnnotation(Designer::class.java)

        val editorType = dp?.editorType ?: d?.editorType ?: "text"
        val editorArgs = dp?.editorArgs ?: d?.editorArgs ?: emptyArray()
        val alwaysSend = dp?.alwaysSend ?: d?.alwaysSend ?: false

        val value = dp?.value ?: d?.value ?: ""
        val defaultValue = dp?.defaultValue ?: d?.defaultValue ?: ""
        val finalDefaultValue = value.ifBlank { defaultValue }

        // Find corresponding property and set designer properties on it
        val matchingProp = properties.firstOrNull { it.name == name }
        if (matchingProp != null) {
            matchingProp.designerAlwaysSend = alwaysSend
            matchingProp.designerDefaultValue = finalDefaultValue
        }

        val jsonObj = JSONObject()
            .put("name", name)
            .put("editorType", editorType)
            .put("editorArgs", editorArgs)
            .put("defaultValue", finalDefaultValue)

        if (alwaysSend) {
            jsonObj.put("alwaysSend", true)
        }
        return jsonObj
    }
}
