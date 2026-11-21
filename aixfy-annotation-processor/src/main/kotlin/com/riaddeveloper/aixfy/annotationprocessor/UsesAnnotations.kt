package com.riaddeveloper.aixfy.annotationprocessor

import javax.lang.model.element.AnnotationMirror
import javax.lang.model.element.AnnotationValue
import javax.lang.model.element.Element
import javax.lang.model.element.ExecutableElement
import javax.lang.model.element.TypeElement
import javax.lang.model.type.TypeMirror
import javax.lang.model.util.Elements
import javax.lang.model.util.Types

/**
 * One permission constraint, as MIT renders it into the
 * `"permissionConstraints"` object: `maxSdkVersion` only when
 * > 0, `usesPermissionFlags` only when non-empty, and the whole
 * key omitted when a component has no constraints
 * (ComponentListGenerator.appendPermissionConstraints).
 */
data class PermissionConstraintData(
    val name: String,
    val maxSdkVersion: Int = -1,
    val usesPermissionFlags: String = "",
)

/**
 * The conditional (per-block) annotations of one block, keyed by
 * block name in the `"conditionals"` object. MIT supports
 * conditionals ONLY for permissions, broadcast receivers,
 * queries, services and content providers
 * (ComponentProcessor.processConditionalAnnotations) — never for
 * native libraries, libraries, assets, activities, metadata,
 * xmls or features — and aixfy implements exactly that set.
 */
data class ConditionalUses(
    val permissions: List<String> = listOf(),
    val permissionConstraints: Map<String, PermissionConstraintData> = mapOf(),
    val broadcastReceivers: List<String> = listOf(),
    val queries: List<String> = listOf(),
    val services: List<String> = listOf(),
    val contentProviders: List<String> = listOf(),
)

/**
 * Everything one component declares through MIT's @Uses*
 * annotations, read off the component class (and its
 * superclasses, the way MIT's ComponentProcessor copies a
 * parent component's sets into the child).
 */
data class UsesInfo(
    val permissions: List<String> = listOf(),
    val permissionConstraints: Map<String, PermissionConstraintData> = mapOf(),
    val libraries: List<String> = listOf(),
    val assets: List<String> = listOf(),
    val activities: List<String> = listOf(),
    val metadata: List<String> = listOf(),
    val activityMetadata: List<String> = listOf(),
    val broadcastReceivers: List<String> = listOf(),
    val queries: List<String> = listOf(),
    val services: List<String> = listOf(),
    val contentProviders: List<String> = listOf(),
    val xmls: List<String> = listOf(),
    val features: List<String> = listOf(),
    /** Legacy singular key, from the deprecated @SimpleBroadcastReceiver. */
    val broadcastReceiver: List<String> = listOf(),
    /** Block name -> conditional annotations on that block's method(s). */
    val conditionals: Map<String, ConditionalUses> = mapOf(),
)

/**
 * Reads MIT's @Uses* annotations off component classes and
 * block methods through annotation *mirrors* — never regex over
 * source text, and never `getAnnotation()`, so the read does not
 * depend on the annotation classes being loadable from the
 * processor's own classpath (the same reason
 * AixfyProcessor.nativeLibrariesOf uses mirrors).
 *
 * Every rendered string follows MIT's ComponentProcessor
 * (ComponentProcessor.java, appinventor-sources) character for
 * character: the same indentation, the same attribute order
 * (declaration order of the element annotation's members), the
 * same closing-tag quirks (the `</intent-filter>` close is
 * indented 4 spaces in MIT, not 6). Where aixfy deliberately
 * differs from MIT, the difference is called out in the comment
 * on the spot — MIT has a few real bugs here, and copying them
 * would ship broken build infos.
 */
