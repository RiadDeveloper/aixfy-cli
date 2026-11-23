package com.riaddeveloper.aixfy.desugarcore.core

import com.riaddeveloper.aixfy.desugarcore.model.Ci
import com.riaddeveloper.aixfy.desugarcore.model.Dm
import org.objectweb.asm.Opcodes

// JLS 9.4.1 default-method resolution for bridge generation:
//  - a method declared (concrete or abstract) anywhere up the
//    class's own superclass chain shadows an interface default
//    with the same signature — a class method always takes
//    precedence over an interface default, so no bridge may
//    override it (e.g. a class extending HashMap must keep
//    HashMap's overrides, not Map's defaults). A private
//    superclass method does not count: private methods are never
//    inherited and never override (JLS 8.4.8), so the default
//    still applies.
//  - among the inherited defaults for one signature, the most
//    specific subinterface's default wins: if B extends A and
//    both declare default m, a class implementing A and B gets
//    B's m. (Two unrelated defaults for one signature cannot
//    occur in valid compiled code — javac rejects the class
//    unless it overrides m — so the first candidate wins there.)
class Df(private val lk: (String) -> Ci?) {
    fun inh(cn: String): List<Dm> {
        val sh = HashSet<String>()
        var c: String? = cn
        val seen = HashSet<String>()
        while (c != null && seen.add(c)) {
            val ci = lk(c) ?: break
            // Only classes in this chain can shadow: when cn is
            // an interface (the INVOKESPECIAL fallback path) the chain
            // is just the interface itself, and its own defaults must
            // NOT shadow themselves.
            if (!ci.isIf) {
                for ((k, mn) in ci.all) {
                    if ((mn.access and Opcodes.ACC_PRIVATE) == 0) sh.add(k)
                }
            }
            c = ci.sp
        }
        val cand = LinkedHashMap<String, MutableList<Dm>>()
        col(cn, cand, HashSet())
        val out = ArrayList<Dm>()
        for ((sig, ds) in cand) {
            if (!sh.contains(sig)) out.add(best(ds))
        }
        return out
    }

    private fun col(cn: String, cand: MutableMap<String, MutableList<Dm>>, vis: HashSet<String>) {
        if (!vis.add(cn)) return
        val ci = lk(cn) ?: return
        if (ci.isIf) {
            for (mn in ci.def.values) {
                val k = mn.name + mn.desc
                cand.getOrPut(k) { ArrayList() }.add(Dm(mn, ci.nm))
            }
        }
        for (f in ci.ifs) {
            col(f, cand, vis)
        }
        ci.sp?.let { col(it, cand, vis) }
    }

    /** The most specific default for one signature: the candidate whose
     * owner is a subinterface of every other candidate's owner. */
    private fun best(cs: List<Dm>): Dm {
        var b = cs[0]
        for (i in 1 until cs.size) {
            if (sub(cs[i].ow, b.ow)) b = cs[i]
        }
        return b
    }

    private fun sub(s: String, t: String, vis: HashSet<String> = HashSet()): Boolean {
        if (s == t) return true
        if (!vis.add(s)) return false
        val ci = lk(s) ?: return false
        for (f in ci.ifs) {
            if (sub(f, t, vis)) return true
        }
        return false
    }
}
