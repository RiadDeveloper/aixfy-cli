package com.riaddeveloper.aixfy.annotationprocessor.uses

import javax.lang.model.element.AnnotationMirror
import javax.lang.model.element.AnnotationValue
import javax.lang.model.element.Element
import javax.lang.model.element.ExecutableElement
import javax.lang.model.element.TypeElement
import javax.lang.model.util.Elements
import javax.lang.model.util.Types

// Reads MIT's @Uses* annotations off component classes and
// block methods through annotation *mirrors* — never regex over
// source text, and never `getAnnotation()`, so the read does not
// depend on the annotation classes being loadable from the
// processor's own classpath (the same reason the processor's
// native-libraries read uses mirrors).
//
// Every rendered string follows MIT's ComponentProcessor
// (ComponentProcessor.java, appinventor-sources) character for
// character: the same indentation, the same attribute order
// (declaration order of the element annotation's members), the
// same closing-tag quirks (the `</intent-filter>` close is
// indented 4 spaces in MIT, not 6). Where this deliberately
// differs from MIT, the difference is called out in the comment
// on the spot — MIT has a few real bugs here, and copying them
// would ship broken build infos.
class URd(
    private val elementUtils: Elements,
    private val typeUtils: Types,
) {
    companion object {
        const val AP = "com.google.appinventor.components.annotations"
        const val MP = "$AP.androidmanifest"
    }

    // ─── mirror plumbing ────────────────────────────────────────

    // Member name -> value, with the annotation's defaults filled in.
    internal fun AnnotationMirror.vwd(): Map<String, AnnotationValue> =
        elementUtils.getElementValuesWithDefaults(this).entries
            .associate { (m, v) -> m.simpleName.toString() to v }

    internal fun sMem(values: Map<String, AnnotationValue>, n: String): String =
        (values[n]?.value as? String) ?: ""

    internal fun sListMem(values: Map<String, AnnotationValue>, n: String): List<String> =
        (values[n]?.value as? List<*>)
            ?.filterIsInstance<AnnotationValue>()
            ?.mapNotNull { it.value as? String }
            ?: listOf()

    internal fun mListMem(values: Map<String, AnnotationValue>, n: String): List<AnnotationMirror> =
        (values[n]?.value as? List<*>)
            ?.filterIsInstance<AnnotationValue>()
            ?.mapNotNull { it.value as? AnnotationMirror }
            ?: listOf()

    internal fun iMem(values: Map<String, AnnotationValue>, n: String): Int =
        (values[n]?.value as? Int) ?: 0

    internal fun bMem(values: Map<String, AnnotationValue>, n: String): Boolean =
        (values[n]?.value as? Boolean) ?: false

    internal fun AnnotationMirror.qn(): String =
        (annotationType.asElement() as? TypeElement)?.qualifiedName.toString()

    internal fun Element.mir(qn: String): AnnotationMirror? =
        annotationMirrors.firstOrNull { it.qn() == qn }

    // ─── MIT's updateWithNonEmptyValue ──────────────────────────

    internal fun addNE(out: MutableSet<String>, v: String) {
        val t = v.trim()
        if (t.isNotEmpty()) out.add(t)
    }

    internal fun addNE(out: MutableList<String>, v: String) {
        val t = v.trim()
        if (t.isNotEmpty()) out.add(t)
    }

    // ─── element -> XML string (MIT's *ElementToString) ─────────

    // MIT's elementAttributesToString: the String-returning
    // members of the element annotation, in declaration order,
    // each rendered `android:<name>="<value>"`, skipping empty
    // values, joined with one space. MIT iterates
    // getDeclaredMethods() (unspecified order in Java); this
    // iterates the annotation type's enclosed elements, which is
    // declaration order — deterministic, and the order MIT's own
    // source declares them in.
    //
    // Like MIT, values are inserted raw (no XML escaping): MIT
    // does the same, so escaping here would make these strings
    // differ from MIT's processor output for the same annotation.
    internal fun attrsToString(m: AnnotationMirror): String {
        val t = m.annotationType.asElement() as? TypeElement ?: return ""
        val vs = m.vwd()
        val parts = mutableListOf<String>()
        for (member in t.enclosedElements) {
            if (member !is ExecutableElement) continue
            // A String member is an XML attribute; array members
            // are subelements, handled by the caller.
            if (member.returnType.toString() != "java.lang.String") continue
            val v = sMem(vs, member.simpleName.toString())
            if (v.isNotEmpty()) {
                parts.add("android:${member.simpleName}=\"$v\"")
            }
        }
        return parts.joinToString(" ")
    }

    internal fun subsToString(ms: List<AnnotationMirror>): String {
        val sb = StringBuilder()
        for (m in ms) {
            when (m.qn()) {
                "$MP.MetaDataElement" -> sb.append(mdToString(m))
                "$MP.IntentFilterElement" -> sb.append(ifToString(m))
                "$MP.ActionElement" -> sb.append(actToString(m))
                "$MP.CategoryElement" -> sb.append(catToString(m))
                "$MP.DataElement" -> sb.append(datToString(m))
                "$MP.PathPermissionElement" -> sb.append(ppToString(m))
                "$MP.GrantUriPermissionElement" -> sb.append(gupToString(m))
            }
        }
        return sb.toString()
    }

    internal fun actElToString(m: AnnotationMirror): String {
        val vs = m.vwd()
        val sb = StringBuilder("    <activity ")
        sb.append(attrsToString(m))
        sb.append(">\n")
        sb.append(subsToString(mListMem(vs, "metaDataElements")))
        sb.append(subsToString(mListMem(vs, "intentFilters")))
        return sb.append("    </activity>\n").toString()
    }

    internal fun rcvElToString(m: AnnotationMirror): String {
        val vs = m.vwd()
        val sb = StringBuilder("    <receiver ")
        sb.append(attrsToString(m))
        sb.append(">\n")
        sb.append(subsToString(mListMem(vs, "metaDataElements")))
        sb.append(subsToString(mListMem(vs, "intentFilters")))
        return sb.append("    </receiver>\n").toString()
    }

    internal fun svcElToString(m: AnnotationMirror): String {
        val vs = m.vwd()
        val sb = StringBuilder("    <service ")
        sb.append(attrsToString(m))
        sb.append(">\n")
        sb.append(subsToString(mListMem(vs, "metaDataElements")))
        sb.append(subsToString(mListMem(vs, "intentFilters")))
        return sb.append("    </service>\n").toString()
    }

    internal fun prvElToString(m: AnnotationMirror): String {
        val vs = m.vwd()
        val sb = StringBuilder("    <provider ")
        sb.append(attrsToString(m))
        sb.append(">\n")
        sb.append(subsToString(mListMem(vs, "metaDataElements")))
        sb.append(subsToString(mListMem(vs, "pathPermissionElement")))
        sb.append(subsToString(mListMem(vs, "grantUriPermissionElement")))
        return sb.append("    </provider>\n").toString()
    }

    internal fun mdToString(m: AnnotationMirror): String {
        val sb = StringBuilder("      <meta-data ")
        sb.append(attrsToString(m))
        return sb.append("/>\n").toString()
    }

    internal fun ifToString(m: AnnotationMirror): String {
        val vs = m.vwd()
        val sb = StringBuilder("      <intent-filter ")
        sb.append(attrsToString(m))
        sb.append(">\n")
        sb.append(subsToString(mListMem(vs, "actionElements")))
        sb.append(subsToString(mListMem(vs, "categoryElements")))
        sb.append(subsToString(mListMem(vs, "dataElements")))
        // MIT's closing tag is indented 4 spaces here, not 6 —
        // kept exactly as MIT writes it.
        return sb.append("    </intent-filter>\n").toString()
    }

    internal fun ifToIntentString(m: AnnotationMirror): String {
        val vs = m.vwd()
        val sb = StringBuilder("      <intent>\n")
        sb.append(subsToString(mListMem(vs, "actionElements")))
        sb.append(subsToString(mListMem(vs, "categoryElements")))
        sb.append(subsToString(mListMem(vs, "dataElements")))
        return sb.append("    </intent>\n").toString()
    }

    internal fun actToString(m: AnnotationMirror): String {
        val sb = StringBuilder("        <action ")
        sb.append(attrsToString(m))
        return sb.append("/>\n").toString()
    }

    internal fun catToString(m: AnnotationMirror): String {
        val sb = StringBuilder("        <category ")
        sb.append(attrsToString(m))
        return sb.append("/>\n").toString()
    }

    internal fun datToString(m: AnnotationMirror): String {
        val sb = StringBuilder("        <data ")
        sb.append(attrsToString(m))
        return sb.append("/>\n").toString()
    }

    internal fun ppToString(m: AnnotationMirror): String {
        val sb = StringBuilder("        <path-permission ")
        sb.append(attrsToString(m))
        return sb.append("/>\n").toString()
    }

    internal fun gupToString(m: AnnotationMirror): String {
        val sb = StringBuilder("        <grant-uri-permission ")
        sb.append(attrsToString(m))
        return sb.append("/>\n").toString()
    }

    internal fun featToString(m: AnnotationMirror): String {
        val vs = m.vwd()
        val sb = StringBuilder("  <uses-feature android:name=\"")
        sb.append(sMem(vs, "name"))
        sb.append("\" android:required=\"")
        sb.append(bMem(vs, "required"))
        sb.append("\" ")
        val gl = iMem(vs, "glEsVersion")
        if (gl != -1) {
            sb.append("android:glEsVersion=\"")
            sb.append(gl)
            sb.append("\" ")
        }
        return sb.append("/>\n").toString()
    }

    internal fun xmlToString(m: AnnotationMirror): String {
        val vs = m.vwd()
        return sMem(vs, "dir") + "/" +
            sMem(vs, "name") + ":" +
            sMem(vs, "content")
    }

    // Superclass chain from [e] up to (not including) Object.
    internal fun chainOf(e: TypeElement): List<TypeElement> {
        val chain = mutableListOf<TypeElement>()
        var cur: Element? = e
        while (cur is TypeElement) {
            chain.add(cur)
            cur = try {
                val sm: javax.lang.model.type.TypeMirror = cur.superclass
                (typeUtils.asElement(sm) as? TypeElement)
                    ?.takeIf { it.qualifiedName.toString() != "java.lang.Object" }
            } catch (ex: Exception) {
                null
            }
        }
        return chain
    }
}
