package com.riaddeveloper.aixfy.desugarcore.core

import com.riaddeveloper.aixfy.desugarcore.model.Ci
import com.riaddeveloper.aixfy.desugarcore.model.mkCi
import org.objectweb.asm.ClassReader
import org.objectweb.asm.ClassWriter
import org.objectweb.asm.tree.ClassNode
import java.io.IOException

/** Resolves a class through the run's classpath resolver and caches
 * it in [Cx.m] (normalized `.` -> `/`). Unresolvable types fall back
 * to `java/lang/Object` in frame computation. [FIXED]: a class resolved
 * from the classpath is thereafter treated like an input class for
 * default-method purposes except `fromIn` stays `false` (only
 * input-jar classes get `fromIn=true`; library companions are
 * synthesised only for `fromIn=false` owners). */
internal fun infoOf(cx: Cx, cn: String): Ci? {
    val n = cn.replace('.', '/')
    cx.m[n]?.let { return it }
    try {
        cx.rs.stream(n)?.use { s ->
            val cr = ClassReader(s)
            val node = ClassNode()
            cr.accept(node, ClassReader.SKIP_DEBUG or ClassReader.SKIP_FRAMES)
            val ci = mkCi(node)
            cx.m[n] = ci
            return ci
        }
    } catch (e: IOException) {
        // A corrupt/unreadable classpath entry used to fail silently
        // (null -> Object fallback, call-site rewrites skipped). Say so.
        System.err.println("Desugar: warning: could not read class $n from the classpath: ${e.message}")
    }
    return null
}

// A ClassWriter that resolves common superclasses through the
// desugarer's own classpath resolver instead of reflection.
//
// ASM's default getCommonSuperClass() calls Class.forName(), which
// only sees the JVM's system classpath (the desugar jar itself).
// That breaks on any class the input jar references but the JVM
// cannot load — library types like org.xmlpull.v1.XmlPullParser,
// and even classes inside the input jar itself. Resolving through
// the resolver (which reads class bytes from the --classpath_entry
// jars, the bootclasspath and the input jar) fixes it, and an
// unresolvable type safely falls back to java/lang/Object (a
// supertype of everything, so the frame stays valid).
internal class Rw(fl: Int, private val lk: (String) -> Ci?) : ClassWriter(fl) {
    override fun getCommonSuperClass(t1: String, t2: String): String {
        if (t1 == t2) return t1
        val i1 = lk(t1) ?: return "java/lang/Object"
        val i2 = lk(t2) ?: return "java/lang/Object"
        if (i1.isIf || i2.isIf) {
            if (asg(t1, t2)) return t2
            if (asg(t2, t1)) return t1
            return "java/lang/Object"
        }
        val sup = HashSet<String>()
        var c: String? = t1
        // Visited sets: a cyclic superclass chain (corrupt input) used
        // to spin both loops forever and hang the build.
        while (c != null && sup.add(c)) {
            c = lk(c)?.sp
        }
        var d: String? = t2
        val seen = HashSet<String>()
        while (d != null && seen.add(d)) {
            if (sup.contains(d)) return d
            d = lk(d)?.sp
        }
        return "java/lang/Object"
    }

    private fun asg(from: String, to: String, vis: HashSet<String> = HashSet()): Boolean {
        if (from == to) return true
        if (!vis.add(from)) return false
        val i = lk(from) ?: return false
        i.sp?.let { if (asg(it, to, vis)) return true }
        for (f in i.ifs) {
            if (asg(f, to, vis)) return true
        }
        return false
    }
}

internal fun Cx.wr(fl: Int): ClassWriter = Rw(fl) { n -> infoOf(this, n) }
