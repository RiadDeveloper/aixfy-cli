package com.riaddeveloper.aixfy.annotationprocessor.block

import com.riaddeveloper.aixfy.annotationprocessor.util.camel
import com.riaddeveloper.aixfy.annotationprocessor.util.pasc
import com.riaddeveloper.aixfy.annotationprocessor.util.seInf
import shaded.org.json.JSONObject
import javax.annotation.processing.Messager
import javax.lang.model.element.ExecutableElement
import javax.lang.model.util.Elements
import javax.tools.Diagnostic

class Evt(
    element: ExecutableElement,
    private val messager: Messager,
    private val elementUtils: Elements,
) : PBlk(element) {
    init { runChecks() }

    override val description: String
        get() {
            val se = element.seInf()
            val desc = se?.description ?: ""
            return desc.ifBlank { elementUtils.getDocComment(element) ?: "" }
        }

    override fun runChecks() {
        if (!pasc(name))
            messager.printMessage(Diagnostic.Kind.WARNING, "Simple event \"$name\" should follow 'PascalCase' naming convention.")
        params.forEach {
            if (!camel(it.name))
                messager.printMessage(Diagnostic.Kind.WARNING, "Parameter \"${it.name}\" in simple event \"$name\" should follow 'camelCase' naming convention.")
        }
        if (description.isBlank())
            messager.printMessage(Diagnostic.Kind.WARNING, "Simple event \"$name\" is missing a description.")
    }

    override fun asJsonObject(): JSONObject = JSONObject()
        .put("deprecated", deprecated.toString())
        .put("name", name)
        .put("description", description)
        .put("params", params.map { it.asJsonObject() })
}
