package com.riaddeveloper.aixfy.desugarcore.core

import com.riaddeveloper.aixfy.desugarcore.model.Ci
import java.nio.file.Files
import java.nio.file.Path

/**
 * Clean-room Java 8 desugarer: rewrites lambdas and interface
 * default/static methods so the output runs on API 19 (class version
 * 1.7), where interfaces may only declare abstract methods.
 *
 * WHOLE-JAR ASSUMPTION (verified limitation, 2026-11-18): the rewrite
 * is only sound for code inside the input jar. A default/static
 * interface method is moved into a `$-CC` companion and every call
 * site *in this jar* is rewritten to call the companion — but a class
 * in another, untransformed jar cannot be rewritten, so:
 * - calling a moved *static* interface method from untransformed code
 *   fails at runtime with NoSuchMethodError (no stub is left on the
 *   interface; a V1_7 interface cannot carry a concrete method);
 * - calling a moved *default* method on an untransformed *implementer*
 *   fails with AbstractMethodError (the interface keeps only an
 *   abstract stub, and the implementer never got the synthetic bridge
 *   this tool adds to in-jar implementers).
 * There is no fix inside this tool: the call sites live in jars it
 * never sees. Callers must desugar the whole program together, or
 * keep such interfaces out of desugared jars. (Default methods called
 * on *in-jar* implementers do work: the implementer gets a bridge.)
 *
 * `j-dollar` (the desugared-library prefix) is NEVER generated or
 * referenced here: the tool generates only `$$Lambda$` and `$-CC`
 * classes. `java.time` / streams / `Optional` / `List.of` etc. are
 * NOT rewritten to that prefix — D8 with `--desugared-lib` would
 * rewrite them but bundles no implementations under it, and those
 * classes cannot be bundled into `AndroidRuntime.jar`. Try-with-resources
 * desugaring and bridge copying from the classpath are likewise NOT
 * implemented here (their flags are accepted and ignored); D8/R8
 * downstream own them.
 */
class Cx(
    val inJ: Path,
    val outJ: Path,
    cp: List<String>,
    bcp: List<String>,
    val sdk: Int
) {
    internal val m = HashMap<String, Ci>()
    internal val ob = HashMap<String, ByteArray>()
    /**
     * Multi-release (META-INF/versions/<n>/) class variants, keyed by
     * full entry path. They are copied through untouched: keying them by
     * class name like the base classes would collide with (and silently
     * drop) the base variant, since both share one class name.
     */
    internal val pt = HashMap<String, ByteArray>()
    internal val gn = HashMap<String, ByteArray>()
    internal var lc = 0
    /** Library interfaces whose default/static methods were called: their
     * $-CC companion has to be synthesised, because no companion exists
     * for a class that is not in the input jar. Owner -> method keys. */
    internal val nl = HashMap<String, MutableSet<String>>()

    internal val rs = Cp().apply {
        cp.forEach { add(it) }
        bcp.forEach { add(it) }
        add(inJ.toString())
    }
    internal val df = Df { n -> infoOf(this, n) }
    internal val lb = Lb(this)

    fun run() {
        try {
            // Canonical, not absolute+normalized: input and output that
            // are the same file via a symlink alias would pass the old
            // check, and writeOutputJar would then truncate the input
            // while reading it.
            require(inJ.toFile().canonicalFile != outJ.toFile().canonicalFile) {
                "Desugar: input and output must be different files ($inJ)"
            }
            if (sdk >= 24) {
                // Default/static interface methods are natively supported from
                // API 24, and lambdas are desugared downstream by D8/R8 (which
                // always runs after this step in the Aixfy build), so there is
                // nothing left for this tool to do: copy the jar unchanged,
                // with entry timestamps pinned like the transform path does,
                // so the output stays reproducible.
                println("min_sdk_version is $sdk (>= 24): interface default/static methods are natively supported; copying input jar unchanged.")
                outJ.parent?.let { Files.createDirectories(it) }
                cpJar(inJ, outJ)
                return
            }
            scan()
            xf()
            wrJar()
        } finally {
            rs.close()
        }
    }
}
