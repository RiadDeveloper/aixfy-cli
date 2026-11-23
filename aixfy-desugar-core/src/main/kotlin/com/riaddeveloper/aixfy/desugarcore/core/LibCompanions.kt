package com.riaddeveloper.aixfy.desugarcore.core

import com.riaddeveloper.aixfy.desugarcore.model.Ci
import com.riaddeveloper.aixfy.desugarcore.visit.Mv
import org.objectweb.asm.ClassWriter
import org.objectweb.asm.Handle
import org.objectweb.asm.Opcodes
import org.objectweb.asm.Type
import org.objectweb.asm.tree.InvokeDynamicInsnNode
import org.objectweb.asm.tree.MethodNode

/**
 * Generates `$-CC` companion classes for library interfaces whose
 * default/static methods were called from the input jar. The companion
 * holds the interface's method bodies as static methods (receiver as
 * first parameter), exactly like the companions generated for
 * in-jar interfaces. Runs to a fixpoint: a companion body may itself
 * call another library interface's default method.
 */
internal fun Cx.libc() {
    while (nl.isNotEmpty()) {
        val pend = nl.toMap()
        nl.clear()
        for ((ow, keys) in pend) {
            val cc = "$ow\$-CC"
            if (ob.containsKey(cc)) continue
            val ci = m[ow] ?: continue
            // A default method's body may contain a lambda: its synthetic
            // implementation method is a private method of the library
            // interface, which is never transformed, so the generated
            // $$Lambda$ class could not call it. Copy those methods
            // into the companion (private flag stripped) and rewrite
            // the invokedynamic handle to the copy. An instance lambda
            // method (javac generates those for lambdas inside
            // interface methods) is copied as a static method with the
            // receiver prepended, exactly like a default method.
            val impls = limpl(ci, keys, ow)
            val rw = HashMap<String, Handle>()
            for (k in impls) {
                val nd = ci.all[k] ?: continue
                val isSt = (nd.access and Opcodes.ACC_STATIC) != 0
                rw["$ow#$k"] = if (isSt) {
                    Handle(Opcodes.H_INVOKESTATIC, cc, nd.name, nd.desc, false)
                } else {
                    val ia = Type.getArgumentTypes(nd.desc)
                    val na = arrayOf(Type.getObjectType(ow), *ia)
                    val nd2 = Type.getMethodDescriptor(Type.getReturnType(nd.desc), *na)
                    Handle(Opcodes.H_INVOKESTATIC, cc, nd.name, nd2, false)
                }
            }
            val cw = wr(ClassWriter.COMPUTE_MAXS or ClassWriter.COMPUTE_FRAMES)
            cw.visit(Opcodes.V1_7, Opcodes.ACC_PUBLIC or Opcodes.ACC_SYNTHETIC, cc, null, "java/lang/Object", null)
            for (k in keys) {
                val mn = ci.def[k] ?: ci.st[k] ?: continue
                val isSt = ci.st.containsKey(k)
                if (isSt) {
                    val mv = cw.visitMethod(mn.access, mn.name, mn.desc, mn.signature, mn.exceptions?.toTypedArray())
                        ?: continue
                    mn.accept(Mv(Opcodes.ASM9, mv, cc, rw, this))
                } else {
                    val args = Type.getArgumentTypes(mn.desc)
                    val na = arrayOf(Type.getObjectType(ow), *args)
                    val cd = Type.getMethodDescriptor(Type.getReturnType(mn.desc), *na)
                    val na2 = (mn.access and Opcodes.ACC_PUBLIC.inv()) or Opcodes.ACC_PUBLIC or Opcodes.ACC_STATIC
                    val mv = cw.visitMethod(na2, mn.name, cd, mn.signature, mn.exceptions?.toTypedArray())
                        ?: continue
                    mn.accept(Mv(Opcodes.ASM9, mv, cc, rw, this))
                }
            }
            for (k in impls) {
                val nd = ci.all[k] ?: continue
                val isSt = (nd.access and Opcodes.ACC_STATIC) != 0
                if (isSt) {
                    val mv = cw.visitMethod(
                        nd.access and Opcodes.ACC_PRIVATE.inv(),
                        nd.name, nd.desc, nd.signature, nd.exceptions?.toTypedArray()
                    ) ?: continue
                    nd.accept(Mv(Opcodes.ASM9, mv, cc, rw, this))
                } else {
                    // Instance lambda method -> static, receiver first.
                    // The body uses local 0 as `this`, which is exactly
                    // the receiver parameter in the static version.
                    val ia = Type.getArgumentTypes(nd.desc)
                    val na = arrayOf(Type.getObjectType(ow), *ia)
                    val nd2 = Type.getMethodDescriptor(Type.getReturnType(nd.desc), *na)
                    val na2 = (nd.access and Opcodes.ACC_PRIVATE.inv() and Opcodes.ACC_PUBLIC.inv()) or Opcodes.ACC_PUBLIC or Opcodes.ACC_STATIC
                    val mv = cw.visitMethod(
                        na2,
                        nd.name, nd2, nd.signature, nd.exceptions?.toTypedArray()
                    ) ?: continue
                    nd.accept(Mv(Opcodes.ASM9, mv, cc, rw, this))
                }
            }
            cw.visitEnd()
            ob[cc] = cw.toByteArray()
        }
    }
}

/**
 * Finds the private methods of a library interface that implement
 * lambdas inside the moved default/static methods (transitively: a
 * lambda body may contain another lambda). Both static and instance
 * ones are collected; the instance ones are copied into the companion
 * as static methods with the receiver prepended.
 */
internal fun Cx.limpl(ci: Ci, keys: Set<String>, ow: String): Set<String> {
    val out = HashSet<String>()
    val wl = ArrayDeque<MethodNode>()
    for (k in keys) {
        (ci.def[k] ?: ci.st[k])?.let { wl.add(it) }
    }
    while (wl.isNotEmpty()) {
        val mn = wl.removeFirst()
        for (ins in mn.instructions) {
            if (ins is InvokeDynamicInsnNode &&
                ins.bsm.owner == "java/lang/invoke/LambdaMetafactory" &&
                ins.bsmArgs.size > 1 && ins.bsmArgs[1] is Handle
            ) {
                val h = ins.bsmArgs[1] as Handle
                if (h.owner == ow) {
                    val k = h.name + h.desc
                    val t = ci.all[k]
                    if (t != null && (t.access and Opcodes.ACC_PRIVATE) != 0 && out.add(k)) {
                        wl.add(t)
                    }
                }
            }
        }
    }
    return out
}

/**
 * Records that a call was rewritten to the `$-CC` companion of [ow].
 * For an interface from the input jar the companion is generated by its
 * own transformation; for a library interface it has to be synthesised
 * afterwards (see [libc]).
 */
internal fun Cx.need(ow: String, k: String) {
    val ci = m[ow] ?: return
    if (ci.fromIn) return
    nl.getOrPut(ow) { HashSet() }.add(k)
}
