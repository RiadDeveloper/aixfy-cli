package com.riaddeveloper.aixfy.annotationprocessor.helper

import com.google.appinventor.components.common.Default
import com.riaddeveloper.aixfy.annotationprocessor.util.bn
import com.riaddeveloper.aixfy.annotationprocessor.util.ctn
import shaded.org.json.JSONObject
import javax.lang.model.element.Element
import javax.lang.model.element.ExecutableElement
import javax.lang.model.element.TypeElement
import javax.lang.model.type.DeclaredType
import javax.lang.model.type.TypeKind
import javax.lang.model.type.TypeMirror

// MIT's OptionList, the only interface that makes an enum a helper-block
// dropdown: com.google.appinventor.components.common.OptionList (verified
// against appinventor-sources). Any other package's OptionList must not
// count.
private const val OL_QN = "com.google.appinventor.components.common.OptionList"

// The OptionList interface in [el]'s hierarchy, or null. The walk
// follows super-interfaces recursively, so an enum that implements an
// intermediate interface (e.g. `interface MyOptions :
// OptionList<String>`) is found, and the match is on the qualified
// name, so a different package's OptionList never counts. Null when no
// super-interface is MIT's OptionList.
internal fun olIf(el: TypeElement, seen: MutableSet<String> = mutableSetOf()): DeclaredType? {
    val q = el.qualifiedName.toString()
    if (!seen.add(q)) return null
    for (i in el.interfaces) {
        val dt = i as? DeclaredType ?: continue
        val ie = dt.asElement() as? TypeElement ?: continue
        if (ie.qualifiedName.toString() == OL_QN) return dt
        olIf(ie, seen)?.let { return it }
    }
    return null
}

class OLd(private val el: Element) : HDt() {

    data class Opt(
        val deprecated: Boolean,
        val name: String,
        val value: String,
    ) {
        fun asJsonObject(): JSONObject {
            return JSONObject()
                .put("name", name)
                // MIT emits this as a string ("true"/"false") and the
                // Designer filters on a string comparison
                // (option.deprecated == "true"). A JSON boolean is never
                // equal to the string in JS, so a boolean here would make
                // deprecation silently do nothing in the live editor.
                .put("deprecated", deprecated.toString())
                .put("value", value)
                .put("description", "") // Getting enum consts' description doesn't work (also not in AI2's ap)
        }
    }

    private lateinit var dflt: String

    private lateinit var und: String

    private val elType: TypeMirror = if (el is ExecutableElement) {
        el.returnType
    } else {
        el.asType()
    }

    private fun opts(): List<JSONObject> = cached

    // The options, computed once and reused: opts() reloads the enum
    // class and re-invokes toUnderlyingValue() on every constant, so
    // calling it from both isEmpty() and asJsonObject() did the whole
    // load twice (and repeated any side effects of a non-pure
    // toUnderlyingValue()).
    private val cached: List<JSONObject> by lazy { compute() }

