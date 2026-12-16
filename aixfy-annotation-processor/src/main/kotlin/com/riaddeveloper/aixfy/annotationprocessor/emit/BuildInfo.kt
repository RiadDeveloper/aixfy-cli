package com.riaddeveloper.aixfy.annotationprocessor.emit

import com.riaddeveloper.aixfy.annotationprocessor.util.aixfyBuildRawDir
import com.riaddeveloper.aixfy.annotationprocessor.util.aixfyEnv

import com.riaddeveloper.aixfy.annotationprocessor.model.AixfyYaml
import com.riaddeveloper.aixfy.annotationprocessor.model.Ext
import com.riaddeveloper.aixfy.annotationprocessor.uses.CU
import com.riaddeveloper.aixfy.annotationprocessor.uses.PCD
import org.w3c.dom.Attr
import org.w3c.dom.DOMException
import org.w3c.dom.Document
import org.w3c.dom.Element
import org.w3c.dom.Node
import org.xml.sax.SAXException
import shaded.org.json.JSONArray
import shaded.org.json.JSONObject
import java.io.IOException
import java.nio.file.Paths
import javax.xml.parsers.DocumentBuilderFactory
import javax.xml.parsers.ParserConfigurationException
import kotlin.io.path.createDirectories
import kotlin.io.path.exists

// MIT's res-path rule for a custom-XML entry (XmlConfig.createXmls
// in appinventor-sources): an optional resource directory — one of
// layout, values, drawable, mipmap, xml, color, menu, animator,
// anim, with an optional qualifier suffix such as values-v21 — and
// a file name starting with a lowercase letter, containing only
// letters, digits, '-', '+' and '_', ending in .xml. Mirrored in
// Go as xmlResPathPattern (pkg/commands/xmls.go); keep the two in
// sync.
private val XML_RES_PATH =
    Regex("""^(?:(layout|values|drawable|mipmap|xml|color|menu|animator|anim)[a-zA-Z0-9-+_]*/)?[a-z][a-zA-Z0-9-+_]*\.xml$""")

