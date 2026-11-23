package com.riaddeveloper.aixfy.annotationprocessor.uses

import javax.lang.model.element.Element
import javax.lang.model.element.TypeElement

// Reads every class-level @Uses* annotation off [e] and its
// superclasses, the way MIT's ComponentProcessor does it: the
// parent's sets are copied in first, then the class's own
// declarations are added (so on a name clash the child's own
// declaration wins for the deduped maps).
//
// Divergences from MIT, deliberate and documented:
// - Features: MIT dedups by name only within one
//   @UsesFeatures annotation (a parent and a child declaring
//   the same feature with different `required` values both
//   land in the set, as different strings). This dedups by
//   name across the whole chain, preferring `required=true`,
//   so the build info never carries two `<uses-feature>`
//   entries for one feature.
// - @SimpleBroadcastReceiver with a blank className is a
//   no-op here; MIT would emit the garbage string ",".
// - `value()` entries (permissions, libraries) are skipped
//   when empty; MIT adds them verbatim, empty strings
//   included, and the build server drops empties again.
fun URd.classUses(e: TypeElement): UInf {
    // Chain from the component up to (not including) Object,
    // then read parent-first so the child's own declarations
    // win the deduped maps.
    val chain = chainOf(e).reversed()

    val perms = linkedSetOf<String>()
    val pcons = linkedMapOf<String, PCD>()
    val libs = linkedSetOf<String>()
    val assets = linkedSetOf<String>()
    val acts = linkedSetOf<String>()
    val mds = linkedSetOf<String>()
    val amd = linkedSetOf<String>()
    val rcvs = linkedSetOf<String>()
    val qs = linkedSetOf<String>()
    val svcs = linkedSetOf<String>()
    val cps = linkedSetOf<String>()
    val xmls = linkedSetOf<String>()
    // Feature name -> rendered string, preferring required=true.
    val feats = linkedMapOf<String, Pair<Boolean, String>>()
    val brc = linkedSetOf<String>()

    for (t in chain) {
        t.mir("${URd.AP}.UsesPermissions")?.let { m ->
            val vs = m.vwd()
            sMem(vs, "permissionNames").split(",")
                .forEach { addNE(perms, it) }
            sListMem(vs, "value")
                .forEach { addNE(perms, it) }
            for (c in mListMem(vs, "constraints")) {
                val cv = c.vwd()
                val nm = sMem(cv, "name")
                if (nm.isEmpty()) continue
                perms.add(nm)
                pcons[nm] = PCD(
                    name = nm,
                    maxSdkVersion = iMem(cv, "maxSdkVersion"),
                    usesPermissionFlags = sMem(cv, "usesPermissionFlags"),
                )
            }
        }
        t.mir("${URd.AP}.UsesLibraries")?.let { m ->
            val vs = m.vwd()
            sMem(vs, "libraries").split(",")
                .forEach { addNE(libs, it) }
            sListMem(vs, "value")
                .forEach { addNE(libs, it) }
        }
        t.mir("${URd.AP}.UsesAssets")?.let { m ->
            val vs = m.vwd()
            sMem(vs, "fileNames").split(",")
                .forEach { addNE(assets, it) }
        }
        t.mir("${URd.AP}.UsesActivities")?.let { m ->
            val vs = m.vwd()
            mListMem(vs, "activities")
                .forEach { addNE(acts, actElToString(it)) }
        }
        t.mir("${URd.AP}.UsesApplicationMetadata")?.let { m ->
            val vs = m.vwd()
            mListMem(vs, "metaDataElements")
                .forEach { addNE(mds, mdToString(it)) }
        }
        t.mir("${URd.AP}.UsesActivityMetadata")?.let { m ->
            val vs = m.vwd()
            mListMem(vs, "metaDataElements")
                .forEach { addNE(amd, mdToString(it)) }
        }
        t.mir("${URd.AP}.UsesBroadcastReceivers")?.let { m ->
            val vs = m.vwd()
            mListMem(vs, "receivers")
                .forEach { addNE(rcvs, rcvElToString(it)) }
        }
        t.mir("${URd.AP}.UsesQueries")?.let { m ->
            val vs = m.vwd()
            for (pn in sListMem(vs, "packageNames")) {
                if (pn.isNotEmpty()) {
                    qs.add("<package android:name=\"$pn\" />")
                }
            }
            mListMem(vs, "intents")
                .forEach { addNE(qs, ifToIntentString(it)) }
            mListMem(vs, "providers")
                .forEach { addNE(qs, prvElToString(it)) }
        }
        t.mir("${URd.AP}.UsesServices")?.let { m ->
            val vs = m.vwd()
            mListMem(vs, "services")
                .forEach { addNE(svcs, svcElToString(it)) }
        }
        t.mir("${URd.AP}.UsesContentProviders")?.let { m ->
            val vs = m.vwd()
            mListMem(vs, "providers")
                .forEach { addNE(cps, prvElToString(it)) }
        }
        t.mir("${URd.AP}.UsesXmls")?.let { m ->
            val vs = m.vwd()
            mListMem(vs, "xmls")
                .forEach { addNE(xmls, xmlToString(it)) }
        }
        t.mir("${URd.AP}.UsesFeatures")?.let { m ->
            val vs = m.vwd()
            for (f in mListMem(vs, "features")) {
                val fv = f.vwd()
                val nm = sMem(fv, "name")
                if (nm.isEmpty()) continue
                val req = bMem(fv, "required")
                val prev = feats[nm]
                if (prev == null || (req && !prev.first)) {
                    // MIT's updateWithNonEmptyValue trims every
                    // build-info string, including the feature
                    // strings (which start with two spaces and
                    // end with a newline as rendered).
                    feats[nm] = req to featToString(f).trim()
                }
            }
        }
        t.mir("${URd.AP}.SimpleBroadcastReceiver")?.let { m ->
            val vs = m.vwd()
            // MIT takes only the first class name (break after
            // the first iteration) and appends every action,
            // comma-separated.
            val cn = sMem(vs, "className")
                .split(",").firstOrNull()?.trim() ?: ""
            if (cn.isNotEmpty()) {
                val sb = StringBuilder(cn)
                for (a in sMem(vs, "actions").split(",")) {
                    sb.append(",").append(a.trim())
                }
                brc.add(sb.toString())
            }
        }
    }

    return UInf(
        permissions = perms.toList(),
        permissionConstraints = pcons,
        libraries = libs.toList(),
        assets = assets.toList(),
        activities = acts.toList(),
        metadata = mds.toList(),
        activityMetadata = amd.toList(),
        broadcastReceivers = rcvs.toList(),
        queries = qs.toList(),
        services = svcs.toList(),
        contentProviders = cps.toList(),
        xmls = xmls.toList(),
        features = feats.values.map { it.second },
        broadcastReceiver = brc.toList(),
    )
}

