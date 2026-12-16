package com.riaddeveloper.aixfy.annotationprocessor.emit

import com.riaddeveloper.aixfy.annotationprocessor.util.aixfyBuildRawDir
import com.riaddeveloper.aixfy.annotationprocessor.util.aixfyEnv

import com.riaddeveloper.aixfy.annotationprocessor.model.Ext
import org.commonmark.ext.autolink.AutolinkExtension
import org.commonmark.ext.task.list.items.TaskListItemsExtension
import org.commonmark.parser.Parser
import org.commonmark.renderer.html.HtmlRenderer
import shaded.org.json.JSONArray
import shaded.org.json.JSONException
import shaded.org.json.JSONObject
import java.io.IOException
import java.nio.file.Paths
import java.util.regex.Pattern
import kotlin.io.path.createDirectories
import kotlin.io.path.exists

// Assets from both sources, deduped: the `assets:` list from
// aixfy.yml first, then the @UsesAssets file names. Both name
// files under the project's `assets/` directory.
internal fun mrgAssets(ya: List<String>, an: List<String>): List<String> {
    val out = linkedSetOf<String>()
    ya.map { it.trim() }.filter { it.isNotEmpty() }.forEach { out.add(it) }
    an.forEach { out.add(it) }
    return out.toList()
}

// The annotation's own default is 14 (the bundled
// DesignerComponent's androidMinSdk default), so "not set"
// arrives here as 14 — the threshold must be above 14, or the
// default shadows the project's min_sdk from aixfy.yml.
internal fun finSdk(annSdk: Int, yamlSdk: Int): Int {
    if (annSdk > 14) return annSdk
    // --minSdk overrides the yml for one build; the Go build
    // passes it as AIXFY_MIN_SDK_OVERRIDE (empty = absent).
    val override = aixfyEnv("AIXFY_MIN_SDK_OVERRIDE")?.toIntOrNull()
    return (override ?: yamlSdk).coerceAtLeast(7)
}

internal class DocsGen(
    private val exts: List<Ext>,
) {
    // Fail with a clear message when the build did not set the env
    // var, instead of a NullPointerException from Paths.get(null, ...)
    // at class-init time.
    private val projectRoot = aixfyEnv("AIXFY_PROJECT_ROOT")
        ?: throw IllegalStateException(
            "AIXFY_PROJECT_ROOT environment variable is not set; the build must set it to the " +
            "extension project directory before running the annotation processor."
        )
    private val rawBuildDir = aixfyBuildRawDir(projectRoot).apply {
        if (!this.exists()) this.createDirectories()
    }

    // Generates the components.json file.
    @Throws(IOException::class, JSONException::class)
    fun gen() {
        val yaml = loadYaml(projectRoot)
        val arr = JSONArray()

        for (ext in exts) {
            val o = JSONObject()
            // A bare key in aixfy.yml decodes to null (see
            // AixfyYaml): null means the field's old default here.
            val authors = yaml.authors ?: listOf()
            val authorStr = if (authors.isNotEmpty()) authors.joinToString(", ") else (yaml.author ?: "")

            o
                .put("external", "true")
                .put("categoryString", ext.categoryString)
                .put("showOnPalette", ext.showOnPalette.toString())
                .put("nonVisible", ext.nonVisible.toString())
                .put("author", authorStr)

            val finalMinSdk = finSdk(ext.androidMinSdk, yaml.minSdk ?: 7)

            o
                .put("name", ext.name)
                .put("helpString", mdToHtml(ext.helpDescription))
                .put("type", ext.fqcn)
                .put("helpUrl", cleanHelpUrl(ext.helpUrl.ifBlank { yaml.homepage ?: "" }))
                .put("licenseName", ext.licenseName.ifBlank { yaml.license ?: "" })
                .put("versionName", ext.versionName.ifBlank { yaml.version ?: "" })
                .put("version", ext.version.toString())
                .put("androidMinSdk", finalMinSdk.toString())
                // MIT emits these keys in components.json: the
                // extension's assets from the project config, plus
                // any @UsesAssets file names (merged, deduped — the
                // same merge the build-info writer does), and the
                // per-block conditionals as a JSON *object* when
                // the component has any (MIT's
                // ComponentDescriptorGenerator omits the key when
                // empty, and never includes permissionConstraints
                // here — the old code wrote an empty array, which
                // is not MIT's shape at all).
                .put("assets", mrgAssets(yaml.assets ?: listOf(), ext.uses.assets))
                .put("provider", JSONArray())
                .put("providermodel", JSONArray())
            if (ext.uses.conditionals.isNotEmpty()) {
                o.put("conditionals", condJsonComp(ext.uses.conditionals))
            }

            val urlPattern = Pattern.compile(
                """https?://(www\.)?[-a-zA-Z0-9@:%._+~#=]{1,256}\.[a-zA-Z0-9()]{1,6}\b([-a-zA-Z0-9()!@:%_+.~#?&//=]*)"""
            )
            val icon = ext.icon
            if (icon.isBlank()) {
                // No icon configured: leave iconName out entirely. Copying
                // assets/ itself (the old behaviour for iconName = "")
                // produced a broken aiwebres/ entry.
            } else if (urlPattern.matcher(icon).find()) {
                o.put("iconName", icon)
            } else {
                // The icon name comes from the annotation, so validate
                // it before it is used as a path: an absolute icon, or
                // one whose normalized form escapes assets/ (or its
                // aiwebres/ copy destination), would read/write outside
                // the project (e.g. icon = "../../x").
                val iconPath = Paths.get(icon)
                if (iconPath.isAbsolute) {
                    throw IllegalStateException(
                        "Icon path \"$icon\" must be relative to the project's assets/ directory, not absolute."
                    )
                }
                val assetsRoot = Paths.get(projectRoot, "assets").toAbsolutePath().normalize()
                val origIcon = assetsRoot.resolve(icon).normalize().toFile()
                if (!origIcon.toPath().startsWith(assetsRoot)) {
                    throw IllegalStateException(
                        "Icon path \"$icon\" escapes the project's assets/ directory."
                    )
                }
                val aiwebresRoot = Paths.get(rawBuildDir.toString(), "aiwebres").toAbsolutePath().normalize()
                val destIcon = aiwebresRoot.resolve(icon).normalize().toFile()
                if (!destIcon.toPath().startsWith(aiwebresRoot)) {
                    throw IllegalStateException(
                        "Icon path \"$icon\" escapes the aiwebres/ output directory."
                    )
                }
                destIcon.apply {
                    if (this.exists()) this.delete()
                    // copyTo creates no parent directories: an icon
                    // in a subdirectory (icons/x.png) used to fail
                    // the build with FileNotFoundException because
                    // aiwebres/icons/ was never created.
                    parentFile.mkdirs()
                    origIcon.copyTo(this)
                }
                o.put("iconName", "aiwebres/$icon")
            }

            // Reproducible builds: dateBuilt must not be "now", or two
            // builds of the same sources produce different .aix files.
            // SOURCE_DATE_EPOCH (seconds since epoch) wins when set;
            // otherwise a fixed date is used.
            val time = aixfyEnv("SOURCE_DATE_EPOCH")?.toLongOrNull()?.let {
                java.time.Instant.ofEpochSecond(it).atOffset(java.time.ZoneOffset.UTC)
                    .format(java.time.format.DateTimeFormatter.ofPattern("yyyy-MM-dd'T'HH:mm:ssXX"))
            } ?: "1980-01-01T00:00:00+0000"
            o.put("dateBuilt", time)

            // Apply @DesignerProperty flags (alwaysSend / defaultValue) to
            // the matching @SimpleProperty blocks BEFORE serialising
            // blockProperties: DesignerProperty.asJsonObject() is evaluated
            // later (in the "properties" put below), which used to mean the
            // flags were set only after the block JSON was already built.
            ext.designerProperties.forEach { it.applyToProperty() }

            // Put all blocks' descriptions
            o
                .put("events", ext.events.map { it.asJsonObject() })
                .put("methods", ext.functions.map { it.asJsonObject() })
                .put("blockProperties", ext.properties.map { it.asJsonObject() })
                .put("properties", ext.designerProperties.map { it.asJsonObject() })

            arr.put(o)
        }

        val f = Paths.get(rawBuildDir.toString(), "components.json").toFile()
        f.writeText(sJson(arr))
    }
}