class UsesAnnotationReader(
    private val elementUtils: Elements,
    private val typeUtils: Types,
) {
    companion object {
        const val ANNOTATIONS_PKG =
            "com.google.appinventor.components.annotations"
        const val MANIFEST_PKG = "$ANNOTATIONS_PKG.androidmanifest"
    }

    // ─── mirror plumbing ────────────────────────────────────────

    /** Member name -> value, with the annotation's defaults filled in. */
    private fun AnnotationMirror.valuesWithDefaults():
        Map<String, AnnotationValue> =
        elementUtils.getElementValuesWithDefaults(this).entries
            .associate { (method, value) -> method.simpleName.toString() to value }

    private fun stringMember(
        mirror: AnnotationMirror,
        values: Map<String, AnnotationValue>,
        name: String,
    ): String = (values[name]?.value as? String) ?: ""

    private fun stringListMember(
        mirror: AnnotationMirror,
        values: Map<String, AnnotationValue>,
        name: String,
    ): List<String> =
        (values[name]?.value as? List<*>)
            ?.filterIsInstance<AnnotationValue>()
            ?.mapNotNull { it.value as? String }
            ?: listOf()

    private fun mirrorListMember(
        mirror: AnnotationMirror,
        values: Map<String, AnnotationValue>,
        name: String,
    ): List<AnnotationMirror> =
        (values[name]?.value as? List<*>)
            ?.filterIsInstance<AnnotationValue>()
            ?.mapNotNull { it.value as? AnnotationMirror }
            ?: listOf()

    private fun intMember(
        mirror: AnnotationMirror,
        values: Map<String, AnnotationValue>,
        name: String,
    ): Int = (values[name]?.value as? Int) ?: 0

    private fun boolMember(
        mirror: AnnotationMirror,
        values: Map<String, AnnotationValue>,
        name: String,
    ): Boolean = (values[name]?.value as? Boolean) ?: false

    private fun AnnotationMirror.qualifiedName(): String =
        (annotationType.asElement() as? TypeElement)
            ?.qualifiedName.toString()

    private fun Element.mirrorOf(qualifiedName: String): AnnotationMirror? =
        annotationMirrors.firstOrNull {
            it.qualifiedName() == qualifiedName
        }

    // ─── MIT's updateWithNonEmptyValue ──────────────────────────

    private fun addNonEmpty(out: MutableSet<String>, value: String) {
        val trimmed = value.trim()
        if (trimmed.isNotEmpty()) out.add(trimmed)
    }

    private fun addNonEmpty(out: MutableList<String>, value: String) {
        val trimmed = value.trim()
        if (trimmed.isNotEmpty()) out.add(trimmed)
    }

    // ─── element -> XML string (MIT's *ElementToString) ─────────

    /**
     * MIT's elementAttributesToString: the String-returning
     * members of the element annotation, in declaration order,
     * each rendered `android:<name>="<value>"`, skipping empty
     * values, joined with one space. MIT iterates
     * getDeclaredMethods() (unspecified order in Java); aixfy
     * iterates the annotation type's enclosed elements, which is
     * declaration order — deterministic, and the order MIT's own
     * source declares them in.
     *
     * Like MIT, values are inserted raw (no XML escaping): MIT
     * does the same, so escaping here would make aixfy's strings
     * differ from MIT's processor output for the same annotation.
     */
    private fun elementAttributesToString(mirror: AnnotationMirror): String {
        val type = mirror.annotationType.asElement() as? TypeElement
            ?: return ""
        val values = mirror.valuesWithDefaults()
        val parts = mutableListOf<String>()
        for (member in type.enclosedElements) {
            if (member !is ExecutableElement) continue
            // A String member is an XML attribute; array members
            // are subelements, handled by the caller.
            if (member.returnType.toString() != "java.lang.String") continue
            val value = stringMember(mirror, values, member.simpleName.toString())
            if (value.isNotEmpty()) {
                parts.add("android:${member.simpleName}=\"$value\"")
            }
        }
        return parts.joinToString(" ")
    }

    private fun subelementsToString(mirrors: List<AnnotationMirror>): String {
        val sb = StringBuilder()
        for (mirror in mirrors) {
            when (mirror.qualifiedName()) {
                "$MANIFEST_PKG.MetaDataElement" ->
                    sb.append(metaDataElementToString(mirror))
                "$MANIFEST_PKG.IntentFilterElement" ->
                    sb.append(intentFilterElementToString(mirror))
                "$MANIFEST_PKG.ActionElement" ->
                    sb.append(actionElementToString(mirror))
                "$MANIFEST_PKG.CategoryElement" ->
                    sb.append(categoryElementToString(mirror))
                "$MANIFEST_PKG.DataElement" ->
                    sb.append(dataElementToString(mirror))
                "$MANIFEST_PKG.PathPermissionElement" ->
                    sb.append(pathPermissionElementToString(mirror))
                "$MANIFEST_PKG.GrantUriPermissionElement" ->
                    sb.append(grantUriPermissionElementToString(mirror))
            }
        }
        return sb.toString()
    }

    private fun activityElementToString(mirror: AnnotationMirror): String {
        val values = mirror.valuesWithDefaults()
        val sb = StringBuilder("    <activity ")
        sb.append(elementAttributesToString(mirror))
        sb.append(">\n")
        sb.append(subelementsToString(mirrorListMember(mirror, values, "metaDataElements")))
        sb.append(subelementsToString(mirrorListMember(mirror, values, "intentFilters")))
        return sb.append("    </activity>\n").toString()
    }

    private fun receiverElementToString(mirror: AnnotationMirror): String {
        val values = mirror.valuesWithDefaults()
        val sb = StringBuilder("    <receiver ")
        sb.append(elementAttributesToString(mirror))
        sb.append(">\n")
        sb.append(subelementsToString(mirrorListMember(mirror, values, "metaDataElements")))
        sb.append(subelementsToString(mirrorListMember(mirror, values, "intentFilters")))
        return sb.append("    </receiver>\n").toString()
    }

    private fun serviceElementToString(mirror: AnnotationMirror): String {
        val values = mirror.valuesWithDefaults()
        val sb = StringBuilder("    <service ")
        sb.append(elementAttributesToString(mirror))
        sb.append(">\n")
        sb.append(subelementsToString(mirrorListMember(mirror, values, "metaDataElements")))
        sb.append(subelementsToString(mirrorListMember(mirror, values, "intentFilters")))
        return sb.append("    </service>\n").toString()
    }

    private fun providerElementToString(mirror: AnnotationMirror): String {
        val values = mirror.valuesWithDefaults()
        val sb = StringBuilder("    <provider ")
        sb.append(elementAttributesToString(mirror))
        sb.append(">\n")
        sb.append(subelementsToString(mirrorListMember(mirror, values, "metaDataElements")))
        sb.append(subelementsToString(mirrorListMember(mirror, values, "pathPermissionElement")))
        sb.append(subelementsToString(mirrorListMember(mirror, values, "grantUriPermissionElement")))
        return sb.append("    </provider>\n").toString()
    }

    private fun metaDataElementToString(mirror: AnnotationMirror): String {
        val sb = StringBuilder("      <meta-data ")
        sb.append(elementAttributesToString(mirror))
        return sb.append("/>\n").toString()
    }

    private fun intentFilterElementToString(mirror: AnnotationMirror): String {
        val values = mirror.valuesWithDefaults()
        val sb = StringBuilder("      <intent-filter ")
        sb.append(elementAttributesToString(mirror))
        sb.append(">\n")
        sb.append(subelementsToString(mirrorListMember(mirror, values, "actionElements")))
        sb.append(subelementsToString(mirrorListMember(mirror, values, "categoryElements")))
        sb.append(subelementsToString(mirrorListMember(mirror, values, "dataElements")))
        // MIT's closing tag is indented 4 spaces here, not 6 —
        // kept exactly as MIT writes it.
        return sb.append("    </intent-filter>\n").toString()
    }

    private fun intentFilterElementToIntentString(mirror: AnnotationMirror): String {
        val values = mirror.valuesWithDefaults()
        val sb = StringBuilder("      <intent>\n")
        sb.append(subelementsToString(mirrorListMember(mirror, values, "actionElements")))
        sb.append(subelementsToString(mirrorListMember(mirror, values, "categoryElements")))
        sb.append(subelementsToString(mirrorListMember(mirror, values, "dataElements")))
        return sb.append("    </intent>\n").toString()
    }

    private fun actionElementToString(mirror: AnnotationMirror): String {
        val sb = StringBuilder("        <action ")
        sb.append(elementAttributesToString(mirror))
        return sb.append("/>\n").toString()
    }

    private fun categoryElementToString(mirror: AnnotationMirror): String {
        val sb = StringBuilder("        <category ")
        sb.append(elementAttributesToString(mirror))
        return sb.append("/>\n").toString()
    }

    private fun dataElementToString(mirror: AnnotationMirror): String {
        val sb = StringBuilder("        <data ")
        sb.append(elementAttributesToString(mirror))
        return sb.append("/>\n").toString()
    }

    private fun pathPermissionElementToString(mirror: AnnotationMirror): String {
        val sb = StringBuilder("        <path-permission ")
        sb.append(elementAttributesToString(mirror))
        return sb.append("/>\n").toString()
    }

    private fun grantUriPermissionElementToString(mirror: AnnotationMirror): String {
        val sb = StringBuilder("        <grant-uri-permission ")
        sb.append(elementAttributesToString(mirror))
        return sb.append("/>\n").toString()
    }

    private fun featureElementToString(mirror: AnnotationMirror): String {
        val values = mirror.valuesWithDefaults()
        val sb = StringBuilder("  <uses-feature android:name=\"")
        sb.append(stringMember(mirror, values, "name"))
        sb.append("\" android:required=\"")
        sb.append(boolMember(mirror, values, "required"))
        sb.append("\" ")
        val glEsVersion = intMember(mirror, values, "glEsVersion")
        if (glEsVersion != -1) {
            sb.append("android:glEsVersion=\"")
            sb.append(glEsVersion)
            sb.append("\" ")
        }
        return sb.append("/>\n").toString()
    }

    private fun xmlElementToString(mirror: AnnotationMirror): String {
        val values = mirror.valuesWithDefaults()
        return stringMember(mirror, values, "dir") + "/" +
            stringMember(mirror, values, "name") + ":" +
            stringMember(mirror, values, "content")
    }

    // ─── class-level collection ─────────────────────────────────

    /**
     * Reads every class-level @Uses* annotation off [element]
     * and its superclasses, the way MIT's ComponentProcessor
     * does it: the parent's sets are copied in first, then the
     * class's own declarations are added (so on a name clash the
     * child's own declaration wins for the deduped maps).
     *
     * Divergences from MIT, deliberate and documented:
     * - Features: MIT dedups by name only within one
     *   @UsesFeatures annotation (a parent and a child declaring
     *   the same feature with different `required` values both
     *   land in the set, as different strings). Aixfy dedups by
     *   name across the whole chain, preferring `required=true`,
     *   so the build info never carries two `<uses-feature>`
     *   entries for one feature.
     * - @SimpleBroadcastReceiver with a blank className is a
     *   no-op here; MIT would emit the garbage string ",".
     * - `value()` entries (permissions, libraries) are skipped
     *   when empty; MIT adds them verbatim, empty strings
     *   included, and the build server drops empties again.
     */
    fun classUses(element: TypeElement): UsesInfo {
        // Chain from the component up to (not including) Object,
        // then read parent-first so the child's own declarations
        // win the deduped maps.
        val chain = mutableListOf<TypeElement>()
        var current: Element? = element
        while (current is TypeElement) {
            chain.add(current)
            current = try {
                val superMirror: TypeMirror = current.superclass
                (typeUtils.asElement(superMirror) as? TypeElement)
                    ?.takeIf { it.qualifiedName.toString() != "java.lang.Object" }
            } catch (e: Exception) {
                null
            }
        }
        chain.reverse()

        val permissions = linkedSetOf<String>()
        val permissionConstraints = linkedMapOf<String, PermissionConstraintData>()
        val libraries = linkedSetOf<String>()
        val assets = linkedSetOf<String>()
        val activities = linkedSetOf<String>()
        val metadata = linkedSetOf<String>()
        val activityMetadata = linkedSetOf<String>()
        val broadcastReceivers = linkedSetOf<String>()
        val queries = linkedSetOf<String>()
        val services = linkedSetOf<String>()
        val contentProviders = linkedSetOf<String>()
        val xmls = linkedSetOf<String>()
        // Feature name -> rendered string, preferring required=true.
        val featuresByName = linkedMapOf<String, Pair<Boolean, String>>()
        val broadcastReceiver = linkedSetOf<String>()

        for (type in chain) {
            type.mirrorOf("$ANNOTATIONS_PKG.UsesPermissions")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                stringMember(mirror, values, "permissionNames").split(",")
                    .forEach { addNonEmpty(permissions, it) }
                stringListMember(mirror, values, "value")
                    .forEach { addNonEmpty(permissions, it) }
                for (constraint in mirrorListMember(mirror, values, "constraints")) {
                    val cValues = constraint.valuesWithDefaults()
                    val name = stringMember(constraint, cValues, "name")
                    if (name.isEmpty()) continue
                    permissions.add(name)
                    permissionConstraints[name] = PermissionConstraintData(
                        name = name,
                        maxSdkVersion = intMember(constraint, cValues, "maxSdkVersion"),
                        usesPermissionFlags = stringMember(constraint, cValues, "usesPermissionFlags"),
                    )
                }
            }
            type.mirrorOf("$ANNOTATIONS_PKG.UsesLibraries")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                stringMember(mirror, values, "libraries").split(",")
                    .forEach { addNonEmpty(libraries, it) }
                stringListMember(mirror, values, "value")
                    .forEach { addNonEmpty(libraries, it) }
            }
            type.mirrorOf("$ANNOTATIONS_PKG.UsesAssets")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                stringMember(mirror, values, "fileNames").split(",")
                    .forEach { addNonEmpty(assets, it) }
            }
            type.mirrorOf("$ANNOTATIONS_PKG.UsesActivities")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                mirrorListMember(mirror, values, "activities")
                    .forEach { addNonEmpty(activities, activityElementToString(it)) }
            }
            type.mirrorOf("$ANNOTATIONS_PKG.UsesApplicationMetadata")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                mirrorListMember(mirror, values, "metaDataElements")
                    .forEach { addNonEmpty(metadata, metaDataElementToString(it)) }
            }
            type.mirrorOf("$ANNOTATIONS_PKG.UsesActivityMetadata")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                mirrorListMember(mirror, values, "metaDataElements")
                    .forEach { addNonEmpty(activityMetadata, metaDataElementToString(it)) }
            }
            type.mirrorOf("$ANNOTATIONS_PKG.UsesBroadcastReceivers")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                mirrorListMember(mirror, values, "receivers")
                    .forEach { addNonEmpty(broadcastReceivers, receiverElementToString(it)) }
            }
            type.mirrorOf("$ANNOTATIONS_PKG.UsesQueries")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                for (packageName in stringListMember(mirror, values, "packageNames")) {
                    if (packageName.isNotEmpty()) {
                        queries.add("<package android:name=\"$packageName\" />")
                    }
                }
                mirrorListMember(mirror, values, "intents")
                    .forEach { addNonEmpty(queries, intentFilterElementToIntentString(it)) }
                mirrorListMember(mirror, values, "providers")
                    .forEach { addNonEmpty(queries, providerElementToString(it)) }
            }
            type.mirrorOf("$ANNOTATIONS_PKG.UsesServices")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                mirrorListMember(mirror, values, "services")
                    .forEach { addNonEmpty(services, serviceElementToString(it)) }
            }
            type.mirrorOf("$ANNOTATIONS_PKG.UsesContentProviders")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                mirrorListMember(mirror, values, "providers")
                    .forEach { addNonEmpty(contentProviders, providerElementToString(it)) }
            }
            type.mirrorOf("$ANNOTATIONS_PKG.UsesXmls")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                mirrorListMember(mirror, values, "xmls")
                    .forEach { addNonEmpty(xmls, xmlElementToString(it)) }
            }
            type.mirrorOf("$ANNOTATIONS_PKG.UsesFeatures")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                for (feature in mirrorListMember(mirror, values, "features")) {
                    val fValues = feature.valuesWithDefaults()
                    val name = stringMember(feature, fValues, "name")
                    if (name.isEmpty()) continue
                    val required = boolMember(feature, fValues, "required")
                    val previous = featuresByName[name]
                    if (previous == null || (required && !previous.first)) {
                        // MIT's updateWithNonEmptyValue trims every
                        // build-info string, including the feature
                        // strings (which start with two spaces and
                        // end with a newline as rendered).
                        featuresByName[name] = required to featureElementToString(feature).trim()
                    }
                }
            }
            type.mirrorOf("$ANNOTATIONS_PKG.SimpleBroadcastReceiver")?.let { mirror ->
                val values = mirror.valuesWithDefaults()
                // MIT takes only the first class name (break after
                // the first iteration) and appends every action,
                // comma-separated.
                val className = stringMember(mirror, values, "className")
                    .split(",").firstOrNull()?.trim() ?: ""
                if (className.isNotEmpty()) {
                    val sb = StringBuilder(className)
                    for (action in stringMember(mirror, values, "actions").split(",")) {
                        sb.append(",").append(action.trim())
                    }
                    broadcastReceiver.add(sb.toString())
                }
            }
        }

        return UsesInfo(
            permissions = permissions.toList(),
            permissionConstraints = permissionConstraints,
            libraries = libraries.toList(),
            assets = assets.toList(),
            activities = activities.toList(),
            metadata = metadata.toList(),
            activityMetadata = activityMetadata.toList(),
            broadcastReceivers = broadcastReceivers.toList(),
            queries = queries.toList(),
            services = services.toList(),
            contentProviders = contentProviders.toList(),
            xmls = xmls.toList(),
            features = featuresByName.values.map { it.second },
            broadcastReceiver = broadcastReceiver.toList(),
        )
    }

    // ─── conditional (per-block) collection ─────────────────────

    /**
     * Reads the conditional @Uses* annotations off one block
     * method, or null when the method carries none of them.
     * MIT's processConditionalAnnotations, with two fixes for
     * MIT bugs (both documented here, not copied):
     * - Conditional permissions gather only `value()` +
     *   constraints — NOT `permissionNames()` — exactly like MIT.
     * - MIT stores conditional permission constraints with a
     *   wrong map key (`containsKey(constraint.name())` on a map
     *   keyed by block name, then `.get(blockName)` on a map that
     *   may not contain the block) and replaces the whole
     *   per-block map for every constraint, so only the last
     *   constraint of a block survives. Aixfy accumulates them
     *   per block, correctly.
     */
    fun conditionalUses(method: Element): ConditionalUses? {
        var found = false
        val permissions = sortedSetOf<String>()
        val permissionConstraints = linkedMapOf<String, PermissionConstraintData>()
        val broadcastReceivers = linkedSetOf<String>()
        val queries = linkedSetOf<String>()
        val services = linkedSetOf<String>()
        val contentProviders = linkedSetOf<String>()

        method.mirrorOf("$ANNOTATIONS_PKG.UsesPermissions")?.let { mirror ->
            found = true
            val values = mirror.valuesWithDefaults()
            // NOTE: permissionNames() deliberately NOT read here —
            // MIT's conditional path ignores it.
            stringListMember(mirror, values, "value")
                .forEach { addNonEmpty(permissions, it) }
            for (constraint in mirrorListMember(mirror, values, "constraints")) {
                val cValues = constraint.valuesWithDefaults()
                val name = stringMember(constraint, cValues, "name")
                if (name.isEmpty()) continue
                permissions.add(name)
                permissionConstraints[name] = PermissionConstraintData(
                    name = name,
                    maxSdkVersion = intMember(constraint, cValues, "maxSdkVersion"),
                    usesPermissionFlags = stringMember(constraint, cValues, "usesPermissionFlags"),
                )
            }
        }
        method.mirrorOf("$ANNOTATIONS_PKG.UsesBroadcastReceivers")?.let { mirror ->
            found = true
            val values = mirror.valuesWithDefaults()
            mirrorListMember(mirror, values, "receivers")
                .forEach { addNonEmpty(broadcastReceivers, receiverElementToString(it)) }
        }
        method.mirrorOf("$ANNOTATIONS_PKG.UsesQueries")?.let { mirror ->
            found = true
            val values = mirror.valuesWithDefaults()
            for (packageName in stringListMember(mirror, values, "packageNames")) {
                if (packageName.isNotEmpty()) {
                    queries.add("<package android:name=\"$packageName\" />")
                }
            }
            mirrorListMember(mirror, values, "intents")
                .forEach { addNonEmpty(queries, intentFilterElementToIntentString(it)) }
            mirrorListMember(mirror, values, "providers")
                .forEach { addNonEmpty(queries, providerElementToString(it)) }
        }
        method.mirrorOf("$ANNOTATIONS_PKG.UsesServices")?.let { mirror ->
            found = true
            val values = mirror.valuesWithDefaults()
            mirrorListMember(mirror, values, "services")
                .forEach { addNonEmpty(services, serviceElementToString(it)) }
        }
        method.mirrorOf("$ANNOTATIONS_PKG.UsesContentProviders")?.let { mirror ->
            found = true
            val values = mirror.valuesWithDefaults()
            mirrorListMember(mirror, values, "providers")
                .forEach { addNonEmpty(contentProviders, providerElementToString(it)) }
        }

        if (!found) return null
        return ConditionalUses(
            permissions = permissions.toList(),
            permissionConstraints = permissionConstraints,
            broadcastReceivers = broadcastReceivers.toList(),
            queries = queries.toList(),
            services = services.toList(),
            contentProviders = contentProviders.toList(),
        )
    }

    /**
     * Merges two ConditionalUses for the same block name (a
     * property's getter and setter are two methods for one block).
     * MIT overwrites: each processConditionalAnnotations call
     * `put`s a fresh array, so the setter's annotations replace
     * the getter's. Aixfy unions them — both accessors belong to
     * the one block, and dropping either would lose a permission
     * the block needs.
     */
    fun mergeConditional(
        existing: ConditionalUses,
        extra: ConditionalUses,
    ): ConditionalUses {
        fun union(a: List<String>, b: List<String>): List<String> {
            val out = linkedSetOf<String>()
            out.addAll(a)
            out.addAll(b)
            return out.toList()
        }
        return ConditionalUses(
            permissions = union(existing.permissions, extra.permissions).sorted(),
            permissionConstraints = existing.permissionConstraints + extra.permissionConstraints,
            broadcastReceivers = union(existing.broadcastReceivers, extra.broadcastReceivers),
            queries = union(existing.queries, extra.queries),
            services = union(existing.services, extra.services),
            contentProviders = union(existing.contentProviders, extra.contentProviders),
        )
    }
}
