package com.riaddeveloper.aixfy.desugarcore.visit

import com.riaddeveloper.aixfy.desugarcore.core.Cx
import com.riaddeveloper.aixfy.desugarcore.core.infoOf
import com.riaddeveloper.aixfy.desugarcore.core.need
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

    // Nestmates (Java 11+): recorded from the class attributes, judged
    // at visitEnd once every method has been seen. Only a class that
    // actually touches a private member of a nestmate needs the nest
    // (see nestPrivateAccess); the rest drop the attributes silently.
    private var nestHost: String? = null
    private val nestMembers = HashSet<String>()
    private var nestPrivateAccess = false

    /**
     * Reports one field/method reference to the nest check: set when
     * this class touches a private member of a nestmate. Passed to
     * every Mv this visitor creates, so the references inside
     * companion copies count too.
     */
    private val onNestRef: (String, String, String, Boolean) -> Unit = { ow, nm, ds, isF ->
        if (isNestPrivateAccess(ow, nm, ds, isF)) nestPrivateAccess = true
    }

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
    // above) drops the attributes, so such an access fails at runtime
    // with IllegalAccessError — a silently broken .aix. But the
    // attributes are only load-bearing for classes that actually
    // touch a private member of a nestmate: a static inner class
    // that accesses nothing private (the common case — every Java
    // 11+-compiled nested class carries NestHost, including ones in
    // third-party dependency jars where "set java_version: 8" cannot
    // help) desugars fine with the attributes dropped. So record
    // the nest here, do not forward the attribute, and decide at
    // visitEnd, once every method has been seen: only a class that
    // really accesses a private nestmate member fails loudly. Both
    // sides are covered: a nest member carries NestHost, the host
    // carries NestMembers.
    override fun visitNestHost(nestHost: String?) {
        this.nestHost = nestHost
    }

    override fun visitNestMember(nestMember: String?) {
        if (nestMember != null) nestMembers.add(nestMember)
    }

    /**
     * The classes that share this class's nest: the host plus the
     * host's members (when this class is a member), and this class's
     * own members (when it is a host). The host's member list comes
     * from the host's own class info, resolved through the run's
     * classpath like everything else.
     */
    private fun nestmates(): Set<String> {
        val out = HashSet<String>()
        nestHost?.let { h ->
            out.add(h)
            infoOf(cx, h)?.nestMembers?.let { out.addAll(it) }
        }
        out.addAll(nestMembers)
        return out
    }

    /**
     * Access flags of a field/method as the JVM would resolve it from
     * [owner]: the owner's own declaration first, then its superclass
     * chain, then (methods only) its superinterfaces. Null when the
     * member cannot be resolved at all — the caller treats that as
     * "assume private" and fails loudly rather than shipping a class
     * that may die at runtime with IllegalAccessError.
     */
    private fun resolveMemberAccess(owner: String, name: String, desc: String, isField: Boolean): Int? {
        // Fields: javac names the declaring class as the owner, so
        // the field is on the owner or one of its superclasses.
        var c: String? = owner
        val seen = HashSet<String>()
        while (c != null && seen.add(c)) {
            val ci = infoOf(cx, c) ?: return null
            if (isField) {
                ci.fields[name + desc]?.let { return it }
            } else {
                ci.all[name + desc]?.let { return it.access }
            }
            c = ci.sp
        }
        if (!isField) {
            // A method invoked on a nestmate may be declared on one
            // of its superinterfaces (e.g. a default method called
            // through the implementing class).
            val ifSeen = HashSet<String>()
            fun scanIfs(cn: String): Int? {
                if (!ifSeen.add(cn)) return null
                val ci = infoOf(cx, cn) ?: return null
                ci.all[name + desc]?.let { return it.access }
                for (f in ci.ifs) {
                    scanIfs(f)?.let { return it }
                }
                ci.sp?.let { scanIfs(it)?.let { v -> return v } }
                return null
            }
            return scanIfs(owner)
        }
        return null
    }

    /**
     * True when a reference from this class to [owner].[name][desc]
     * needs nestmate access: the owner is a nestmate of this class
     * (and not this class itself — same-class access never needs a
     * nest) and the referenced member is private (or unresolvable,
     * which is treated as private so the build fails loudly instead
     * of shipping a class that may die with IllegalAccessError).
     */
    private fun isNestPrivateAccess(owner: String, name: String, desc: String, isField: Boolean): Boolean {
        if (owner == cn) return false
        if (owner !in nestmates()) return false
        val acc = resolveMemberAccess(owner, name, desc, isField) ?: return true
        return (acc and Opcodes.ACC_PRIVATE) != 0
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
                    return Mv(api, mvCc, cc, rew, cx, onNestRef)
                } else {
                    val args = Type.getArgumentTypes(desc)
                    val na = arrayOf(Type.getObjectType(cn), *args)
                    val cd = Type.getMethodDescriptor(Type.getReturnType(desc), *na)
                    val na2 = (eff and Opcodes.ACC_PUBLIC.inv()) or Opcodes.ACC_PUBLIC or Opcodes.ACC_STATIC
                    val mvCc = ccW!!.visitMethod(na2, name, cd, signature, exceptions)
                    super.visitMethod(eff or Opcodes.ACC_ABSTRACT, name, desc, signature, exceptions)?.visitEnd()
                    return Mv(api, mvCc, cc, rew, cx, onNestRef)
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
                return Mv(api, mvCc, cc, rew, cx, onNestRef)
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
        return Mv(api, mv, cn, emptyMap(), cx, onNestRef)
    }

    override fun visitEnd() {
        // Nestmates, decided now that every method has been seen:
        // dropping NestHost/NestMembers is only safe when this class
        // never touches a private member of a nestmate. If it does,
        // fail loudly — the V1_7 output has no nest, so the access
        // would die at runtime with IllegalAccessError. There is no
        // faithful V1_7 form: a synthetic access$ bridge cannot help,
        // because the bridge itself would need the same dead nestmate
        // access (proven by the lambda-body repro).
        if (nestPrivateAccess) {
            throw IllegalStateException(
                "Desugar cannot desugar $cn: it accesses a private member of a nestmate " +
                    "(nest host ${nestHost ?: cn}) — nestmate access needs class version 55 (Java 11) " +
                    "or higher, but this desugarer forces every class down to class version 1.7, which " +
                    "drops the NestHost/NestMembers attributes, so the access would fail at runtime with " +
                    "IllegalAccessError. Make the member package-private, set java_version: 8 in aixfy.yml " +
                    "(no nestmates are emitted), or raise min_sdk to 24+ (the desugarer is skipped and " +
                    "D8 handles nestmates natively)."
            )
        }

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
                    // The bridge below calls the owner's $-CC
                    // companion. For an in-jar interface that
                    // companion is generated by the interface's own
                    // transform; for a library interface it is only
                    // synthesised when somebody registers need() —
                    // and a bridge generated here never did, so a
                    // default reached only through interface dispatch
                    // pointed at a class that did not exist
                    // (NoClassDefFoundError at runtime). Register it:
                    // need() no-ops for in-jar owners.
                    cx.need(dmi.ow, k)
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
