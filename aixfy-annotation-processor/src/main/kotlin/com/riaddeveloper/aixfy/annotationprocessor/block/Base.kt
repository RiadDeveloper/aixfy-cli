package com.riaddeveloper.aixfy.annotationprocessor.block

import com.google.appinventor.components.annotations.DefaultValue
import com.google.appinventor.components.annotations.IsColor
import com.google.appinventor.components.annotations.Shadow
import com.google.appinventor.components.common.ShadowType
import com.riaddeveloper.aixfy.annotationprocessor.helper.HTp
import com.riaddeveloper.aixfy.annotationprocessor.helper.Hlp
import com.riaddeveloper.aixfy.annotationprocessor.util.yail
import shaded.org.json.JSONObject
import java.lang.Deprecated
import javax.lang.model.element.ExecutableElement
import javax.lang.model.type.TypeKind
import javax.lang.model.util.Elements

// [elementUtils] feeds the K05 fallback only (Helpers.kt): a
// getter-only Kotlin method whose @Options kapt dropped from the stub
// is recovered from the compiled class's kotlin.Metadata, which needs
// Elements to resolve the enum. Null (DPr) means the fallback is
// skipped and behaviour is exactly as before.
abstract class Blk(val element: ExecutableElement, protected val elementUtils: Elements? = null) {

    // Name of this block.
    val name: String
        get() = element.simpleName.toString()

    // The description of this block
    abstract val description: String?

    // YAIL equivalent of the return type of this block. NOTE: this
    // initializer runs even for subclasses that override `rt` (Prp):
    // a getter with an unconvertible return type fails here, with
    // this message, before the subclass getter is ever read.
    open val rt = if (element.returnType.kind != TypeKind.VOID) {
        try {
            yail(element.returnType, HTp.tryFrom(element, elementUtils) != null)
        } catch (e: Exception) {
            // Turn an opaque "Can't convert type ..." crash into an error
            // naming the block and the type, so the user knows what to fix.
            throw IllegalStateException(
                "Cannot convert the return type of \"${element.simpleName}\" (${element.returnType}) to a YAIL type: ${e.message}. " +
                "Use a YAIL type (String, int, boolean, YailList, YailDictionary, YailProcedure, ...) or a component type.", e
            )
        }
    } else {
        null
    }

    open val hlp = Hlp.tryFrom(element, elementUtils)

    // Whether this block is deprecated (Java or Kotlin annotation).
    val deprecated = element.getAnnotation(Deprecated::class.java) != null ||
        element.getAnnotation(kotlin.Deprecated::class.java) != null

    // Checks that are supposed to be performed on this block
    abstract fun runChecks()

    // JSON representation of this block that is later used to construct
    // the `components.json` descriptor file.
    abstract fun asJsonObject(): JSONObject
}

abstract class PBlk(element: ExecutableElement, elementUtils: Elements? = null) : Blk(element, elementUtils) {
    // The parameters (or arguments) of this block.
    val params = this.element.parameters.map { param ->
        val helper = Hlp.tryFrom(param, elementUtils)

        var isColorVal: Boolean? = null
        var shadowVal: String? = null
        var shadowTypeVal: String? = null
        var defaultVal: String? = null
        var defaultTypeVal: String? = null

        val isColorAnno = param.getAnnotation(IsColor::class.java)
        if (isColorAnno != null) {
            // MIT nb207's IsColor is an empty marker: presence alone
            // means "this is a color". Emitted as a JSON boolean: Go
            // parses components.json into a bool `isColor` field, so
            // the old string form ("#ffffff", or "" from the old jar's
            // default) failed every build at the parse step.
            isColorVal = true
        }

        val shadowAnno = param.getAnnotation(Shadow::class.java)
        if (shadowAnno != null) {
            if (shadowAnno.type == ShadowType.Color) {
                isColorVal = true
            } else {
                shadowVal = shadowAnno.value
                val sType = shadowAnno.type.value
                if (sType != "any") {
                    shadowTypeVal = sType
                }
            }
        }

        val defaultAnno = param.getAnnotation(DefaultValue::class.java)
        if (defaultAnno != null) {
            defaultVal = defaultAnno.value
            val dType = defaultAnno.type.type
            if (dType.isNotBlank()) {
                defaultTypeVal = dType
            }
        }

        BPm(
            name = param.simpleName.toString(),
            type = try {
                yail(param.asType(), helper != null)
            } catch (e: Exception) {
                throw IllegalStateException(
                    "Cannot convert parameter \"${param.simpleName}\" of \"${element.simpleName}\" (${param.asType()}) to a YAIL type: ${e.message}. " +
                    "Use a YAIL type (String, int, boolean, YailList, YailDictionary, YailProcedure, ...) or a component type.", e
                )
            },
            helper = helper,
            isColor = isColorVal,
            shadowValue = shadowVal,
            shadowType = shadowTypeVal,
            defaultValue = defaultVal,
            defaultValueType = defaultTypeVal
        )
    }
}

data class BPm(
    val name: String,
    val type: String,
    val helper: Hlp?,
    val isColor: Boolean? = null,
    val shadowValue: String? = null,
    val shadowType: String? = null,
    val defaultValue: String? = null,
    val defaultValueType: String? = null,
) {
    fun asJsonObject(): JSONObject = JSONObject().apply {
        put("name", name)
        put("type", type)
        helper?.let { put("helper", it.asJsonObject()) }
        isColor?.let { put("isColor", it) }
        shadowValue?.let { put("shadowValue", it) }
        shadowType?.let { put("shadowType", it) }
        defaultValue?.let { put("defaultValue", it) }
        defaultValueType?.let { put("defaultValueType", it) }
    }
}
