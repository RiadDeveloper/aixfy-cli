package com.riaddeveloper.aixfy.annotationprocessor.block

import com.google.appinventor.components.annotations.SimpleEvent
import com.google.appinventor.components.annotations.Event as EventAnno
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
    init {
        runChecks()
    }

    override val description: String
        get() {
            val simpleEvent = element.getAnnotation(SimpleEvent::class.java)
            val event = element.getAnnotation(EventAnno::class.java)
            val annotationDesc = when {
                simpleEvent != null -> simpleEvent.value.ifBlank { simpleEvent.description }
                event != null -> event.value.ifBlank { event.description }
                else -> ""
            }
            return annotationDesc.ifBlank {
                elementUtils.getDocComment(element) ?: ""
            }
        }

    override fun runChecks() {
        // Check method name
        if (!isPascalCase(name)) {
            messager.printMessage(
                Diagnostic.Kind.WARNING,
                "Simple event \"$name\" should follow 'PascalCase' naming convention."
            )
        }

        // Check param names
        params.forEach {
            if (!isCamelCase(it.name)) {
                messager.printMessage(
                    Diagnostic.Kind.WARNING,
                    "Parameter \"${it.name}\" in simple event \"$name\" should follow 'camelCase' naming convention."
                )
            }
        }

        if (description.isBlank()) {
            messager.printMessage(
                Diagnostic.Kind.WARNING,
                "Simple event \"$name\" is missing a description."
            )
        }
    }

    /**
     * @return JSON representation of this event.
     */
    override fun asJsonObject(): JSONObject = JSONObject()
        .put("deprecated", deprecated.toString())
        .put("name", name)
        .put("description", description)
        .put("params", params.map { it.asJsonObject() })
}
