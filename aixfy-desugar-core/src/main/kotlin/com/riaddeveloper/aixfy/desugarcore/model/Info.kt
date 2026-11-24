package com.riaddeveloper.aixfy.desugarcore.model

import org.objectweb.asm.Opcodes
import org.objectweb.asm.tree.ClassNode
import org.objectweb.asm.tree.MethodNode

/**
 * Per-class facts gathered once per class, whether the class came from
 * the input jar or from the classpath. [FIXED] semantics: [fromIn],
 * [dec]/[all]/[def]/[st] with the same private/`<init>`/`<clinit>`
 * exclusions as the old single-file version.
 */
class Ci {
    var nm: String = ""
    var sp: String? = null
    var ifs: Array<String> = emptyArray()
    var isIf: Boolean = false
    /** True when the class comes from the input jar (not the classpath). */
    var fromIn: Boolean = false
    /** Nest host (from NestHost), if this class is a nest member. */
    var nestHost: String? = null
    /** Nest members (from NestMembers), if this class is a nest host. */
    val nestMembers = ArrayList<String>()
    /** Declared fields: name + desc -> access flags (for nestmate checks). */
    val fields = HashMap<String, Int>()
    val dec = HashSet<String>() // name + desc
    val all = HashMap<String, MethodNode>() // name + desc -> node (all methods)
    val def = HashMap<String, MethodNode>() // name + desc -> node
    val st = HashMap<String, MethodNode>() // name + desc -> node
}

class Dm(val mn: MethodNode, val ow: String)

/** Builds a [Ci] from a parsed class. The interface default/static split
 * lives here so the input scan and the classpath lookup cannot drift
 * apart: a private method is not a default method — it stays in the
 * interface and must never be moved to a companion or bridged. */
fun mkCi(cn: ClassNode, fromIn: Boolean = false): Ci {
    val ci = Ci().apply {
        nm = cn.name
        sp = cn.superName
        ifs = cn.interfaces.toTypedArray()
        isIf = (cn.access and Opcodes.ACC_INTERFACE) != 0
        this.fromIn = fromIn
    }
    for (mn in cn.methods) {
        val k = mn.name + mn.desc
        ci.dec.add(k)
        ci.all[k] = mn
        if (ci.isIf) {
            if ((mn.access and Opcodes.ACC_STATIC) != 0) {
                ci.st[k] = mn
            } else if ((mn.access and Opcodes.ACC_ABSTRACT) == 0 && (mn.access and Opcodes.ACC_PRIVATE) == 0
                && mn.name != "<init>" && mn.name != "<clinit>"
            ) {
                ci.def[k] = mn
            }
        }
    }
    ci.nestHost = cn.nestHostClass
    cn.nestMembers?.let { ci.nestMembers.addAll(it) }
    for (fn in cn.fields) {
        ci.fields[fn.name + fn.desc] = fn.access
    }
    return ci
}
