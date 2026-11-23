package com.riaddeveloper.aixfy.annotationprocessor.uses

// One permission constraint, as MIT renders it into the
// `"permissionConstraints"` object: `maxSdkVersion` only when
// > 0, `usesPermissionFlags` only when non-empty, and the whole
// key omitted when a component has no constraints
// (ComponentListGenerator.appendPermissionConstraints).
data class PCD(
    val name: String,
    val maxSdkVersion: Int = -1,
    val usesPermissionFlags: String = "",
)

// The conditional (per-block) annotations of one block, keyed by
// block name in the `"conditionals"` object. MIT supports
// conditionals ONLY for permissions, broadcast receivers,
// queries, services and content providers
// (ComponentProcessor.processConditionalAnnotations) — never for
// native libraries, libraries, assets, activities, metadata,
// xmls or features — and this implements exactly that set.
data class CU(
    val permissions: List<String> = listOf(),
    val permissionConstraints: Map<String, PCD> = mapOf(),
    val broadcastReceivers: List<String> = listOf(),
    val queries: List<String> = listOf(),
    val services: List<String> = listOf(),
    val contentProviders: List<String> = listOf(),
)

// Everything one component declares through MIT's @Uses*
// annotations, read off the component class (and its
// superclasses, the way MIT's ComponentProcessor copies a
// parent component's sets into the child).
data class UInf(
    val permissions: List<String> = listOf(),
    val permissionConstraints: Map<String, PCD> = mapOf(),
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
    // Legacy singular key, from the deprecated @SimpleBroadcastReceiver.
    val broadcastReceiver: List<String> = listOf(),
    // Block name -> conditional annotations on that block's method(s).
    val conditionals: Map<String, CU> = mapOf(),
)
