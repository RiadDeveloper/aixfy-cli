package com.riaddeveloper.aixfy.annotationprocessor

import com.charleskorn.kaml.Yaml
import com.riaddeveloper.aixfy.annotationprocessor.model.Extension
import com.riaddeveloper.aixfy.annotationprocessor.model.AixfyYaml
import org.commonmark.ext.autolink.AutolinkExtension
import org.commonmark.ext.task.list.items.TaskListItemsExtension
import org.commonmark.parser.Parser
import org.commonmark.renderer.html.HtmlRenderer
import org.w3c.dom.*
import org.xml.sax.SAXException
import shaded.org.json.JSONArray
import shaded.org.json.JSONException
import shaded.org.json.JSONObject
import java.io.FileInputStream
import java.io.IOException
import java.nio.file.Paths
import java.util.regex.Pattern
import javax.xml.parsers.DocumentBuilderFactory
import javax.xml.parsers.ParserConfigurationException
import kotlin.io.path.createDirectories
import kotlin.io.path.exists

class MetadataGenerator(
    private val extensions: List<Extension>,
) {
    private val projectRoot = System.getenv("AIXFY_PROJECT_ROOT")
    private val aixfyVersion = System.getenv("AIXFY_VERSION") ?: "1.0.0"
    private val builtWithStr = System.getenv("AIXFY_BUILT_WITH") ?: "AIXFY CLI"
    private val rawBuildDir = Paths.get(projectRoot, ".AIXFY", "build", "raw").apply {
        if (!this.exists()) this.createDirectories()
    }

    /**
     * Generates the components.json file.
     */
    @Throws(IOException::class, JSONException::class)
    fun generateComponentsJson() {
        val yaml = metadataFile()
        val componentsJsonArray = JSONArray()

        for (ext in extensions) {
            val extJsonObj = JSONObject()
            val authorStr = if (yaml.authors.isNotEmpty()) yaml.authors.joinToString(", ") else yaml.author

            extJsonObj
                .put("external", "true")
                .put("categoryString", "EXTENSION")
                .put("showOnPalette", ext.showOnPalette.toString())
                .put("nonVisible", ext.nonVisible.toString())
                .put("author", authorStr)

            // The annotation's own default is 14 (the bundled
            // DesignerComponent's androidMinSdk default), so "not set"
            // arrives here as 14 — the threshold must be above 14, or the
            // default shadows the project's min_sdk from aixfy.yml.
            val finalMinSdk = if (ext.androidMinSdk > 14) ext.androidMinSdk else yaml.minSdk.coerceAtLeast(7)

            extJsonObj
                .put("name", ext.name)
                .put("helpString", parseMdString(ext.description))
                .put("type", ext.fqcn)
                .put("helpUrl", ext.helpUrl.ifBlank { yaml.homepage })
                .put("licenseName", ext.licenseName.ifBlank { yaml.license })
                .put("versionName", ext.versionName.ifBlank { yaml.version })
                .put("version", ext.version.toString())
                .put("androidMinSdk", finalMinSdk.toString())

            val urlPattern = Pattern.compile(
                """https?://(www\.)?[-a-zA-Z0-9@:%._+~#=]{1,256}\.[a-zA-Z0-9()]{1,6}\b([-a-zA-Z0-9()!@:%_+.~#?&//=]*)"""
            )
            val icon = ext.icon
            if (icon.isBlank()) {
                // No icon configured: leave iconName out entirely. Copying
                // assets/ itself (the old behaviour for iconName = "")
                // produced a broken aiwebres/ entry.
            } else if (urlPattern.matcher(icon).find()) {
                extJsonObj.put("iconName", icon)
            } else {
                val origIcon = Paths.get(projectRoot, "assets", icon).toFile()
                Paths.get(rawBuildDir.toString(), "aiwebres", icon).toFile().apply {
                    if (this.exists()) this.delete()
                    origIcon.copyTo(this)
                }
                extJsonObj.put("iconName", "aiwebres/$icon")
            }

            // Reproducible builds: dateBuilt must not be "now", or two
            // builds of the same sources produce different .aix files.
            // SOURCE_DATE_EPOCH (seconds since epoch) wins when set;
            // otherwise a fixed date is used.
            val time = System.getenv("SOURCE_DATE_EPOCH")?.toLongOrNull()?.let {
                java.time.Instant.ofEpochSecond(it).atOffset(java.time.ZoneOffset.UTC)
                    .format(java.time.format.DateTimeFormatter.ofPattern("yyyy-MM-dd'T'HH:mm:ssXX"))
            } ?: "1980-01-01T00:00:00+0000"
            extJsonObj.put("dateBuilt", time)

            // Apply @DesignerProperty flags (alwaysSend / defaultValue) to
            // the matching @SimpleProperty blocks BEFORE serialising
            // blockProperties: DesignerProperty.asJsonObject() is evaluated
            // later (in the "properties" put below), which used to mean the
            // flags were set only after the block JSON was already built.
            ext.designerProperties.forEach { it.applyToProperty() }

            // Put all blocks' descriptions
            extJsonObj
                .put("events", ext.events.map { it.asJsonObject() })
                .put("methods", ext.functions.map { it.asJsonObject() })
                .put("blockProperties", ext.properties.map { it.asJsonObject() })
                .put("properties", ext.designerProperties.map { it.asJsonObject() })

            componentsJsonArray.put(extJsonObj)
        }

        val componentsJsonFile = Paths.get(rawBuildDir.toString(), "components.json").toFile()
        componentsJsonFile.writeText(serializeJson(componentsJsonArray))
    }

    /**
     * Generate component_build_infos.json file.
     */
    @Throws(IOException::class, ParserConfigurationException::class, SAXException::class)
    fun generateBuildInfoJson() {
        val yaml = metadataFile()
        val buildInfoJsonArray = JSONArray()
        val authorStr = if (yaml.authors.isNotEmpty()) yaml.authors.joinToString(", ") else yaml.author

        for (ext in extensions) {
            // Same threshold as above: the annotation default is 14, so
            // only a value above 14 counts as explicitly set.
            val finalMinSdk = if (ext.androidMinSdk > 14) ext.androidMinSdk else yaml.minSdk.coerceAtLeast(7)
            val extJsonObj = JSONObject()
                .put("type", ext.fqcn)
                .put("androidMinSdk", listOf(finalMinSdk.toString()))
                .put("author", authorStr)

            // Put assets
            val assets = yaml.assets.map { it.trim() }
            extJsonObj.put("assets", assets)

            buildInfoJsonArray.put(extJsonObj)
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
        if (buildInfoJsonArray.length() == 0) {
            val buildInfoJsonFile =
                Paths.get(rawBuildDir.toString(), "files", "component_build_infos.json").toFile().apply {
                    this.parentFile.mkdirs()
                }
            buildInfoJsonFile.writeText(serializeJson(buildInfoJsonArray))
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

        // Put application elements
        val appElements = applicationElementsXmlString(doc)
        // Put permissions
        val nodes = doc.getElementsByTagName("uses-permission")
        val permissions = JSONArray()
        if (nodes.length != 0) {
            for (i in 0 until nodes.length) {
                permissions.put(generateXmlString(nodes.item(i), "manifest"))
            }
        }

        // Activities and permissions belong to the extension as a whole, so
        // every component carries them: with two components, writing them
        // only to the first meant an app using only the second component
        // silently lost its activities/permissions.
        for (i in 0 until buildInfoJsonArray.length()) {
            buildInfoJsonArray.getJSONObject(i).put("activities", appElements)
            buildInfoJsonArray.getJSONObject(i).put("permissions", permissions)
        }

        val buildInfoJsonFile =
            Paths.get(rawBuildDir.toString(), "files", "component_build_infos.json").toFile().apply {
                this.parentFile.mkdirs()
            }
        buildInfoJsonFile.writeText(serializeJson(buildInfoJsonArray))
    }

    private fun metadataFile(): AixfyYaml {
        val projectPath = Paths.get(projectRoot)
        // Go accepts AIXFY.yml / AIXFY.yaml too, so the processor must look
        // for those as well, or a project using the uppercase name fails here.
        val configFile = listOf("aixfy.yml", "aixfy.yaml", "AIXFY.yml", "AIXFY.yaml")
            .map { projectPath.resolve(it).toFile() }
            .firstOrNull { it.exists() }
            ?: projectPath.resolve("aixfy.yml").toFile()

        val yamlParser = Yaml(configuration = Yaml.default.configuration.copy(strictMode = false))
        return FileInputStream(configFile).use { stream ->
            yamlParser.decodeFromStream(AixfyYaml.serializer(), stream)
        }
    }

    private fun parseMdString(markdown: String): String {
        val extensionList = listOf(
            AutolinkExtension.create(),
            TaskListItemsExtension.create()
        )

        val parser = Parser.Builder().extensions(extensionList).build()
        val renderer = HtmlRenderer.builder()
            .extensions(extensionList)
            .softbreak("<br>")
            .build()

        return renderer.render(parser.parse(markdown))
    }

    /**
     * Recursive function to extract XML elements from DOM node, dropping tools: attributes.
     */
    private fun generateXmlString(node: Node, parent: String): String {
        if (node.nodeName == "uses-permission") {
            val permission = node.attributes?.getNamedItem("android:name")?.nodeValue
                ?: throw DOMException(DOMException.NOT_FOUND_ERR, "ERR No android:name attribute found in <uses-permission>")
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
            .joinToString(" ") { "${it.nodeName} = \"${it.nodeValue}\"" }

        val attrPart = if (attrs.isNotEmpty()) " $attrs" else ""
        
        return if (element.hasChildNodes()) {
            val childrenPart = (0 until element.childNodes.length)
                .joinToString("") { generateXmlString(element.childNodes.item(it), element.nodeName) }
            "<$tagName$attrPart >\n$childrenPart</$tagName>\n"
        } else {
            "<$tagName$attrPart />\n"
        }
    }

    /**
     * Stringifies all application elements (activities, services, providers, receivers, etc.).
     */
    private fun applicationElementsXmlString(doc: Document): List<String> {
        val validTags = listOf("activity", "activity-alias", "meta-data", "provider", "service", "receiver", "uses-library")
        return validTags.flatMap { tag ->
            val elements = doc.getElementsByTagName(tag)
            (0 until elements.length).map { generateXmlString(elements.item(it), "application") }
        }
    }

    private fun serializeJson(value: Any?, indent: String = ""): String {
        val nextIndent = indent + "  "
        return when (value) {
            null -> "null"
            is String -> JSONObject.quote(value)
            is Number -> value.toString()
            is Boolean -> value.toString()
            is JSONObject -> {
                if (value.length() == 0) return "{}"
                val sb = java.lang.StringBuilder()
                sb.append("{\n")
                
                val keys = value.keys().asSequence().toList()
                val sortedKeys = sortKeys(keys)
                
                for (i in sortedKeys.indices) {
                    val key = sortedKeys[i]
                    sb.append(nextIndent).append(JSONObject.quote(key)).append(": ")
                    sb.append(serializeJson(value.get(key), nextIndent))
                    if (i < sortedKeys.size - 1) {
                        sb.append(",")
                    }
                    sb.append("\n")
                }
                sb.append(indent).append("}")
                sb.toString()
            }
            is JSONArray -> {
                if (value.length() == 0) return "[]"
                val sb = java.lang.StringBuilder()
                sb.append("[\n")
                for (i in 0 until value.length()) {
                    sb.append(nextIndent).append(serializeJson(value.get(i), nextIndent))
                    if (i < value.length() - 1) {
                        sb.append(",")
                    }
                    sb.append("\n")
                }
                sb.append(indent).append("]")
                sb.toString()
            }
            else -> value.toString()
        }
    }

    private fun sortKeys(keys: List<String>): List<String> {
        val preferredOrder = listOf(
            "name",
            "type",
            "version",
            "versionName",
            "androidMinSdk",
            "helpUrl",
            "licenseName",
            "helpString",
            "iconName",
            "showOnPalette",
            "nonVisible",
            "external",
            "author",
            "dateBuilt",
            "categoryString",
            "properties",
            "blockProperties",
            "events",
            "methods"
        )
        return keys.sortedWith { key1, key2 ->
            val index1 = preferredOrder.indexOf(key1)
            val index2 = preferredOrder.indexOf(key2)
            if (index1 != -1 && index2 != -1) {
                index1.compareTo(index2)
            } else if (index1 != -1) {
                -1
            } else if (index2 != -1) {
                1
            } else {
                key1.compareTo(key2)
            }
        }
    }
}