// Reads the conditional @Uses* annotations off one block
// method, or null when the method carries none of them.
// MIT's processConditionalAnnotations, with two fixes for
// MIT bugs (both documented here, not copied):
// - Conditional permissions gather only `value()` +
//   constraints — NOT `permissionNames()` — exactly like MIT.
// - MIT stores conditional permission constraints with a
//   wrong map key (`containsKey(constraint.name())` on a map
//   keyed by block name, then `.get(blockName)` on a map that
//   may not contain the block) and replaces the whole
//   per-block map for every constraint, so only the last
//   constraint of a block survives. This accumulates them
//   per block, correctly.
fun URd.conditionalUses(m: Element): CU? {
    var found = false
    val perms = sortedSetOf<String>()
    val pcons = linkedMapOf<String, PCD>()
    val rcvs = linkedSetOf<String>()
    val qs = linkedSetOf<String>()
    val svcs = linkedSetOf<String>()
    val cps = linkedSetOf<String>()

    m.mir("${URd.AP}.UsesPermissions")?.let { mir ->
        found = true
        val vs = mir.vwd()
        // NOTE: permissionNames() deliberately NOT read here —
        // MIT's conditional path ignores it.
        sListMem(vs, "value")
            .forEach { addNE(perms, it) }
        for (c in mListMem(vs, "constraints")) {
            val cv = c.vwd()
            val nm = sMem(cv, "name")
            if (nm.isEmpty()) continue
            perms.add(nm)
            pcons[nm] = PCD(
                name = nm,
                maxSdkVersion = iMem(cv, "maxSdkVersion"),
                usesPermissionFlags = sMem(cv, "usesPermissionFlags"),
            )
        }
    }
    m.mir("${URd.AP}.UsesBroadcastReceivers")?.let { mir ->
        found = true
        val vs = mir.vwd()
        mListMem(vs, "receivers")
            .forEach { addNE(rcvs, rcvElToString(it)) }
    }
    m.mir("${URd.AP}.UsesQueries")?.let { mir ->
        found = true
        val vs = mir.vwd()
        for (pn in sListMem(vs, "packageNames")) {
            if (pn.isNotEmpty()) {
                qs.add("<package android:name=\"$pn\" />")
            }
        }
        mListMem(vs, "intents")
            .forEach { addNE(qs, ifToIntentString(it)) }
        mListMem(vs, "providers")
            .forEach { addNE(qs, prvElToString(it)) }
    }
    m.mir("${URd.AP}.UsesServices")?.let { mir ->
        found = true
        val vs = mir.vwd()
        mListMem(vs, "services")
            .forEach { addNE(svcs, svcElToString(it)) }
    }
    m.mir("${URd.AP}.UsesContentProviders")?.let { mir ->
        found = true
        val vs = mir.vwd()
        mListMem(vs, "providers")
            .forEach { addNE(cps, prvElToString(it)) }
    }

    if (!found) return null
    return CU(
        permissions = perms.toList(),
        permissionConstraints = pcons,
        broadcastReceivers = rcvs.toList(),
        queries = qs.toList(),
        services = svcs.toList(),
        contentProviders = cps.toList(),
    )
}

// Merges two CU for the same block name (a property's getter
// and setter are two methods for one block). MIT overwrites:
// each processConditionalAnnotations call `put`s a fresh array,
// so the setter's annotations replace the getter's. This unions
// them — both accessors belong to the one block, and dropping
// either would lose a permission the block needs.
fun URd.mergeConditional(a: CU, b: CU): CU {
    fun union(x: List<String>, y: List<String>): List<String> {
        val out = linkedSetOf<String>()
        out.addAll(x)
        out.addAll(y)
        return out.toList()
    }
    return CU(
        permissions = union(a.permissions, b.permissions).sorted(),
        permissionConstraints = a.permissionConstraints + b.permissionConstraints,
        broadcastReceivers = union(a.broadcastReceivers, b.broadcastReceivers),
        queries = union(a.queries, b.queries),
        services = union(a.services, b.services),
        contentProviders = union(a.contentProviders, b.contentProviders),
    )
}