internal class InfoGen(
    private val exts: List<Ext>,
) {
    private val projectRoot = aixfyEnv("AIXFY_PROJECT_ROOT")
        ?: throw IllegalStateException(
            "AIXFY_PROJECT_ROOT environment variable is not set; the build must set it to the " +
            "extension project directory before running the annotation processor."
        )
    private val rawBuildDir = aixfyBuildRawDir(projectRoot).apply {
        if (!this.exists()) this.createDirectories()
    }

    // Generate component_build_infos.json file.
    @Throws(IOException::class, ParserConfigurationException::class, SAXException::class)
    fun gen() {
        val yaml = loadYaml(projectRoot)
        val arr = JSONArray()
        // A bare key in aixfy.yml decodes to null (see AixfyYaml):
        // null means the field's old default here.
        val authors = yaml.authors ?: listOf()
        val authorStr = if (authors.isNotEmpty()) authors.joinToString(", ") else (yaml.author ?: "")

        for (ext in exts) {
            // Same threshold as above: the annotation default is 14, so
            // only a value above 14 counts as explicitly set.
            val finalMinSdk = finSdk(ext.androidMinSdk, yaml.minSdk ?: 7)
            val o = JSONObject()
                .put("type", ext.fqcn)
                .put("androidMinSdk", listOf(finalMinSdk.toString()))
                .put("author", authorStr)

            // Assets: the `assets:` list from aixfy.yml plus any
            // @UsesAssets file names, deduped (see mrgAssets).
            val assets = mrgAssets(yaml.assets ?: listOf(), ext.uses.assets)
            o.put("assets", assets)
            // Libraries: the @UsesLibraries names go verbatim into
            // "libraries" (the Go build appends the shipped AAR /
            // shared-jar names to this array afterwards, never
            // replacing it). The key is always written, even empty:
            // MIT's ExternalComponentGenerator reads it with
            // getJSONArray("libraries"), which throws when the key
            // is missing.
            o.put("libraries", JSONArray(ext.uses.libraries))

            arr.put(o)
        }

        val mergedManifest = Paths.get(rawBuildDir.toString(), "..", "files", "AndroidManifest.xml")
        val manifest = if (mergedManifest.exists()) {
            mergedManifest.toFile()
        } else {
            Paths.get(projectRoot, "src", "AndroidManifest.xml").toFile()
        }

        // A project with zero extensions leaves the array empty; accessing
        // index 0 would throw IndexOutOfBoundsException. Just write the
        // empty array and let the build fail later with a clear error.
        if (arr.length() == 0) {
            val f =
                Paths.get(rawBuildDir.toString(), "files", "component_build_infos.json").toFile().apply {
                    this.parentFile.mkdirs()
                }
            f.writeText(sJson(arr))
            return
        }

        // XXE hardening: the manifest is the project's own file, but a
        // DOCTYPE with external entities must never be expanded here.
        val factory = DocumentBuilderFactory.newInstance().apply {
            setFeature("http://apache.org/xml/features/disallow-doctype-decl", true)
            setFeature("http://xml.org/sax/features/external-general-entities", false)
            setFeature("http://xml.org/sax/features/external-parameter-entities", false)
            setFeature("http://apache.org/xml/features/nonvalidating/load-external-dtd", false)
            isXIncludeAware = false
            isExpandEntityReferences = false
        }
        val builder = factory.newDocumentBuilder()
        val doc = builder.parse(manifest)

        // Application elements, split into MIT's canonical build-info
        // keys instead of dumping everything into "activities" (a
        // receiver or service string in "activities" is ignored by the
        // build server, so the component silently lost it). "activities"
        // still carries the activity/activity-alias elements, for
        // compatibility with consumers that only read that key.
        val appElements = appElsByTag(doc)
        // Permissions: <uses-permission> plus the SDK-gated variants,
        // which used to be silently dropped.
        val permissions = JSONArray()
        for (tag in listOf("uses-permission", "uses-permission-sdk-23", "uses-permission-sdk-m")) {
            val nodes = doc.getElementsByTagName(tag)
            for (i in 0 until nodes.length) {
                permissions.put(xmlStr(nodes.item(i), "manifest"))
            }
        }
        // <queries> children (each <package>/<intent>/<provider> as its
        // own string, the way MIT emits them) and <uses-feature>
        // elements, both read from the merged manifest the Go merger
        // now preserves.
        val queries = JSONArray(qXmlStrs(doc))
        val features = JSONArray()
        val featureNodes = doc.getElementsByTagName("uses-feature")
        for (i in 0 until featureNodes.length) {
            val s = xmlStr(featureNodes.item(i), "manifest")
            if (s.isNotEmpty()) features.put(s)
        }

        // Activities and permissions belong to the extension as a whole, so
        // every component carries them: with two components, writing them
        // only to the first meant an app using only the second component
        // silently lost its activities/permissions.
        //
        // Custom XML files (`xmls:` in aixfy.yml) belong to the extension
        // the same way: every component carries the same list, rendered
        // exactly as MIT's ComponentProcessor renders @UsesXmls — one
        // "dir/name:content" string per file (see xmlsStrs). Native
        // libraries are per-component: each component carries exactly
        // what its own @UsesNativeLibraries (and its superclasses')
        // declares, rendered the way MIT's ComponentProcessor renders
        // it — the file name plus the ABI suffix (`-v7a` / `-v8a` /
        // `-x8a`, unsuffixed for `libraries()`), under the canonical
        // `"native"` key (ComponentDescriptorConstants.NATIVE_TARGET).
        // The old code wrote `"nativeLibs": []` here — the wrong key
        // (MIT never reads `"nativeLibs"`, so the build server
        // silently ignored it) and always empty. An empty array is
        // still emitted when a component declares nothing: MIT's
        // LoadComponentInfo skips a component whose `"native"` key is
        // absent, and reads an empty array as "no native libs", so
        // emitting the key (empty) matches MIT's expectation either
        // way and keeps the file's shape stable.
        //
        // Manifest vs annotation agreement: permissions, activities,
        // services, receivers, providers, metadata, queries and
        // features can now come from BOTH src/AndroidManifest.xml
        // (the proven path — the merged manifest stays authoritative
        // for the app manifest itself and for the ProGuard keep
        // rules) and the @Uses* annotations. Both paths write into
        // the same build-info keys, and an entry declared in both
        // is emitted ONCE, with the annotation winning:
        // permissions/queries/xmls/libraries/assets dedup by exact
        // string (xmls: the same dir/name with different content
        // fails loudly); activities/services/receivers/providers/
        // metadata dedup by android:name; features dedup by name,
        // preferring required=true. Which source wins for each
        // element is documented in README ("@Uses* annotations").
        val manifestPermissions = (0 until permissions.length())
            .map { permissions.getString(it) }
        val xmls = xmlsStrs(yaml)
        val yamlXmls = (0 until xmls.length()).map { xmls.getString(it) }
        // The manifest's package (for resolving relative class
        // names such as ".Foo" in the manifest's own strings).
        val manifestPackage = doc.documentElement.getAttribute("package") ?: ""
        for (i in 0 until arr.length()) {
            val obj = arr.getJSONObject(i)
            val uses = exts[i].uses
            // The component's own package (for resolving a
            // relative name in an annotation string, if an author
            // ever writes one).
            val componentPackage = exts[i].fqcn.substringBeforeLast(".", "")
            val manifestActivities = appElements["activities"] ?: emptyList()
            val manifestServices = appElements["services"] ?: emptyList()
            val manifestReceivers = appElements["broadcastReceivers"] ?: emptyList()
            val manifestProviders = appElements["contentProviders"] ?: emptyList()
            val manifestMetadata = appElements["metadata"] ?: emptyList()
            obj.put("activities", JSONArray(mrgEls(uses.activities, manifestActivities, componentPackage, manifestPackage)))
            obj.put("services", JSONArray(mrgEls(uses.services, manifestServices, componentPackage, manifestPackage)))
            obj.put("broadcastReceivers", JSONArray(mrgEls(uses.broadcastReceivers, manifestReceivers, componentPackage, manifestPackage)))
            obj.put("contentProviders", JSONArray(mrgEls(uses.contentProviders, manifestProviders, componentPackage, manifestPackage)))
            obj.put("metadata", JSONArray(mrgEls(uses.metadata, manifestMetadata, componentPackage, manifestPackage)))
            obj.put("activityMetadata", JSONArray(uses.activityMetadata))
            obj.put("permissions", JSONArray(mrgStrs(uses.permissions, manifestPermissions)))
            if (uses.permissionConstraints.isNotEmpty()) {
                obj.put("permissionConstraints", pconsJson(uses.permissionConstraints))
            }
            obj.put("queries", JSONArray(mrgQs(uses.queries, jArrStrs(queries))))
            obj.put("features", JSONArray(mrgFeats(uses.features, jArrStrs(features))))
            obj.put("xmls", JSONArray(mrgXmls(yamlXmls, uses.xmls)))
            obj.put("native", JSONArray(exts[i].nativeLibraries))
            obj.put("broadcastReceiver", JSONArray(uses.broadcastReceiver))
            if (uses.conditionals.isNotEmpty()) {
                obj.put("conditionals", condJsonInfo(uses.conditionals))
            }
        }

        val f =
            Paths.get(rawBuildDir.toString(), "files", "component_build_infos.json").toFile().apply {
                this.parentFile.mkdirs()
            }
        f.writeText(sJson(arr))
    }

    // Renders the `xmls:` entries from aixfy.yml the way MIT's
    // ComponentProcessor renders @UsesXmls (ComponentProcessor.java,
    // xmlElementToString): one "dir/name:content" string per file, in
    // listed order. The build server (LoadComponentInfo +
    // XmlConfig.createXmls) splits each string on the first ':',
    // checks the path against its res-path rule, and writes the
    // content to res/<dir>/<name> at app-build time — the content,
    // not just the name, travels inside component_build_infos.json,
    // and no XML file is read out of the .aix.
    //
    // The Go build validates the entries before compiling
    // (commands.ValidateXmls); these checks are the backstop for a
    // direct processor run, and any failure throws with the file
    // named so the build fails loudly instead of emitting a bad
    // build-info file.
    private fun xmlsStrs(yaml: AixfyYaml): JSONArray {
        val out = JSONArray()
        val xmls = yaml.xmls ?: listOf()
        if (xmls.isEmpty()) return out
        val projectDir = Paths.get(projectRoot).toAbsolutePath().normalize()
        val seen = mutableSetOf<String>()
        for (entry in xmls) {
            if (entry.isBlank()) {
                throw IllegalStateException("xmls: entry must not be empty")
            }
            val rel = entry.replace('\\', '/')
            if (Paths.get(rel).isAbsolute || rel.startsWith("/")) {
                throw IllegalStateException(
                    "xml file \"$entry\" must be a path relative to the project directory, not absolute."
                )
            }
            val resolved = projectDir.resolve(rel).normalize()
            if (!resolved.startsWith(projectDir)) {
                throw IllegalStateException("xml file \"$entry\" escapes the project directory.")
            }
            val normalized = projectDir.relativize(resolved).toString().replace('\\', '/')
            if (!seen.add(normalized)) {
                throw IllegalStateException("xml file \"$entry\" is listed more than once in xmls.")
            }
            if (!normalized.endsWith(".xml")) {
                throw IllegalStateException("xml file \"$entry\" must end in .xml.")
            }
            if (!XML_RES_PATH.matches(normalized)) {
                throw IllegalStateException(
                    "xml file \"$entry\" is not a valid Android resource path: the directory must be one of " +
                    "layout, values, drawable, mipmap, xml, color, menu, animator, anim (with an optional " +
                    "qualifier such as values-v21), and the file name must start with a lowercase letter and " +
                    "contain only letters, digits, '-', '+' and '_'."
                )
            }
            val file = resolved.toFile()
            if (!file.isFile) {
                throw IllegalStateException("xml file \"$entry\" does not exist.")
            }
            // Well-formedness, with the same XXE hardening as the
            // manifest parse: a DOCTYPE with external entities must
            // never be expanded here.
            try {
                val factory = DocumentBuilderFactory.newInstance().apply {
                    setFeature("http://apache.org/xml/features/disallow-doctype-decl", true)
                    setFeature("http://xml.org/sax/features/external-general-entities", false)
                    setFeature("http://xml.org/sax/features/external-parameter-entities", false)
                    setFeature("http://apache.org/xml/features/nonvalidating/load-external-dtd", false)
                    isXIncludeAware = false
                    isExpandEntityReferences = false
                }
                factory.newDocumentBuilder().parse(file)
            } catch (e: Exception) {
                throw IllegalStateException("xml file \"$entry\" is not well-formed XML: ${e.message}", e)
            }
            out.put("$normalized:${file.readText(Charsets.UTF_8)}")
        }
        return out
    }
}

