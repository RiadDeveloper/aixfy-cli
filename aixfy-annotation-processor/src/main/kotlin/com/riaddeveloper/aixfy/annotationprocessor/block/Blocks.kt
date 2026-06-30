package com.riaddeveloper.aixfy.annotationprocessor.block

import com.google.appinventor.components.annotations.SimpleEvent
import com.google.appinventor.components.annotations.SimpleFunction
import com.riaddeveloper.aixfy.annotationprocessor.util.isCamelCase
import com.riaddeveloper.aixfy.annotationprocessor.util.isPascalCase
import shaded.org.json.JSONObject
import javax.annotation.processing.Messager
import javax.lang.model.element.ExecutableElement
import javax.lang.model.util.Elements
import javax.tools.Diagnostic

class Event(
    element: ExecutableElement,
    private val messager: Messager,
    private val elementUtils: Elements,
) : ParameterizedBlock(element) {
    init { runChecks() }

    override val description: String
        get() {
            val simpleEvent = element.getAnnotation(SimpleEvent::class.java)
            val desc = simpleEvent?.value?.ifBlank { simpleEvent.description } ?: ""
            return desc.ifBlank { elementUtils.getDocComment(element) ?: "" }
        }

    override fun runChecks() {
        if (!isPascalCase(name))
            messager.printMessage(Diagnostic.Kind.WARNING, "Simple event \"$name\" should follow 'PascalCase' naming convention.")
        params.forEach {
            if (!isCamelCase(it.name))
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

class Function(
    element: ExecutableElement,
    private val messager: Messager,
    private val elementUtils: Elements,
) : ParameterizedBlock(element) {
    init { runChecks() }

    override val description: String
        get() {
            val simpleFunction = element.getAnnotation(SimpleFunction::class.java)
            val desc = simpleFunction?.value?.ifBlank { simpleFunction.description } ?: ""
            return desc.ifBlank { elementUtils.getDocComment(element) ?: "" }
        }

    override fun runChecks() {
        if (!isPascalCase(name))
            messager.printMessage(Diagnostic.Kind.WARNING, "Simple function \"$name\" should follow 'PascalCase' naming convention.")
        params.forEach {
            if (!isCamelCase(it.name))
                messager.printMessage(Diagnostic.Kind.WARNING, "Parameter \"${it.name}\" in simple function \"$name\" should follow 'camelCase' naming convention.")
        }
        if (description.isBlank())
            messager.printMessage(Diagnostic.Kind.WARNING, "Simple function \"$name\" is missing a description.")
    }

    override fun asJsonObject(): JSONObject = JSONObject().apply {
        put("name", name)
        put("description", description)
        put("deprecated", deprecated.toString())
        put("params", this@Function.params.map { it.asJsonObject() })
        put("returnType", returnType)
        helper?.let { put("helper", it.asJsonObject()) }
    }
}
