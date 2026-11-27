package com.riaddeveloper.aixfy.annotationprocessor.block

import com.riaddeveloper.aixfy.annotationprocessor.util.camel
import com.riaddeveloper.aixfy.annotationprocessor.util.pasc
import com.riaddeveloper.aixfy.annotationprocessor.util.sfInf
import shaded.org.json.JSONObject
import javax.annotation.processing.Messager
import javax.lang.model.element.ExecutableElement
import javax.lang.model.util.Elements
import javax.tools.Diagnostic

class Fnc(
    element: ExecutableElement,
    private val messager: Messager,
    // Plain param, not a property: Blk already holds elementUtils
    // (protected), and a second `private val` here would hide it.
    elementUtils: Elements,
) : PBlk(element, elementUtils) {
    init { runChecks() }

    override val description: String
        get() {
            val sf = element.sfInf()
            val desc = sf?.description ?: ""
            return desc.ifBlank { elementUtils?.getDocComment(element) ?: "" }
        }

    override fun runChecks() {
        if (!pasc(name))
            messager.printMessage(Diagnostic.Kind.WARNING, "Simple function \"$name\" should follow 'PascalCase' naming convention.")
        params.forEach {
            if (!camel(it.name))
                messager.printMessage(Diagnostic.Kind.WARNING, "Parameter \"${it.name}\" in simple function \"$name\" should follow 'camelCase' naming convention.")
        }
        if (description.isBlank())
            messager.printMessage(Diagnostic.Kind.WARNING, "Simple function \"$name\" is missing a description.")
    }

    override fun asJsonObject(): JSONObject = JSONObject().apply {
        put("name", name)
        put("description", description)
        put("deprecated", deprecated.toString())
        put("params", this@Fnc.params.map { it.asJsonObject() })
        // NOTE: org.json removes a key put with a null value, so a void
        // method carries NO returnType key at all (not a JSON null).
        // Keep this exact call — do not "fix" it into an explicit null.
        put("returnType", rt)
        hlp?.let { put("helper", it.asJsonObject()) }
    }
}
