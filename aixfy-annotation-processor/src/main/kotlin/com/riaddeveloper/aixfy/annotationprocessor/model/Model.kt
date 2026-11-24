package com.riaddeveloper.aixfy.annotationprocessor.model

import com.riaddeveloper.aixfy.annotationprocessor.block.DPr
import com.riaddeveloper.aixfy.annotationprocessor.block.Evt
import com.riaddeveloper.aixfy.annotationprocessor.block.Fnc
import com.riaddeveloper.aixfy.annotationprocessor.block.Prp
import com.riaddeveloper.aixfy.annotationprocessor.uses.UInf
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

// ─── Extension descriptor ───────────────────────────────────────────────────
// Constructor parameter order is part of the contract: the processor
// builds this positionally, so reordering here without updating the
// call site breaks the build.

data class Ext(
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
    val events: List<Evt>,
    val functions: List<Fnc>,
    val properties: List<Prp>,
    val designerProperties: List<DPr>,
    // Native libraries declared by @UsesNativeLibraries on this
    // component (and its superclasses, the way MIT's
    // ComponentProcessor copies a parent's sets): each entry is a
    // `.so` file name plus MIT's ABI suffix (`-v7a` / `-v8a` /
    // `-x8a`, unsuffixed for `libraries()`), exactly the strings
    // MIT's build server reads from the `"native"` array of
    // component_build_infos.json. Empty when the component declares
    // none — the key is still emitted, as an empty array.
    val nativeLibraries: List<String> = listOf(),
    // Everything this component declares through MIT's @Uses*
    // annotations (permissions, libraries, assets, activities,
    // metadata, receivers, queries, services, providers, xmls,
    // features, legacy broadcast receiver, per-block
    // conditionals), read via annotation mirrors by the uses
    // reader. Empty when the component declares none — the
    // manifest-derived values in the emitter are merged with
    // these, annotation winning on a clash.
    val uses: UInf = UInf(),
    // Help string for components.json: MIT uses
    // designerHelpDescription when non-empty, else description
    // (ComponentProcessor.java). Resolved in the processor.
    val helpDescription: String = description,
    // Category string for components.json: MIT uses
    // category().toString() (e.g. "EXTENSION"), never a hardcoded
    // value. Resolved in the processor.
    val categoryString: String = "EXTENSION",
)

// ─── aixfy.yml / aixfy.yaml schema ──────────────────────────────────────────
// Parsed with kaml strictMode=false (unknown keys tolerated — do NOT
// switch to strict; Go is strict and rejects unknown keys separately).
// Only authors/author/minSdk/assets/xmls/homepage/license/version are
// read by the processor; the rest are parsed and ignored. (Note the
// stale compile_sdk default 35: the tool defaults to 36 elsewhere and
// an explicit compile_sdk: 35 now fails loudly in Go — the processor
// never reads this field, so it stays as-is.)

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
    val author: String = "",
    @SerialName("compile_sdk") val compileSdkField: Int = 36,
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