    private fun compute(): List<JSONObject> {
        val nm = ctn(elType)
        // Load by binary name, not by the canonical name above: for a
        // nested enum the canonical name (com.example.Outer.Inner) is
        // not loadable — only com.example.Outer$Inner is. The canonical
        // name is still what the error message and the emitted
        // components.json className carry, exactly as MIT emits them.
        val bin = (elType as? DeclaredType)?.asElement()?.let { bn(it as TypeElement) } ?: nm
        val cls: Class<*>
        val mtd: java.lang.reflect.Method
        try {
            cls = Hldr.cl.loadClass(bin)
        } catch (e: ClassNotFoundException) {
            throw IllegalArgumentException(
                "OptionList Class: $nm is not available. " +
                "Make sure that it is available to the compiler."
            )
        }
        try {
            mtd = cls.getDeclaredMethod("toUnderlyingValue")
        } catch (e: NoSuchMethodException) {
            throw IllegalArgumentException(
                "Class: $nm must have a toUnderlyingValue() method."
            )
        }

        if (!cls.isEnum) {
            // MIT's exact message (ComponentProcessor.java). Order
            // matches MIT too: the toUnderlyingValue check above runs
            // first, this check second (getEnumConstants() == null
            // in MIT).
            throw IllegalArgumentException(
                "Class: $nm should be an enum and declare enum constants."
            )
        }

        // MIT swallows per-constant failures and drops that option; the
        // old code let one throwing toUnderlyingValue() abort the
        // whole build.
        val consts = cls.enumConstants.mapNotNull { c ->
            try {
                Pair(c.toString(), mtd.invoke(c).toString())
            } catch (_: Exception) {
                null
            }
        }.toMap()

        // The underlying type is the OptionList interface's type
        // argument, read from the DeclaredType (MIT:
        // getInterfaces().get(0).getTypeArguments().get(0)). The old
        // code string-split the generic type name on [<>], so
        // OptionList<List<String>> came out as "java.util.List".
        // The walk finds OptionList through an intermediate interface
        // too (e.g. `interface MyOptions : OptionList<Integer>` +
        // `enum Foo : MyOptions` reads Integer, not String). A bare
        // type variable (a generic intermediate such as
        // `interface MyOptions<T> : OptionList<T>`) falls back to
        // String, as before — a type variable is never a usable
        // underlying type name.
        und = run {
            val ete = (elType as? DeclaredType)?.asElement() as? TypeElement
            val oli = ete?.let { olIf(it) }
                ?: ete?.interfaces?.firstOrNull() as? DeclaredType
            val arg = oli?.typeArguments?.getOrNull(0)
            if (arg != null && arg.kind != TypeKind.TYPEVAR) arg.toString() else "java.lang.String"
        }

        // An enum with no constants (or none surviving the invoke
        // above): MIT returns false and emits no helper. dflt is
        // lateinit, so set it before returning.
        if (consts.isEmpty()) {
            dflt = ""
            return emptyList()
        }

        // We need the enum elements only for finding which enum const has the Default or Deprecated annotation.
        val enclosed = (elType as DeclaredType).asElement().enclosedElements
        val elems = enclosed.filter { consts.containsKey(it.simpleName.toString()) }

        // MIT: the default is the first option, or the LAST option tagged
        // with @Default when there is one.
        dflt = elems.filter { it.getAnnotation(Default::class.java) != null }
            .lastOrNull()?.simpleName?.toString() ?: consts.keys.first()

        val depMap = elems.associate {
            it.simpleName.toString() to (it.getAnnotation(java.lang.Deprecated::class.java) != null || it.getAnnotation(Deprecated::class.java) != null)
        }

        return consts.map {
            Opt(
                deprecated = depMap[it.key] ?: false,
                name = it.key,
                value = it.value,
            ).asJsonObject()
        }
    }

    override fun asJsonObject(): JSONObject {
        // The emitted className is the canonical (dotted) name, exactly
        // as MIT emits it (ComponentProcessor.tryAddOptionList uses
        // optionElem.asType().toString()), and the block type is the
        // canonical name + "Enum", exactly as MIT's javaTypeToYailType
        // does. The Designer derives the same string from className
        // (blocklyeditor utilities.js: optionListKeyToBlocklyType, and
        // YailTypeToBlocklyType passes any string containing 'Enum'
        // through untouched), so the two agree.
        //
        // KNOWN MIT LIMITATION (not fixable in this tool): for a nested
        // enum the dotted name cannot be used by MIT's toolchain
        // downstream. The Designer generates YAIL
        // `(static-field com.example.Outer.Inner "CONST")` for the
        // dropdown, and Kawa — the compiler MIT uses to build apps —
        // cannot resolve a dotted nested-class name there. Verified
        // against kawa-1.11-modified.jar (2026-11-19): a top-level enum
        // compiles to a direct GETSTATIC, while a nested enum compiles
        // to a dynamic variable lookup that fails at runtime ("unbound
        // location"); the binary name (com.example.Outer$Inner)
        // resolves to a direct static-field access in both the REPL
        // and compiled mode. So a nested enum builds and its dropdown
        // shows in the Designer, but any app that uses the dropdown
        // value fails MIT's app build. Emitting the binary name instead
        // would deviate from MIT's components.json format — className
        // and the block type must change together, since the Designer
        // derives the type from className — and cannot be verified
        // without a live Designer import and a live app build, so this
        // tool keeps MIT's format. Do not "fix" this by emitting '$'
        // names without those two live tests.
        val en = ctn(elType).split(".").last()
        // MIT (ComponentProcessor.java:2166): the ButtonShape helper's
        // tag is "Shape", not the enum name.
        val tag = if (en == "ButtonShape") "Shape" else en
        return JSONObject()
            .put("className", ctn(elType))
            .put("key", en)
            .put("tag", tag)
            .put("options", opts())
            .put("underlyingType", und)
            .put("defaultOpt", dflt)
    }

    // True when the enum declares no usable options (empty enum, or
    // every constant's toUnderlyingValue() failed): MIT emits no helper
    // at all for such an enum.
    fun isEmpty(): Boolean = opts().isEmpty()
}
