package com.riaddeveloper.aixfy.annotationprocessor.block

import com.google.appinventor.components.annotations.PropertyCategory
import com.google.appinventor.components.annotations.IsColor
import com.google.appinventor.components.annotations.Shadow
import com.google.appinventor.components.annotations.DefaultValue
import com.google.appinventor.components.common.ShadowType
import com.riaddeveloper.aixfy.annotationprocessor.util.cleanTypeName
import com.riaddeveloper.aixfy.annotationprocessor.util.isPascalCase
import com.riaddeveloper.aixfy.annotationprocessor.util.simplePropertyInfo
import com.riaddeveloper.aixfy.annotationprocessor.util.yailTypeOf
import shaded.org.json.JSONObject
import javax.annotation.processing.Messager
import javax.lang.model.element.Element
import javax.lang.model.element.ExecutableElement
import javax.lang.model.type.TypeKind
import javax.lang.model.util.Elements
import javax.tools.Diagnostic

object PropertyAccessType {
    const val READ = "read-only"
    const val WRITE = "write-only"
    const val READ_WRITE = "read-write"
    const val INVISIBLE = "invisible"
}

class Property(
    element: ExecutableElement,
    private val messager: Messager,
    private val priorProperties: MutableList<Property>,
    private val elementUtils: Elements,
) : Block(element) {
    // Mutable: AixfyProcessor merges a getter and its setter into one
    // entry (MIT: one blockProperties item per name), so the access
    // type / visibility / deprecation / category / description / helper
    // of the surviving entry are recomputed by mergeWith().
    private var accessType: String

    // Direction of this entry on its own; mergeWith() ORs them.
    private var readable: Boolean = element.returnType.kind != TypeKind.VOID
    private var writable: Boolean = element.returnType.kind == TypeKind.VOID
    // MIT ANDs userVisible across getter and setter: the merged entry
    // is visible only when both are.
    var userVisible: Boolean = element.simplePropertyInfo()?.userVisible ?: true
    // MIT ANDs deprecated the same way; null until a merge sets it.
    private var effectiveDeprecated: Boolean? = null
    // First non-blank description across the merged partners.
    private var mergedDescription: String? = null
    // Helper adopted from the partner when this entry has none.
    private var helperOverride: AixfyHelper? = null
    private var helperOverridden = false

    var isColorVal: Boolean? = null
    var shadowVal: String? = null
    var shadowTypeVal: String? = null
    var defaultVal: String? = null
    var defaultTypeVal: String? = null
    
    var category: PropertyCategory = PropertyCategory.UNSET
    
    // Set from DesignerProperty when linked
    var designerAlwaysSend: Boolean = false
    var designerDefaultValue: String? = null
    
    private var partnerPropDesc: String? = null

    override val helper: AixfyHelper?
        get() {
            if (helperOverridden) return helperOverride
            val returnType = this.element.returnType
            val elem = if (returnType.toString() == "void") {
                // A malformed setter (void, 0 params) has no
                // parameter: runChecks already recorded the ERROR, so
                // there is no helper to resolve — return null instead
                // of crashing on parameters[0].
                if (this.element.parameters.isEmpty()) return null
                this.element.parameters[0]
            } else {
                // Getter: resolve the helper from the method itself. Its
                // return type may be a native OptionList enum, or a plain
                // type carrying @Options/@Asset as a TYPE_USE annotation —
                // both live on the method, never on returnType.asElement().
                this.element
            }
            return AixfyHelper.tryFrom(elem)
        }

    init {
        val partnerProp = priorProperties.firstOrNull {
            it.name == name && it !== this
        }

        // Partner fallbacks BEFORE runChecks: the description check
        // warns when description is blank, and description falls back
        // to the partner's description — assigning partnerPropDesc
        // after runChecks made a getter warn even when its setter
        // documented the property.
        partnerPropDesc = partnerProp?.description

        runChecks(partnerProp)
        accessType = accessType(partnerProp)

        // Parse annotations from the element (getter method) or setter parameter
        if (element.returnType.toString() == "void" && element.parameters.size == 1) {
            val param = element.parameters[0]
            parseAnnotations(param)
        }
        parseAnnotations(element)
        
        val simpleProp = element.simplePropertyInfo()
        category = simpleProp?.category ?: PropertyCategory.UNSET

        if (partnerProp != null) {
            if (isColorVal == null) isColorVal = partnerProp.isColorVal
            if (shadowVal == null) shadowVal = partnerProp.shadowVal
            if (shadowTypeVal == null) shadowTypeVal = partnerProp.shadowTypeVal
            if (defaultVal == null) defaultVal = partnerProp.defaultVal
            if (defaultTypeVal == null) defaultTypeVal = partnerProp.defaultTypeVal
            if (category == PropertyCategory.UNSET) category = partnerProp.category
        }
    }

    private fun parseAnnotations(elem: Element) {
        val isColorAnno = elem.getAnnotation(IsColor::class.java)
        if (isColorAnno != null) {
            // MIT nb207's IsColor is an empty marker: presence alone
            // means "this is a color". Emitted as a JSON boolean: Go
            // parses components.json into a bool `isColor` field, so
            // the old string form failed every build at the parse step.
            isColorVal = true
        }

        val shadowAnno = elem.getAnnotation(Shadow::class.java)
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

        val defaultAnno = elem.getAnnotation(DefaultValue::class.java)
        if (defaultAnno != null) {
            defaultVal = defaultAnno.value
            val dType = defaultAnno.type.type
            if (dType.isNotBlank()) {
                defaultTypeVal = dType
            }
        }
    }

    override val description: String
        get() {
            mergedDescription?.let { return it }
            val simpleProp = element.simplePropertyInfo()
            var annotationDesc = simpleProp?.description ?: ""
            if (annotationDesc.isBlank()) {
                annotationDesc = elementUtils.getDocComment(element) ?: ""
            }
            if (annotationDesc.isBlank() && partnerPropDesc != null) {
                annotationDesc = partnerPropDesc!!
            }
            return annotationDesc
        }

    private fun runChecks(partnerProp: Property?) {
        if (!isPascalCase(name)) {
            messager.printMessage(
                Diagnostic.Kind.WARNING,
                "Simple property \"$name\" should follow 'PascalCase' naming convention."
            )
        }

        // No description warning here: at construction time the partner
        // may not exist yet (the getter is usually declared first), so
        // this check cannot see the partner's description either way.
        // AixfyProcessor calls warnIfUndescribed() after merging
        // getter+setter, when the merged description is final.

        val isSetter = this.element.returnType.toString() == "void"
        val noOfParams = this.element.parameters.size

        // Total numbers of parameters for setters must be 1 and for getter must be 0.
        if (isSetter && noOfParams != 1) {
            messager.printMessage(
                Diagnostic.Kind.ERROR,
                "The total number of parameters allowed on the setter type simple property \"$name\" is: 1"
            )
        } else if (!isSetter && noOfParams != 0) {
            messager.printMessage(
                Diagnostic.Kind.ERROR,
                "The total number of parameters allowed on the getter type simple property \"$name\" is: 0"
            )
        }

        // Return types of getters and setters must match
        if (partnerProp != null && partnerProp.returnType != returnType) {
            messager.printMessage(
                Diagnostic.Kind.ERROR,
                "Inconsistent types across getter and setter for simple property \"$name\"."
            )
        }
    }

    override fun runChecks() {
        // Obsolete but required by base class interface
    }

    /**
     * Warns when neither this entry nor its merged partner documents
     * the property. Called by AixfyProcessor after merging getter and
     * setter, when the merged description is final — a property
     * documented on only one side must not warn.
     */
    fun warnIfUndescribed() {
        if (description.isBlank()) {
            messager.printMessage(
                Diagnostic.Kind.WARNING,
                "Simple property \"$name\" is missing a description."
            )
        }
    }

    /**
     * @return If this is a setter type property, the type of the value it accepts, else if it is a
     * getter, it's return type.
     */
    override val returnType: String
        get() {
            val returnType = this.element.returnType
            // A malformed setter (void, 0 params) has no parameter:
            // runChecks already recorded the ERROR and the build fails
            // anyway, so return a placeholder type instead of throwing
            // IndexOutOfBoundsException as a raw stack trace from
            // serialization.
            if (returnType.kind == TypeKind.VOID && this.element.parameters.isEmpty()) {
                return "text"
            }
            // If the property is of setter type, the JSON property "type" is equal to the type of
            // parameter the setter expects.
            val (typeMirror, helperElem) = if (returnType.kind == TypeKind.VOID) {
                val param = this.element.parameters[0]
                param.asType() to param
            } else {
                returnType to this.element
            }

            // The type mirror may carry TYPE_USE annotations (@Options,
            // @Asset); strip them before YAIL conversion, or the getter
            // and setter of the same property would convert to different
            // types and the build would fail as "inconsistent types".
            val typeName = cleanTypeName(typeMirror)

            try {
                AixfyHelperType.tryFrom(helperElem)?.apply {
                    return yailTypeOf(typeMirror, true)
                }
                return yailTypeOf(typeMirror, false)
            } catch (e: Exception) {
                throw IllegalStateException(
                    "Cannot convert the type of simple property \"$name\" ($typeName) to a YAIL type: ${e.message}. " +
                    "Use a YAIL type (String, int, boolean, YailList, YailDictionary, YailProcedure, ...) or a component type.", e
                )
            }
        }

    /**
     * @return JSON representation of this property.
     */
    override fun asJsonObject(): JSONObject = JSONObject().apply {
        put("name", name)
        put("description", description)
        put("deprecated", (effectiveDeprecated ?: deprecated).toString())
        put("type", returnType)
        put("rw", accessType)
        put("category", category.getName())
        
        if (designerAlwaysSend) {
            put("alwaysSend", true)
            designerDefaultValue?.let { put("defaultValue", it) }
        }
        
        helper?.let { put("helper", it.asJsonObject()) }
        isColorVal?.let { put("isColor", it) }
        shadowVal?.let { put("shadowValue", it) }
        shadowTypeVal?.let { put("shadowType", it) }
        
        if (!designerAlwaysSend) {
            defaultVal?.let { put("defaultValue", it) }
        }
        defaultTypeVal?.let { put("defaultValueType", it) }
    }

    /**
     * @return The access type of the current property.
     */
    private fun accessType(partnerProp: Property?): String {
        val invisible = !(this.element.simplePropertyInfo()?.userVisible ?: true)
        if (invisible) {
            if (partnerProp != null) {
                priorProperties.remove(partnerProp)
            }
            return PropertyAccessType.INVISIBLE
        }

        var accessType = if (this.element.returnType.toString() == "void") {
            PropertyAccessType.WRITE
        } else {
            PropertyAccessType.READ
        }

        // If the partner prop exists and is not invisible, then it means that both getter and setter
        // exists for this prop. In that case, we set the access type to read-write which tells AI2
        // to render two blocks -- one getter and one setter.
        if (partnerProp != null && partnerProp.accessType != PropertyAccessType.INVISIBLE) {
            accessType = PropertyAccessType.READ_WRITE
        }

        if (partnerProp != null) {
            priorProperties.remove(partnerProp)
        }
        return accessType
    }

    /**
     * Merges [partner] — the getter or setter of this same property
     * name — into this entry, MIT-style (ComponentProcessor merges
     * getter+setter into a single Property; ComponentDescriptorGenerator
     * emits one blockProperties item per name):
     * readable/writable are ORed, userVisible and deprecated are ANDed,
     * the partner's category is adopted when this one is UNSET and
     * conflicting non-UNSET categories are an error, and the first
     * non-blank description / helper / colour / shadow / default wins.
     * DesignerProperty flags are applied later, to this merged entry,
     * because the merge runs before DesignerProperty is constructed.
     */
    fun mergeWith(partner: Property) {
        if (category != PropertyCategory.UNSET &&
            partner.category != PropertyCategory.UNSET &&
            category != partner.category
        ) {
            throw IllegalStateException(
                "Conflicting categories for simple property \"$name\": " +
                "${category.getName()} vs ${partner.category.getName()}."
            )
        }
        if (category == PropertyCategory.UNSET) category = partner.category

        userVisible = userVisible && partner.userVisible
        val ownDeprecated = effectiveDeprecated ?: deprecated
        val partnerDeprecated = partner.effectiveDeprecated ?: partner.deprecated
        effectiveDeprecated = ownDeprecated && partnerDeprecated

        readable = readable || partner.readable
        writable = writable || partner.writable
        accessType = when {
            !userVisible -> PropertyAccessType.INVISIBLE
            readable && writable -> PropertyAccessType.READ_WRITE
            readable -> PropertyAccessType.READ
            writable -> PropertyAccessType.WRITE
            else -> PropertyAccessType.INVISIBLE
        }

        val desc = description.ifBlank { partner.description }
        if (desc.isNotBlank()) mergedDescription = desc

        val ownHelper = if (helperOverridden) helperOverride else helper
        if (ownHelper == null) {
            val partnerHelper = partner.helper
            if (partnerHelper != null) {
                helperOverride = partnerHelper
                helperOverridden = true
            }
        }

        if (isColorVal == null) isColorVal = partner.isColorVal
        if (shadowVal == null) shadowVal = partner.shadowVal
        if (shadowTypeVal == null) shadowTypeVal = partner.shadowTypeVal
        if (defaultVal == null) defaultVal = partner.defaultVal
        if (defaultTypeVal == null) defaultTypeVal = partner.defaultTypeVal
    }
}
