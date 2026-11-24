package com.riaddeveloper.aixfy.desugarcore.visit

import com.riaddeveloper.aixfy.desugarcore.core.Cx
import com.riaddeveloper.aixfy.desugarcore.core.infoOf
import com.riaddeveloper.aixfy.desugarcore.core.need
import org.objectweb.asm.Handle
import org.objectweb.asm.MethodVisitor
import org.objectweb.asm.Opcodes
import org.objectweb.asm.Type

class Mv(
    api: Int,
    mv: MethodVisitor,
    private val cn: String,
    /**
     * Rewrites lambda implementation handles: "owner#name+desc" -> the
     * replacement handle. Used when a library interface's default
     * method is moved into a $-CC companion: its synthetic lambda
     * methods are copied into the companion too, and the handle has
     * to point at the copy (the original is private to the library
     * interface, which is never transformed). An instance lambda
     * method is copied as a static method with the receiver prepended,
     * so its replacement handle is H_INVOKESTATIC with the widened
     * descriptor.
     */
    private val rw: Map<String, Handle> = emptyMap(),
    private val cx: Cx,
    /**
     * Called for every field/method reference this method makes
     * (owner, name, desc, isField). The class visitor uses it to
     * notice private accesses to nestmates (see Cv): a reference to
     * a nestmate's private member means the NestHost/NestMembers
     * attributes cannot simply be dropped.
     */
    private val onRef: ((String, String, String, Boolean) -> Unit)? = null
) : MethodVisitor(api, mv) {
    override fun visitFieldInsn(opcode: Int, owner: String, name: String, descriptor: String) {
        onRef?.invoke(owner, name, descriptor, true)
        super.visitFieldInsn(opcode, owner, name, descriptor)
    }

    override fun visitLdcInsn(value: Any?) {
        if (value is Handle) onRef?.invoke(value.owner, value.name, value.desc, false)
        super.visitLdcInsn(value)
    }

    override fun visitInvokeDynamicInsn(name: String, descriptor: String, bsm: Handle, vararg bsmArgs: Any) {
        if (bsm.owner == "java/lang/invoke/LambdaMetafactory") {
            val lc = cn + "\$\$Lambda\$" + (cx.lc++)

            val fi = Type.getReturnType(descriptor)
            val inf = fi.internalName

            val samT = bsmArgs[0] as Type
            val raw = bsmArgs[1] as Handle
            // The lambda implementation handle may point at a private
            // method of a nestmate (javac emits the synthetic impl
            // method in the enclosing class); report it like any
            // other method reference.
            onRef?.invoke(raw.owner, raw.name, raw.desc, false)
            val rk = raw.owner + "#" + raw.name + raw.desc
            val impl = rw[rk] ?: raw

            val caps = Type.getArgumentTypes(descriptor)

            // A serializable lambda ((Runnable & Serializable) () -> ...):
            // javac emits altMetafactory with FLAG_SERIALIZABLE (bit 0
            // of the flags argument, bootstrap args index 3). The
            // generated class must implement java.io.Serializable too,
            // or the lambda fails instanceof/cast checks and
            // serialization (ClassCastException / NotSerializableException).
            // The `interface T extends Runnable, Serializable` form needs
            // no flag: the generated class inherits Serializable through
            // the SAM interface. Other altMetafactory flags (markers,
            // bridges) are not handled: a lambda cast to an intersection
            // with a non-Serializable marker interface still loses it.
            val ser = bsm.name == "altMetafactory" &&
                bsmArgs.size > 3 &&
                (bsmArgs[3] as? Int)?.let { it and 1 != 0 } == true

            val bytes = cx.lb.mk(lc, inf, name, samT, impl, caps, ser)
            cx.gn[lc] = bytes

            val fd = Type.getMethodDescriptor(fi, *caps)
            super.visitMethodInsn(Opcodes.INVOKESTATIC, lc, "get\$Lambda", fd, false)
        } else {
            for (a in bsmArgs) {
                if (a is Handle) onRef?.invoke(a.owner, a.name, a.desc, false)
            }
            super.visitInvokeDynamicInsn(name, descriptor, bsm, *bsmArgs)
        }
    }

    override fun visitMethodInsn(opcode: Int, owner: String, name: String, descriptor: String, isInterface: Boolean) {
        // Report the reference as written, before any rewriting
        // below redirects it to a $-CC companion.
        onRef?.invoke(owner, name, descriptor, false)
        if (opcode == Opcodes.INVOKESTATIC && isInterface) {
            val ci = infoOf(cx, owner)
            if (ci != null && ci.st.containsKey(name + descriptor)) {
                cx.need(owner, name + descriptor)
                super.visitMethodInsn(opcode, "$owner\$-CC", name, descriptor, false)
                return
            }
        }

        if (opcode == Opcodes.INVOKESPECIAL && isInterface) {
            val ci = infoOf(cx, owner)
            if (ci != null) {
                val k = name + descriptor
                // The default method may be declared on this interface
                // itself, or inherited from a superinterface and invoked
                // through this (sub)interface: find the interface that
                // actually declares it.
                val dw: String? = when {
                    ci.def.containsKey(k) -> owner
                    else -> cx.df.inh(owner)
                        .firstOrNull { it.mn.name == name && it.mn.desc == descriptor }?.ow
                }
                if (dw != null) {
                    cx.need(dw, k)
                    val args = Type.getArgumentTypes(descriptor)
                    val na = arrayOf(Type.getObjectType(dw), *args)
                    val nd = Type.getMethodDescriptor(Type.getReturnType(descriptor), *na)
                    // The companion method is static, so this must be
                    // INVOKESTATIC: INVOKESPECIAL on a static method
                    // fails verification ("Illegal type at constant
                    // pool entry").
                    super.visitMethodInsn(Opcodes.INVOKESTATIC, "$dw\$-CC", name, nd, false)
                    return
                }
            }
        }

        super.visitMethodInsn(opcode, owner, name, descriptor, isInterface)
    }
}