private fun mdToHtml(markdown: String): String {
    val el = listOf(
        AutolinkExtension.create(),
        TaskListItemsExtension.create()
    )

    val parser = Parser.Builder().extensions(el).build()
    val renderer = HtmlRenderer.builder()
        .extensions(el)
        .softbreak("<br>")
        .build()

    return renderer.render(parser.parse(markdown))
}

// MIT blanks any help URL that is not http:/https: (a javascript:
// URL here would run in the Designer's help pane).
// ComponentProcessor.java: `if (!helpUrl.startsWith("http:") &&
// !helpUrl.startsWith("https:")) helpUrl = "";`
private fun cleanHelpUrl(url: String): String =
    if (url.startsWith("http:") || url.startsWith("https:")) url else ""

// ─── shared serializer (components.json + build infos) ───────────────
// The two JSON writers share this one unit — a second copy would let
// the two files' byte layouts drift. Custom renderer: 2-space indent,
// JSONObject.quote string escaping, keys sorted by a preferred order
// then alphabetically. Preferred order: name, type, version,
// versionName, androidMinSdk, helpUrl, licenseName, helpString,
// iconName, showOnPalette, nonVisible, external, author, dateBuilt,
// categoryString, properties, blockProperties, events, methods. All
// other keys alphabetical. Nested objects use the same sort. Arrays
// keep insertion order. Empty object → {}; empty array → [].
// Any change here changes .aix bytes (Go's marshalMetadataJSON
// deliberately mimics this layout, including NOT escaping <, >,
// &).
internal fun sJson(value: Any?, indent: String = ""): String {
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
            val sortedKeys = sKeys(keys)

            for (i in sortedKeys.indices) {
                val key = sortedKeys[i]
                sb.append(nextIndent).append(JSONObject.quote(key)).append(": ")
                sb.append(sJson(value.get(key), nextIndent))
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
                sb.append(nextIndent).append(sJson(value.get(i), nextIndent))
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

private fun sKeys(keys: List<String>): List<String> {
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
