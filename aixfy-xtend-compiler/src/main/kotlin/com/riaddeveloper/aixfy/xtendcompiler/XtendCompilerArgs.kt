package com.riaddeveloper.aixfy.xtendcompiler

/**
 * CLI surface for the AixfyXtend driver. Mirrors the flags Eclipse's
 * batch Main accepts, with aixfy-style long options first: Go invokes
 * the driver exactly the way it used to invoke Main, so the only
 * thing that changes on the Go side is the entry point.
 *
 *   --cp <path>                 project classpath (also -cp)
 *   --out <dir>                 generated-Java output dir (also -d)
 *   --src <dir>                 source root, repeatable; positionals count too
 *   --encoding <name>           source encoding, default UTF-8
 *   --java-source-version <v>   e.g. 11, 17
 *   --tempdir <dir>             temp dir for stubs/classes (also -td)
 *   --noSuppressWarningsAnnotation | --noUseXbaseGenerated
 *   --generateGeneratedAnnotation | --includeDateInGeneratedAnnotation
 *   --generateAnnotationComment <text>
 *   --useCurrentClassLoader | --writeTraceFiles | --verbose
 *   --version | --help
 */
data class XtendCompilerArgs(
    val classpath: String = "",
    val outputDir: String = "",
    val sources: List<String> = emptyList(),
    val encoding: String = "UTF-8",
    val javaSourceVersion: String = "",
    val tempDir: String = "",
    val noSuppressWarnings: Boolean = false,
    val noUseXbaseGenerated: Boolean = false,
    val generateGeneratedAnnotation: Boolean = false,
    val includeDateInGeneratedAnnotation: Boolean = false,
    val generatedAnnotationComment: String = "",
    val useCurrentClassLoader: Boolean = false,
    val writeTraceFiles: Boolean = false,
    val verbose: Boolean = false,
    val version: Boolean = false,
) {
    companion object {
        fun usage(): String = """
            AixfyXtend 1.0.0 (Xtend engine 2.38.0) — Aixfy's own Xtend compiler driver.
            Usage: aixfy-xtend-compiler [options] <source dirs>
              --cp <path>    project classpath (also -cp)
              --out <dir>    generated-Java output directory (also -d)
              --src <dir>    source root (repeatable; bare paths count too)
              --encoding <name>  source encoding (default UTF-8)
              --java-source-version <v>
              --tempdir <dir>    temp directory (also -td)
              --noSuppressWarningsAnnotation  --noUseXbaseGenerated
              --generateGeneratedAnnotation  --includeDateInGeneratedAnnotation
              --generateAnnotationComment <text>
              --useCurrentClassLoader  --writeTraceFiles  --verbose
              --version  --help
        """.trimIndent()

        fun parse(rawArgs: Array<String>): XtendCompilerArgs {
            // The JVM does NOT expand @arg-files after the main class,
            // so the driver expands them itself, exactly like AixfyC:
            // one arg per line, outer quotes stripped.
            val raw = expandArgs(rawArgs)
            var cp = ""; var out = ""; var enc = "UTF-8"; var jsv = ""; var td = ""
            var ns = false; var nx = false; var ga = false; var id = false; var gac = ""
            var uc = false; var wt = false; var vb = false; var ver = false
            val src = mutableListOf<String>()
            var i = 0
            fun need(flag: String): String {
                if (i + 1 >= raw.size) throw IllegalArgumentException("Missing value for $flag")
                return raw[++i]
            }
            while (i < raw.size) {
                when (val a = raw[i]) {
                    "--cp", "-cp" -> cp = need(a)
                    "--out", "-d" -> out = need(a)
                    "--src" -> src += need(a)
                    "--encoding" -> enc = need(a)
                    "--java-source-version" -> jsv = need(a)
                    "--tempdir", "-td" -> td = need(a)
                    "--noSuppressWarningsAnnotation" -> ns = true
                    "--noUseXbaseGenerated" -> nx = true
                    "--generateGeneratedAnnotation" -> ga = true
                    // The correctly spelled flag; the triple-n
                    // misspelling stays accepted as an alias, so
                    // anything that learned the typo keeps working.
                    "--includeDateInGeneratedAnnotation", "--includeDateInGeneratedAnnnotation" -> id = true
                    "--generateAnnotationComment" -> gac = need(a)
                    "--useCurrentClassLoader" -> uc = true
                    "--writeTraceFiles" -> wt = true
                    "--verbose" -> vb = true
                    "--version" -> ver = true
                    "--help", "-h" -> { println(usage()); kotlin.system.exitProcess(0) }
                    else -> if (a.startsWith("-")) throw IllegalArgumentException("Unknown option: $a") else src += a
                }
                i++
            }
            return XtendCompilerArgs(cp, out, src, enc, jsv, td, ns, nx, ga, id, gac, uc, wt, vb, ver)
        }

        private fun expandArgs(args: Array<String>): List<String> {
            val result = mutableListOf<String>()
            for (arg in args) {
                if (arg.startsWith("@")) {
                    val file = java.io.File(arg.substring(1))
                    if (file.isFile) {
                        file.readLines().map { it.trim() }.filter { it.isNotEmpty() }.forEach { line ->
                            val cleaned = when {
                                line.startsWith("\"") && line.endsWith("\"") -> line.substring(1, line.length - 1)
                                line.startsWith("'") && line.endsWith("'") -> line.substring(1, line.length - 1)
                                else -> line
                            }
                            result.add(cleaned)
                        }
                    } else {
                        result.add(arg)
                    }
                } else {
                    result.add(arg)
                }
            }
            return result
        }
    }
}
