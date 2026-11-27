package com.riaddeveloper.aixfy.annotationprocessor.block

import com.google.appinventor.components.annotations.DefaultValue
import com.google.appinventor.components.annotations.IsColor
import com.google.appinventor.components.annotations.PropertyCategory
import com.google.appinventor.components.annotations.Shadow
import com.google.appinventor.components.common.ShadowType
import com.riaddeveloper.aixfy.annotationprocessor.helper.HTp
import com.riaddeveloper.aixfy.annotationprocessor.helper.Hlp
import com.riaddeveloper.aixfy.annotationprocessor.util.ctn
import com.riaddeveloper.aixfy.annotationprocessor.util.pasc
import com.riaddeveloper.aixfy.annotationprocessor.util.spInf
import com.riaddeveloper.aixfy.annotationprocessor.util.yail
import shaded.org.json.JSONObject
import javax.annotation.processing.Messager
import javax.lang.model.element.Element
import javax.lang.model.element.ExecutableElement
import javax.lang.model.type.TypeKind
import javax.lang.model.util.Elements
import javax.tools.Diagnostic

object Acs {
    const val RD = "read-only"
    const val WR = "write-only"
    const val RW = "read-write"
    const val INV = "invisible"
}

class Prp(
    element: ExecutableElement,
    private val messager: Messager,
    private val prior: MutableList<Prp>,
    // Plain param, not a property: Blk already holds elementUtils
    // (protected), and a second `private val` here would hide it.
    elementUtils: Elements,
) : Blk(element, elementUtils) {
    // Mutable: the processor merges a getter and its setter into one
    // entry (MIT: one blockProperties item per name), so the access
    // type / visibility / deprecation / category / description / helper
    // of the surviving entry are recomputed by mergeWith().
    private var acc: String

    // Direction of this entry on its own; mergeWith() ORs them.
    private var rd: Boolean = element.returnType.kind != TypeKind.VOID
    private var wr: Boolean = element.returnType.kind == TypeKind.VOID
    // MIT ANDs userVisible across getter and setter: the merged entry
    // is visible only when both are.
    var userVisible: Boolean = element.spInf()?.userVisible ?: true
    // MIT ANDs deprecated the same way; null until a merge sets it.
    private var effDep: Boolean? = null
    // First non-blank description across the merged partners.
    private var mrgDesc: String? = null
    // Helper adopted from the partner when this entry has none.
    private var hlpOvr: Hlp? = null
    private var hlpOvd = false

    var isColorVal: Boolean? = null
    var shadowVal: String? = null
    var shadowTypeVal: String? = null
    var defaultVal: String? = null
    var defaultTypeVal: String? = null

    var category: PropertyCategory = PropertyCategory.UNSET

    // Set from DesignerProperty when linked
    var designerAlwaysSend: Boolean = false
    var designerDefaultValue: String? = null

    private var partnerDesc: String? = null

    override val hlp: Hlp?
        get() {
            if (hlpOvd) return hlpOvr
            val rt = this.element.returnType
            val elem = if (rt.toString() == "void") {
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
            return Hlp.tryFrom(elem, elementUtils)
        }

    init {
        val partner = prior.firstOrNull {
            it.name == name && it !== this
        }

        // Partner fallbacks BEFORE runChecks: the description check
        // warns when description is blank, and description falls back
        // to the partner's description — assigning partnerDesc
        // after runChecks made a getter warn even when its setter
        // documented the property.
        partnerDesc = partner?.description

        runChecks(partner)
        acc = accOf(partner)

        // Parse annotations from the element (getter method) or setter parameter
        if (element.returnType.toString() == "void" && element.parameters.size == 1) {
            val param = element.parameters[0]
            parseAnn(param)
        }
        parseAnn(element)

        val sp = element.spInf()
        category = sp?.category ?: PropertyCategory.UNSET

        if (partner != null) {
            if (isColorVal == null) isColorVal = partner.isColorVal
            if (shadowVal == null) shadowVal = partner.shadowVal
            if (shadowTypeVal == null) shadowTypeVal = partner.shadowTypeVal
            if (defaultVal == null) defaultVal = partner.defaultVal
            if (defaultTypeVal == null) defaultTypeVal = partner.defaultTypeVal
            if (category == PropertyCategory.UNSET) category = partner.category
        }
    }

    private fun parseAnn(elem: Element) {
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
            mrgDesc?.let { return it }
            val sp = element.spInf()
            var ad = sp?.description ?: ""
            if (ad.isBlank()) {
                ad = elementUtils?.getDocComment(element) ?: ""
            }
            if (ad.isBlank() && partnerDesc != null) {
                ad = partnerDesc!!
            }
            return ad
        }

    private fun runChecks(partner: Prp?) {
        if (!pasc(name)) {
            messager.printMessage(
                Diagnostic.Kind.WARNING,
                "Simple property \"$name\" should follow 'PascalCase' naming convention."
            )
        }

        // No description warning here: at construction time the partner
        // may not exist yet (the getter is usually declared first), so
        // this check cannot see the partner's description either way.
        // The processor calls warnIfUndescribed() after merging
        // getter+setter, when the merged description is final.

        val isSetter = this.element.returnType.toString() == "void"
        val n = this.element.parameters.size

        // Total numbers of parameters for setters must be 1 and for getter must be 0.
        if (isSetter && n != 1) {
            messager.printMessage(
                Diagnostic.Kind.ERROR,
                "The total number of parameters allowed on the setter type simple property \"$name\" is: 1"
            )
        } else if (!isSetter && n != 0) {
            messager.printMessage(
                Diagnostic.Kind.ERROR,
                "The total number of parameters allowed on the getter type simple property \"$name\" is: 0"
            )
        }

        // Return types of getters and setters must match
        if (partner != null && partner.rt != rt) {
            messager.printMessage(
                Diagnostic.Kind.ERROR,
                "Inconsistent types across getter and setter for simple property \"$name\"."
            )
        }
    }

    override fun runChecks() {
        // Obsolete but required by base class interface
    }

    // Warns when neither this entry nor its merged partner documents
    // the property. Called by the processor after merging getter and
    // setter, when the merged description is final — a property
    // documented on only one side must not warn.
    fun warnIfUndescribed() {
        if (description.isBlank()) {
            messager.printMessage(
                Diagnostic.Kind.WARNING,
                "Simple property \"$name\" is missing a description."
            )
        }
    }

    // If this is a setter type property, the type of the value it accepts, else if it is a
    // getter, it's return type.
    override val rt: String
        get() {
            val rt = this.element.returnType
            // A malformed setter (void, 0 params) has no parameter:
            // runChecks already recorded the ERROR and the build fails
            // anyway, so return a placeholder type instead of throwing
            // IndexOutOfBoundsException as a raw stack trace from
            // serialization.
            if (rt.kind == TypeKind.VOID && this.element.parameters.isEmpty()) {
                return "text"
            }
            // If the property is of setter type, the JSON property "type" is equal to the type of
            // parameter the setter expects.
            val (tm, he) = if (rt.kind == TypeKind.VOID) {
                val param = this.element.parameters[0]
                param.asType() to param
            } else {
                rt to this.element
            }

            // The type mirror may carry TYPE_USE annotations (@Options,
            // @Asset); strip them before YAIL conversion, or the getter
            // and setter of the same property would convert to different
            // types and the build would fail as "inconsistent types".
            val tn = ctn(tm)

            try {
                HTp.tryFrom(he, elementUtils)?.apply {
                    return yail(tm, true)
                }
                return yail(tm, false)
            } catch (e: Exception) {
                throw IllegalStateException(
                    "Cannot convert the type of simple property \"$name\" ($tn) to a YAIL type: ${e.message}. " +
                    "Use a YAIL type (String, int, boolean, YailList, YailDictionary, YailProcedure, ...) or a component type.", e
                )
            }
        }

    // JSON representation of this property.
    override fun asJsonObject(): JSONObject = JSONObject().apply {
        put("name", name)
        put("description", description)
        put("deprecated", (effDep ?: deprecated).toString())
        put("type", rt)
        put("rw", acc)
        put("category", category.getName())

        if (designerAlwaysSend) {
            put("alwaysSend", true)
            designerDefaultValue?.let { put("defaultValue", it) }
        }

        hlp?.let { put("helper", it.asJsonObject()) }
        isColorVal?.let { put("isColor", it) }
        shadowVal?.let { put("shadowValue", it) }
        shadowTypeVal?.let { put("shadowType", it) }

        if (!designerAlwaysSend) {
            defaultVal?.let { put("defaultValue", it) }
        }
        defaultTypeVal?.let { put("defaultValueType", it) }
    }

    // The access type of the current property.
    private fun accOf(partner: Prp?): String {
        val invisible = !(this.element.spInf()?.userVisible ?: true)
        if (invisible) {
            if (partner != null) {
                prior.remove(partner)
            }
            return Acs.INV
        }

        var acc = if (this.element.returnType.toString() == "void") {
            Acs.WR
        } else {
            Acs.RD
        }

        // If the partner prop exists and is not invisible, then it means that both getter and setter
        // exists for this prop. In that case, we set the access type to read-write which tells AI2
        // to render two blocks -- one getter and one setter.
        if (partner != null && partner.acc != Acs.INV) {
            acc = Acs.RW
        }

        if (partner != null) {
            prior.remove(partner)
        }
        return acc
    }

    // Merges [partner] — the getter or setter of this same property
    // name — into this entry, MIT-style (ComponentProcessor merges
    // getter+setter into a single Property; ComponentDescriptorGenerator
    // emits one blockProperties item per name):
    // readable/writable are ORed, userVisible and deprecated are ANDed,
    // the partner's category is adopted when this one is UNSET and
    // conflicting non-UNSET categories are an error, and the first
    // non-blank description / helper / colour / shadow / default wins.
    // DesignerProperty flags are applied later, to this merged entry,
    // because the merge runs before DesignerProperty is constructed.
    fun mergeWith(partner: Prp) {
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
        val ownDep = effDep ?: deprecated
        val partnerDep = partner.effDep ?: partner.deprecated
        effDep = ownDep && partnerDep

        rd = rd || partner.rd
        wr = wr || partner.wr
        acc = when {
            !userVisible -> Acs.INV
            rd && wr -> Acs.RW
            rd -> Acs.RD
            wr -> Acs.WR
            else -> Acs.INV
        }

        val desc = description.ifBlank { partner.description }
        if (desc.isNotBlank()) mrgDesc = desc

        val ownHlp = if (hlpOvd) hlpOvr else hlp
        if (ownHlp == null) {
            val partnerHlp = partner.hlp
            if (partnerHlp != null) {
                hlpOvr = partnerHlp
                hlpOvd = true
            }
        }

        if (isColorVal == null) isColorVal = partner.isColorVal
        if (shadowVal == null) shadowVal = partner.shadowVal
        if (shadowTypeVal == null) shadowTypeVal = partner.shadowTypeVal
        if (defaultVal == null) defaultVal = partner.defaultVal
        if (defaultTypeVal == null) defaultTypeVal = partner.defaultTypeVal
    }
}
