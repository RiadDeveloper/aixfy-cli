package com.riaddeveloper.aixfy.desugarcore.core

import com.riaddeveloper.aixfy.desugarcore.visit.Cv
import org.objectweb.asm.ClassReader
import org.objectweb.asm.ClassVisitor
import org.objectweb.asm.ClassWriter
import org.objectweb.asm.Handle
import org.objectweb.asm.MethodVisitor
import org.objectweb.asm.Opcodes

/** Runs every input class through [Cv], then synthesises library
 * companions, then fails loudly on any generated-class collision.
 * [FIXED] order: library companions are generated FIRST, then the
 * collision check runs over [Cx.gn] — a companion that collides is
 * caught by the same check. */
internal fun Cx.xf() {
    val tx = HashMap<String, ByteArray>()
    // §D.3: iteration order is deliberately the HashMap order of the
    // old code, NOT sorted. Sorted iteration was tried and PROVEN to
    // change the output: on a multi-class fixture the current jar
    // numbers the A$-CC lambda $9 (HashMap order B, A-CC, D, C) while
    // sorted iteration numbers it $0 (A first). $$Lambda$ numbering
    // is order-dependent, so changing the order changes .aix bytes.
    // Keep HashMap iteration exactly as-is.
    for ((cn, bytes) in ob) {
        val cr = ClassReader(bytes)
        val cw = wr(ClassWriter.COMPUTE_MAXS or ClassWriter.COMPUTE_FRAMES)
        val ci = m[cn]
        val cv = Cv(Opcodes.ASM9, cw, cn, ci, impls(bytes, cn), this)
        cr.accept(cv, 0)
        tx[cn] = cw.toByteArray()
    }
    ob.putAll(tx)

    // Companions for default/static methods called on library
    // interfaces (not in the input jar): no companion exists for them
    // yet, so synthesise one from the interface's own method bodies.
    libc()

    // Generated $$Lambda$ / $-CC classes must never silently
    // overwrite a user class that happens to carry a
    // compiler-generated name (e.g. a hand-written class literally
    // named Foo$$Lambda$0): fail loudly instead of losing it.
    for (g in gn.keys) {
        if (ob.containsKey(g)) {
            throw IllegalStateException(
                "Desugar: generated class $g collides with a class of the same name " +
                    "in the input jar; rename the input class (its name looks like a " +
                    "compiler-generated \$\$Lambda\$ or \$-CC class)."
            )
        }
    }
    ob.putAll(gn)
}

/**
 * Finds the methods of [cn] that implement a lambda or method
 * reference in this class (the invokedynamic bootstrap's implementation
 * handle). javac makes those synthetic methods private, but the
 * generated $$Lambda$ class is a *different* class and may not call a
 * private method: the caller strips ACC_PRIVATE from exactly these
 * methods (see Cv.visitMethod).
 */
internal fun Cx.impls(bytes: ByteArray, cn: String): Set<String> {
    val out = HashSet<String>()
    val cr = ClassReader(bytes)
    cr.accept(object : ClassVisitor(Opcodes.ASM9) {
        override fun visitMethod(access: Int, name: String, desc: String, signature: String?, exceptions: Array<String>?): MethodVisitor? {
            return object : MethodVisitor(Opcodes.ASM9) {
                override fun visitInvokeDynamicInsn(
                    name: String, descriptor: String, bsm: Handle, vararg bsmArgs: Any
                ) {
                    if (bsm.owner == "java/lang/invoke/LambdaMetafactory" &&
                        bsmArgs.size > 1 && bsmArgs[1] is Handle
                    ) {
                        val impl = bsmArgs[1] as Handle
                        if (impl.owner == cn) {
                            out.add(impl.name + impl.desc)
                        }
                    }
                }
            }
        }
    }, ClassReader.SKIP_DEBUG or ClassReader.SKIP_FRAMES)
    return out
}