private fun jArrStrs(arr: JSONArray): List<String> =
    (0 until arr.length()).map { arr.getString(it) }

// Exact-string merge, annotation first, duplicates dropped.
private fun mrgStrs(annotation: List<String>, manifest: List<String>): List<String> {
    val out = linkedSetOf<String>()
    out.addAll(annotation)
    out.addAll(manifest)
    return out.toList()
}

private val androidNamePattern = Regex("""android:name\s*=\s*"([^"]*)"""")

private fun androidNameOf(s: String): String? =
    androidNamePattern.find(s)?.groupValues?.getOrNull(1)

// Whitespace-insensitive form, for comparing XML strings rendered by two different paths.
private fun normXml(s: String): String = s.filter { !it.isWhitespace() }

// Merge for the manifest-element keys (activities, services,
// broadcastReceivers, contentProviders, metadata): the
// annotation's strings first, then the manifest's strings
// whose android:name no annotation string already claims —
// the annotation wins for the build-info key. A string with
// no android:name (a `<uses-library>` or `<profileable>`
// riding in "activities") dedups by exact, whitespace-
// insensitive content instead.
//
// The android:name is resolved before comparing: a manifest
// author writes ".Foo" or "Foo" and an annotation author
// writes the fully-qualified name, and they are the same
// class — resolving both against their own package (the
// manifest's package for manifest strings, the component's
// package for annotation strings) makes the dedup catch
// that. The winning string keeps its original spelling.
private fun mrgEls(
    annotation: List<String>,
    manifest: List<String>,
    annotationPackage: String,
    manifestPackage: String,
): List<String> {
    fun resolveName(name: String, pkg: String): String = when {
        name.startsWith(".") -> pkg + name
        !name.contains(".") && pkg.isNotEmpty() -> "$pkg.$name"
        else -> name
    }
    fun key(s: String, pkg: String): String {
        val name = androidNameOf(s)
        return if (name != null) "name:${resolveName(name, pkg)}" else "exact:${normXml(s)}"
    }
    val out = mutableListOf<String>()
    val seen = mutableSetOf<String>()
    for (s in annotation) {
        out.add(s)
        seen.add(key(s, annotationPackage))
    }
    for (s in manifest) {
        if (seen.add(key(s, manifestPackage))) out.add(s)
    }
    return out
}

// Merge for "queries": `<package>` entries dedup by package
// name; `<intent>` / `<provider>` entries differ between the
// two renderers only in whitespace (the manifest path writes
// `android:name = "..."` with spaces around `=` and a
// trailing newline; the annotation path writes MIT's exact
// form), so they dedup whitespace-insensitively.
private fun mrgQs(annotation: List<String>, manifest: List<String>): List<String> {
    fun key(s: String): String {
        val trimmed = s.trim()
        return if (trimmed.startsWith("<package")) {
            "package:${androidNameOf(s) ?: normXml(s)}"
        } else {
            "xml:${normXml(s)}"
        }
    }
    val out = mutableListOf<String>()
    val seen = mutableSetOf<String>()
    for (s in annotation) {
        out.add(s)
        seen.add(key(s))
    }
    for (s in manifest) {
        if (seen.add(key(s))) out.add(s)
    }
    return out
}

// Merge for "features": dedup by android:name, the annotation
// winning outright (even when the manifest says
// required=true and the annotation says false — the
// annotation is the author's explicit statement for the
// build-info key). Within the annotation itself MIT's
// prefer-required=true rule already applied in the reader.
private fun mrgFeats(annotation: List<String>, manifest: List<String>): List<String> {
    fun key(s: String): String {
        val name = androidNameOf(s)
        return if (name != null) "name:$name" else "exact:${normXml(s)}"
    }
    val out = mutableListOf<String>()
    val seen = mutableSetOf<String>()
    for (s in annotation) {
        out.add(s)
        seen.add(key(s))
    }
    for (s in manifest) {
        if (seen.add(key(s))) out.add(s)
    }
    return out
}

// Merge for "xmls": the `xmls:` strings from aixfy.yml plus
// the @UsesXmls strings, deduped. The same dir/name with
// DIFFERENT content in the two places fails loudly instead
// of silently picking one — the content is what the build
// server writes into the app's res/, so a silent pick would
// ship the wrong file.
//
// The comparison is whitespace-insensitive at the ends: the
// annotation path trims its strings (MIT's
// updateWithNonEmptyValue trims every build-info string, so
// an @XmlElement's trailing newline never survives MIT's
// processor either), while the yaml path keeps the file's
// bytes exactly — so the same file declared both ways agrees
// after trimming, and the file's exact bytes are the copy
// kept. Only a real content difference fails the build.
private fun mrgXmls(yamlXmls: List<String>, annotationXmls: List<String>): List<String> {
    val out = linkedSetOf<String>()
    val byPath = mutableMapOf<String, String>()
    for (s in yamlXmls + annotationXmls) {
        val path = s.substringBefore(":")
        val previous = byPath[path]
        if (previous != null) {
            if (previous.trim() == s.trim()) continue
            throw IllegalStateException(
                "xml \"$path\" is declared twice with different content (in xmls: in aixfy.yml and/or @UsesXmls). " +
                "Keep one declaration — the build will not guess which content the app should get."
            )
        }
        out.add(s)
        byPath[path] = s
    }
    return out.toList()
}

// Renders the `"permissionConstraints"` object exactly the
// way MIT's ComponentListGenerator does: `maxSdkVersion`
// only when > 0, `usesPermissionFlags` only when non-empty.
// The caller omits the whole key when the map is empty.
private fun pconsJson(
    constraints: Map<String, PCD>,
): JSONObject {
    val json = JSONObject()
    for ((name, c) in constraints) {
        val child = JSONObject()
        if (c.maxSdkVersion > 0) child.put("maxSdkVersion", c.maxSdkVersion)
        if (c.usesPermissionFlags.isNotEmpty()) child.put("usesPermissionFlags", c.usesPermissionFlags)
        json.put(name, child)
    }
    return json
}

private fun condMapJson(
    conditionals: Map<String, CU>,
    pick: (CU) -> List<String>,
): JSONObject {
    // MIT's appendMap iterates one conditional map at a time,
    // so a key's object holds only the blocks that actually
    // have entries for that key — a block with no conditional
    // services does not appear under "services" with an empty
    // array.
    val json = JSONObject()
    for ((block, uses) in conditionals) {
        val list = pick(uses)
        if (list.isNotEmpty()) json.put(block, JSONArray(list))
    }
    return json
}

private fun condConsJson(
    conditionals: Map<String, CU>,
): JSONObject {
    val json = JSONObject()
    for ((block, uses) in conditionals) {
        if (uses.permissionConstraints.isEmpty()) continue
        json.put(block, pconsJson(uses.permissionConstraints))
    }
    return json
}

// The `"conditionals"` object for component_build_infos.json,
// in MIT's ComponentListGenerator shape: all six keys are
// present whenever the component has any conditionals at all
// (even the empty ones — MIT's appendMap/appendMultimap put
// every key unconditionally), with permissionConstraints
// nested per block.
internal fun condJsonInfo(
    conditionals: Map<String, CU>,
): JSONObject {
    val json = JSONObject()
    json.put("permissions", condMapJson(conditionals) { it.permissions })
    json.put("permissionConstraints", condConsJson(conditionals))
    json.put("broadcastReceivers", condMapJson(conditionals) { it.broadcastReceivers })
    json.put("queries", condMapJson(conditionals) { it.queries })
    json.put("services", condMapJson(conditionals) { it.services })
    json.put("contentProviders", condMapJson(conditionals) { it.contentProviders })
    return json
}

// The `"conditionals"` object for components.json, in MIT's
// ComponentDescriptorGenerator shape: only the keys that
// actually have entries, and NO permissionConstraints key at
// all (MIT's descriptor writer never emits it there).
internal fun condJsonComp(
    conditionals: Map<String, CU>,
): JSONObject {
    val json = JSONObject()
    fun putIfNonEmpty(key: String, pick: (CU) -> List<String>) {
        val map = JSONObject()
        for ((block, uses) in conditionals) {
            val list = pick(uses)
            if (list.isNotEmpty()) map.put(block, JSONArray(list))
        }
        if (map.length() > 0) json.put(key, map)
    }
    putIfNonEmpty("permissions") { it.permissions }
    putIfNonEmpty("broadcastReceivers") { it.broadcastReceivers }
    putIfNonEmpty("queries") { it.queries }
    putIfNonEmpty("services") { it.services }
    putIfNonEmpty("contentProviders") { it.contentProviders }
    return json
}

// Recursive function to extract XML elements from DOM node, dropping tools: attributes.
private fun xmlStr(node: Node, parent: String): String {
    if (node.nodeName == "uses-permission" ||
        node.nodeName == "uses-permission-sdk-23" ||
        node.nodeName == "uses-permission-sdk-m"
    ) {
        val permission = node.attributes?.getNamedItem("android:name")?.nodeValue
            ?: throw DOMException(DOMException.NOT_FOUND_ERR, "ERR No android:name attribute found in <${node.nodeName}>")
        return permission
    }

    // The merged manifest writes <android:application> (the manifest
    // merger namespaces the application element), so the parent's node
    // name carries a prefix — compare local names, not qualified
    // names. Without this, every application element stringified to
    // "" and the built app silently lost all its receivers, services
    // and activities (push receivers, AdActivity, ...).
    if (node.nodeType != Node.ELEMENT_NODE || node.parentNode?.nodeName?.substringAfter(":") != parent) {
        return ""
    }

    val element = node as Element
    val tagName = element.tagName
    val attrs = (0 until (element.attributes?.length ?: 0))
        .map { element.attributes.item(it) as Attr }
        .filter { !it.nodeName.contains("tools:") }
        // Attribute values are interpolated raw into "..." here:
        // escape them, or a value containing & < > " breaks the
        // generated XML (and a crafted one could inject markup).
        .joinToString(" ") { "${it.nodeName} = \"${escAttr(it.nodeValue)}\"" }

    val attrPart = if (attrs.isNotEmpty()) " $attrs" else ""

    return if (element.hasChildNodes()) {
        val childrenPart = (0 until element.childNodes.length)
            .joinToString("") { xmlStr(element.childNodes.item(it), element.nodeName.substringAfter(":")) }
        "<$tagName$attrPart >\n$childrenPart</$tagName>\n"
    } else {
        "<$tagName$attrPart />\n"
    }
}

// Escapes a value interpolated into a "..." XML attribute.
private fun escAttr(value: String): String =
    value
        .replace("&", "&amp;")
        .replace("<", "&lt;")
        .replace(">", "&gt;")
        .replace("\"", "&quot;")

// Stringifies all application elements, split by MIT's canonical
// build-info keys. Elements nested inside another element (e.g. a
// <meta-data> inside an <activity>) stringify to "" — their parent
// is not <application> — and are filtered out here, instead of
// landing as "" entries in the build infos.
//
// <profileable> is an <application> child, so it rides in
// "activities" like activity-alias: MIT's build server
// (CreateManifest.java) writes every string in that key verbatim
// inside <application> in the built app's manifest, and MIT has
// no profileable key of its own (no mention anywhere in
// appinventor-sources).
//
// <uses-library> is a <manifest> child, not an <application>
// child, so it is stringified against its real parent below —
// the old "uses-library" to "activities" entry here stringified
// it against "application" and it always came out "" and was
// filtered out. It rides in "activities" too: MIT has no
// uses-library build-info key (LoadComponentInfo reads only the
// keys in ComponentDescriptorConstants), but CreateManifest
// writes the "activities" strings verbatim inside <application>,
// which is exactly where MIT writes its own hardcoded
// <uses-library android:name="org.apache.http.legacy"
// android:required="false" />. A <uses-library> an author wrote
// inside <application> (the way MIT writes its own) is kept as
// well — stringify against either parent.
private fun appElsByTag(doc: Document): Map<String, List<String>> {
    val tagToKey = mapOf(
        "activity" to "activities",
        "activity-alias" to "activities",
        "service" to "services",
        "receiver" to "broadcastReceivers",
        "provider" to "contentProviders",
        "meta-data" to "metadata",
        "profileable" to "activities"
    )
    val out = mutableMapOf<String, MutableList<String>>()
    for ((tag, key) in tagToKey) {
        val elements = doc.getElementsByTagName(tag)
        for (i in 0 until elements.length) {
            val s = xmlStr(elements.item(i), "application")
            if (s.isNotEmpty()) out.getOrPut(key) { mutableListOf() }.add(s)
        }
    }
    val libNodes = doc.getElementsByTagName("uses-library")
    for (i in 0 until libNodes.length) {
        val el = libNodes.item(i)
        val s = xmlStr(el, "manifest")
            .ifEmpty { xmlStr(el, "application") }
        // The merger dedups by android:name, but an author can
        // still declare the same library twice (manifest level
        // and inside <application>); emit it once.
        if (s.isNotEmpty()) {
            val list = out.getOrPut("activities") { mutableListOf() }
            if (!list.contains(s)) list.add(s)
        }
    }
    return out
}

// Stringifies each child of every <queries> element as its own
// entry (a <package>, <intent> or <provider> string), the way MIT
// emits its "queries" build-info key — not the whole <queries>
// block as one string, which the build server would nest inside
// another <queries> element.
private fun qXmlStrs(doc: Document): List<String> {
    val out = mutableListOf<String>()
    val queriesEls = doc.getElementsByTagName("queries")
    for (i in 0 until queriesEls.length) {
        val queriesEl = queriesEls.item(i)
        for (j in 0 until queriesEl.childNodes.length) {
            val child = queriesEl.childNodes.item(j)
            if (child.nodeType == Node.ELEMENT_NODE) {
                val s = xmlStr(child, "queries")
                if (s.isNotEmpty()) out.add(s)
            }
        }
    }
    return out
}
