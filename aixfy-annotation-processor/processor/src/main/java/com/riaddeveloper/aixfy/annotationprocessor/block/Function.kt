package com.riaddeveloper.aixfy.annotationprocessor.block

import com.google.appinventor.components.annotations.SimpleFunction
import com.google.appinventor.components.annotations.Function as FunctionAnno
import com.riaddeveloper.aixfy.annotationprocessor.util.isCamelCase
import com.riaddeveloper.aixfy.annotationprocessor.util.isPascalCase
import shaded.org.json.JSONObject
import javax.annotation.processing.Messager
import javax.lang.model.element.ExecutableElement
import javax.lang.model.util.Elements
import javax.tools.Diagnostic

class Function(
    element: ExecutableElement,
    private val messager: Messager,
    private val elementUtils: Elements,
) : ParameterizedBlock(element) {
    init {
        runChecks()
    }

    override val description: String
        get() {
            val simpleFunction = element.getAnnotation(SimpleFunction::class.java)
            val function = element.getAnnotation(FunctionAnno::class.java)
            val annotationDesc = when {
                simpleFunction != null -> simpleFunction.value.ifBlank { simpleFunction.description }
                function != null -> function.value.ifBlank { function.description }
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
                "Simple function \"$name\" should follow 'PascalCase' naming convention."
            )
        }

        // Check param names
        params.forEach {
            if (!isCamelCase(it.name)) {
                messager.printMessage(
                    Diagnostic.Kind.WARNING,
                    "Parameter \"${it.name}\" in simple function \"$name\" should follow 'camelCase' naming convention."
                )
            }
        }

        if (description.isBlank()) {
            messager.printMessage(
                Diagnostic.Kind.WARNING,
                "Simple function \"$name\" is missing a description."
            )
        }
    }

    /**
     * @return JSON representation of this method.
     */
    override fun asJsonObject(): JSONObject = JSONObject().apply {
        put("name", name)
        put("description", description)
        put("deprecated", deprecated.toString())
        put("params", this@Function.params.map { it.asJsonObject() })
        put("returnType", returnType)
        helper?.let { put("helper", it.asJsonObject()) }
    }
}
