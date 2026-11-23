package com.riaddeveloper.aixfy.desugarcore.visit

import com.riaddeveloper.aixfy.desugarcore.core.Cx
import com.riaddeveloper.aixfy.desugarcore.core.wr
import com.riaddeveloper.aixfy.desugarcore.model.Ci
import org.objectweb.asm.ClassVisitor
import org.objectweb.asm.ClassWriter
import org.objectweb.asm.Handle
import org.objectweb.asm.MethodVisitor
import org.objectweb.asm.Opcodes
import org.objectweb.asm.RecordComponentVisitor
import org.objectweb.asm.Type

class Cv(
    api: Int,
    cv: ClassVisitor,
    private val cn: String,
    private val ci: Ci?,
    private val impls: Set<String>,
    private val cx: Cx
) : ClassVisitor(api, cv) {
    private var ccGen = false
    private var ccW: ClassWriter? = null

    /**
     * Handle rewrites for lambda implementations that move into this
     * class's $-CC companion (interfaces only). A lambda implementation
     * method of an interface cannot stay in the interface: at class
     * version 1.7 an interface may only declare abstract methods, so
     * a concrete (or private) method left there is a ClassFormatError.
     * Static and default implementations move with their descriptor
     * unchanged (static) or with the receiver prepended (default /
     * private instance lambda method); the invokedynamic handle is
     * rewritten to the static companion method. Keyed by
     * "owner#name+desc", as Mv expects.
     */
    private val rew: Map<String, Handle> =
        if (ci?.isIf == true) {
            impls.mapNotNull { k ->
                val mn = ci.all[k] ?: return@mapNotNull null
                val isSt = (mn.access and Opcodes.ACC_STATIC) != 0
                val isPr = (mn.access and Opcodes.ACC_PRIVATE) != 0
                val isSy = (mn.access and Opcodes.ACC_SYNTHETIC) != 0
                val isDf = (mn.access and Opcodes.ACC_ABSTRACT) == 0 && !isPr &&
                    mn.name != "<init>" && mn.name != "<clinit>"
                val rep = when {
                    isSt -> Handle(Opcodes.H_INVOKESTATIC, "$cn\$-CC", mn.name, mn.desc, false)
                    isDf || (isPr && isSy) -> {
                        val args = Type.getArgumentTypes(mn.desc)
                        val na = arrayOf(Type.getObjectType(cn), *args)
                        val nd = Type.getMethodDescriptor(Type.getReturnType(mn.desc), *na)
                        Handle(Opcodes.H_INVOKESTATIC, "$cn\$-CC", mn.name, nd, false)
                    }
                    // A genuine private helper (non-synthetic) that is
                    // only ever used as a method reference: it stays in
                    // the interface, and the generated lambda cannot
                    // call it. Cannot occur in Java 8 source (private
                    // interface methods are Java 9+); visitMethod below
                    // now fails loudly on it instead of shipping a jar
                    // that dies at runtime with ClassFormatError.
                    else -> null
                }
                rep?.let { "$cn#$k" to it }
            }.toMap()
        } else emptyMap()

    private fun mkCc() {
        val cc = "$cn\$-CC"
        val w = cx.wr(ClassWriter.COMPUTE_MAXS or ClassWriter.COMPUTE_FRAMES)
        w.visit(Opcodes.V1_7, Opcodes.ACC_PUBLIC or Opcodes.ACC_SYNTHETIC, cc, null, "java/lang/Object", null)
        ccW = w
        ccGen = true
    }

    override fun visit(version: Int, access: Int, name: String, signature: String?, superName: String?, interfaces: Array<String>?) {
        super.visit(Opcodes.V1_7, access, name, signature, superName, interfaces)
    }

    // Java 9+ features with no Java 7 equivalent: fail loudly here
    // instead of emitting a jar that is silently broken. A record
    // forced to V1_7 keeps its Record attribute but the JVM ignores
    // it below class version 60, so isRecord() goes false and
    // getRecordComponents() returns null; a sealed class likewise
    // loses its PermittedSubclasses (isSealed() false). There is no
    // faithful V1_7 form of either, so refusing is the honest
    // behaviour — the same reason minSdk >= 24 skips desugaring
    // entirely (see Cx.run).
    override fun visitRecordComponent(
        name: String?,
        descriptor: String?,
        signature: String?
    ): RecordComponentVisitor? {
        throw IllegalStateException(
            "Desugar cannot desugar $cn: it is a record (Java 16+), which has no Java 7 " +
                "equivalent — forcing it to class version 1.7 would silently drop its record components " +
                "(isRecord() false, getRecordComponents() null). Remove the record or raise minSdk to 24+."
        )
    }

    override fun visitPermittedSubclass(permittedSubclass: String?) {
        throw IllegalStateException(
            "Desugar cannot desugar $cn: it is a sealed class (Java 17+), which has no Java 7 " +
                "equivalent — forcing it to class version 1.7 would silently drop its permitted subclasses " +
                "(isSealed() false). Remove the sealed modifier or raise minSdk to 24+."
        )
    }

    // Nestmates (Java 11+): an inner/anonymous class accesses a
    // private member of its enclosing class (or vice versa) through
    // the NestHost/NestMembers attributes, which the JVM only honors
    // at class version 55+. Forcing the class to V1_7 (see visit
    // above) drops the attributes, so the access fails at runtime
    // with IllegalAccessError — a silently broken .aix. There is no
    // faithful V1_7 form: a synthetic access$ bridge cannot help,
    // because the bridge itself would need the same dead nestmate
    // access (proven by the lambda-body repro). Fail here, loudly,
    // instead. Both sides are covered: a nest member carries
    // NestHost, the host carries NestMembers.
    override fun visitNestHost(nestHost: String?) {
        throw IllegalStateException(
            "Desugar cannot desugar $cn: it is a nest member (nest host $nestHost) — nestmate access " +
                "needs class version 55 (Java 11) or higher, but this desugarer forces every class down " +
                "to class version 1.7, which drops the NestHost attribute, so accessing a private member " +
                "of the enclosing class from here would fail at runtime with IllegalAccessError. " +
                "Set java_version: 8 in aixfy.yml (no nestmates are emitted), or raise min_sdk to 24+ " +
                "(the desugarer is skipped and D8 handles nestmates natively)."
        )
    }

    override fun visitNestMember(nestMember: String?) {
        throw IllegalStateException(
            "Desugar cannot desugar $cn: it is a nest host (nest member $nestMember) — nestmate access " +
                "needs class version 55 (Java 11) or higher, but this desugarer forces every class down " +
                "to class version 1.7, which drops the NestMembers attribute, so accessing a private member " +
                "of a nest member class from here would fail at runtime with IllegalAccessError. " +
                "Set java_version: 8 in aixfy.yml (no nestmates are emitted), or raise min_sdk to 24+ " +
                "(the desugarer is skipped and D8 handles nestmates natively)."
        )
    }

    override fun visitMethod(access: Int, name: String, desc: String, signature: String?, exceptions: Array<String>?): MethodVisitor? {
        // A lambda's synthetic implementation method is private, but the
        // generated $$Lambda$ class (a different class, same package)
        // calls it: strip the private flag or the call fails at runtime
        // with IllegalAccessError. Package-private is enough for a
        // class — but an interface method must be public or private,
        // so in an interface the method becomes public instead.
        val eff =
            if (impls.contains(name + desc)) {
                val st = access and Opcodes.ACC_PRIVATE.inv()
                if (ci?.isIf == true) st or Opcodes.ACC_PUBLIC else st
            } else access

        if (ci != null && ci.isIf) {
            // NB: privateness is judged on the ORIGINAL access flags.
            // A lambda implementation method has its private flag
            // stripped above (eff), so judging it there
            // would mistake it for a default method and move it to the
            // companion with a bogus abstract stub left behind.
            val isSt = (access and Opcodes.ACC_STATIC) != 0
            // A private method is not a default method: it stays in the
            // interface (only its own methods can call it). Treating it
            // as a default used to move it to the companion and leave a
            // bogus abstract stub behind.
            val isDf = (access and Opcodes.ACC_ABSTRACT) == 0 &&
                (access and Opcodes.ACC_PRIVATE) == 0 &&
                name != "<init>" && name != "<clinit>"
            // A private synthetic instance method that implements a
            // lambda: it cannot stay in the interface (at class version
            // 1.7 an interface may only declare abstract methods), so
            // it moves to the companion as a static method, receiver
            // first, with no abstract stub left behind.
            val isPrImpl = (access and Opcodes.ACC_PRIVATE) != 0 &&
                (access and Opcodes.ACC_STATIC) == 0 &&
                (access and Opcodes.ACC_SYNTHETIC) != 0 &&
                impls.contains(name + desc)

            if (isSt || isDf) {
                if (!ccGen) {
                    mkCc()
                }
                val cc = "$cn\$-CC"
                if (isSt) {
                    val mvCc = ccW!!.visitMethod(eff, name, desc, signature, exceptions)
                    return Mv(api, mvCc, cc, rew, cx)
                } else {
                    val args = Type.getArgumentTypes(desc)
                    val na = arrayOf(Type.getObjectType(cn), *args)
                    val cd = Type.getMethodDescriptor(Type.getReturnType(desc), *na)
                    val na2 = (eff and Opcodes.ACC_PUBLIC.inv()) or Opcodes.ACC_PUBLIC or Opcodes.ACC_STATIC
                    val mvCc = ccW!!.visitMethod(na2, name, cd, signature, exceptions)
                    super.visitMethod(eff or Opcodes.ACC_ABSTRACT, name, desc, signature, exceptions)?.visitEnd()
                    return Mv(api, mvCc, cc, rew, cx)
                }
            }

            if (isPrImpl) {
                if (!ccGen) {
                    mkCc()
                }
                val cc = "$cn\$-CC"
                val args = Type.getArgumentTypes(desc)
                val na = arrayOf(Type.getObjectType(cn), *args)
                val cd = Type.getMethodDescriptor(Type.getReturnType(desc), *na)
                val na2 = (access and Opcodes.ACC_PRIVATE.inv() and Opcodes.ACC_PUBLIC.inv()) or Opcodes.ACC_PUBLIC or Opcodes.ACC_STATIC
                val mvCc = ccW!!.visitMethod(na2, name, cd, signature, exceptions)
                return Mv(api, mvCc, cc, rew, cx)
            }

            // A genuine private instance method (Java 9+) that is not
            // a synthetic lambda implementation: it cannot move to the
            // companion and cannot stay in the interface either — at
            // class version 1.7 an interface method must be abstract
            // or (public) static, so leaving it here ships a jar that
            // fails at runtime with ClassFormatError ("illegal
            // modifiers: 0x2"). Fail here, loudly, instead.
            if ((access and Opcodes.ACC_PRIVATE) != 0 && (access and Opcodes.ACC_STATIC) == 0) {
                throw IllegalStateException(
                    "Desugar cannot desugar $cn: private interface method $name$desc is a Java 9+ " +
                        "feature with no Java 7 equivalent — it would stay in the interface and the class " +
                        "would fail to load (ClassFormatError: illegal modifiers). Make the method public, " +
                        "move it out of the interface, or raise minSdk to 24+."
                )
            }
        }

        val mv = super.visitMethod(eff, name, desc, signature, exceptions) ?: return null
        return Mv(api, mv, cn, emptyMap(), cx)
    }

    override fun visitEnd() {
        if (ccGen && ccW != null) {
            val cc = "$cn\$-CC"
            ccW!!.visitEnd()
            cx.gn[cc] = ccW!!.toByteArray()
        }

        if (ci != null && !ci.isIf) {
            val inh = cx.df.inh(cn)
            for (dmi in inh) {
                val mn = dmi.mn
                val k = mn.name + mn.desc
                if (!ci.dec.contains(k)) {
                    val cc = "${dmi.ow}\$-CC"
                    val args = Type.getArgumentTypes(mn.desc)
                    val na = arrayOf(Type.getObjectType(dmi.ow), *args)
                    val cd = Type.getMethodDescriptor(Type.getReturnType(mn.desc), *na)
                    val mv = super.visitMethod(Opcodes.ACC_PUBLIC or Opcodes.ACC_SYNTHETIC, mn.name, mn.desc, null, null) ?: continue
                    mv.visitCode()
                    mv.visitVarInsn(Opcodes.ALOAD, 0)
                    var li = 1
                    for (arg in args) {
                        mv.visitVarInsn(arg.getOpcode(Opcodes.ILOAD), li)
                        li += arg.size
                    }
                    mv.visitMethodInsn(Opcodes.INVOKESTATIC, cc, mn.name, cd, false)
                    val rt = Type.getReturnType(mn.desc)
                    mv.visitInsn(rt.getOpcode(Opcodes.IRETURN))
                    mv.visitMaxs(0, 0)
                    mv.visitEnd()
                }
            }
        }
        super.visitEnd()
    }
}
