package com.riaddeveloper.aixfy.annotationprocessor.model

import com.riaddeveloper.aixfy.annotationprocessor.UsesInfo
import com.riaddeveloper.aixfy.annotationprocessor.block.DesignerProperty
import com.riaddeveloper.aixfy.annotationprocessor.block.Event
import com.riaddeveloper.aixfy.annotationprocessor.block.Function
import com.riaddeveloper.aixfy.annotationprocessor.block.Property
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

// ─── Extension descriptor ───────────────────────────────────────────────────

data class Extension(
    val name: String,
    val description: String,
    val icon: String,
    val fqcn: String,
    val version: Int,
    val versionName: String,
    val showOnPalette: Boolean,
    val nonVisible: Boolean,
    val helpUrl: String,
    val licenseName: String,
    val androidMinSdk: Int,
    val events: List<Event>,
    val functions: List<Function>,
    val properties: List<Property>,
    val designerProperties: List<DesignerProperty>,
    /**
     * Native libraries declared by @UsesNativeLibraries on this
     * component (and its superclasses, the way MIT's
     * ComponentProcessor copies a parent's sets): each entry is a
     * `.so` file name plus MIT's ABI suffix (`-v7a` / `-v8a` /
     * `-x8a`, unsuffixed for `libraries()`), exactly the strings
     * MIT's build server reads from the `"native"` array of
     * component_build_infos.json. Empty when the component declares
     * none — the key is still emitted, as an empty array.
     */
    val nativeLibraries: List<String> = listOf(),
    /**
     * Everything this component declares through MIT's @Uses*
     * annotations (permissions, libraries, assets, activities,
     * metadata, receivers, queries, services, providers, xmls,
     * features, legacy broadcast receiver, per-block
     * conditionals), read via annotation mirrors by
     * UsesAnnotationReader. Empty when the component declares
     * none — the manifest-derived values in MetadataGenerator
     * are merged with these, annotation winning on a clash.
     */
    val uses: UsesInfo = UsesInfo(),
    /**
     * Help string for components.json: MIT uses
     * designerHelpDescription when non-empty, else description
     * (ComponentProcessor.java). Resolved in AixfyProcessor.
     */
    val helpDescription: String = description,
    /**
     * Category string for components.json: MIT uses
     * category().toString() (e.g. "EXTENSION"), never a hardcoded
     * value. Resolved in AixfyProcessor.
     */
    val categoryString: String = "EXTENSION",
)

// ─── aixfy.yml / aixfy.yaml schema ──────────────────────────────────────────

@Serializable
data class AixfyYaml(
    val version: String = "",
    val license: String = "",
    val homepage: String = "",
    val desugar: Boolean = false,
    val proguard: Boolean = false,
    val assets: List<String> = listOf(),
    val authors: List<String> = listOf(),
    @SerialName("dependencies") val runtimeDeps: List<String> = listOf(),
    @SerialName("comptime_dependencies") val compileDeps: List<String> = listOf(),
    @SerialName("min_sdk") val minSdk: Int = 7,

    // Extended fast.yml fields
    val author: String = "",
    @SerialName("compile_sdk") val compileSdkField: Int = 35,
    val syntax: Boolean = false,
    @SerialName("desugar_dex") val desugarDex: Boolean = false,
    @SerialName("R8") val r8: Boolean = false,
    @SerialName("proguard_version") val proguardVersion: String = "",
    @SerialName("collect_rules") val collectRules: Boolean = false,
    val resolver: String = "",
    val repositories: List<String> = listOf(),
    @SerialName("compile_time") val compileTime: List<String> = listOf(),
    val excludes: List<String> = listOf(),
    val xmls: List<String> = listOf(),
    val aars: List<String> = listOf(),
    val manifests: List<String> = listOf(),
    @SerialName("gen_docs") val genDocs: Boolean = false,
    @SerialName("shadow_blocks") val shadowBlocks: Boolean = false,
    @SerialName("auto_version") val autoVersion: Boolean = false,
    val deannonate: Boolean = false,
    @SerialName("filter_mit_classes") val filterMitClasses: Boolean = false,
)
