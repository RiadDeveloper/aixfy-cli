package com.riaddeveloper.aixfy.desugarcore

import com.riaddeveloper.aixfy.desugarcore.core.Cx
import java.io.IOException
import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.Paths

/** Prints [msg] and exits with code 2 (bad invocation). */
fun fail(msg: String): Nothing {
    System.err.println("Desugar: $msg")
    System.exit(2)
    throw IllegalStateException("unreachable")
}

fun main(args: Array<String>) {
    // Token gate FIRST: this jar only runs under the aixfy CLI.
    try {
        TokenGate.requireValidToken()
    } catch (e: IllegalStateException) {
        System.err.println(e.message)
        System.exit(1)
    }
    val ex = ArrayList<String>()
    for (arg in args) {
        if (arg.startsWith("@")) {
            val af = Paths.get(arg.substring(1))
            try {
                // Blank lines (including whitespace-only ones) are
                // skipped: an empty line used to become an empty arg,
                // which the flag parser below rejected as
                // "unknown flag ''" — a trailing blank line in the
                // argfile failed the whole desugar run for no reason.
                // (The Go caller never writes blank lines, but the
                // tool must not die on them either.)
                for (line in Files.readAllLines(af)) {
                    if (line.isNotBlank()) ex.add(line)
                }
            } catch (e: IOException) {
                // Clean cause only: a stack-trace dump in the
                // terminal buries the one line that matters
                // (the CLI folds frames the same way; -v there
                // shows the full trace from the captured output).
                System.err.println("Failed to read args file: $af (${e.message})")
                System.exit(1)
            }
        } else {
            ex.add(arg)
        }
    }

    var input: Path? = null
    var output: Path? = null
    val cp = ArrayList<String>()
    val bcp = ArrayList<String>()
    // Default for direct CLI invocation only: the Go CLI always passes
    // --min_sdk_version explicitly. 19 is the floor this desugarer was
    // written for — below API 24 lambdas and default/static interface
    // methods need rewriting, and 19 is the lowest minSdk the tool
    // targets (older targets are untested).
    var minSdk = 19

    var i = 0
    while (i < ex.size) {
        val arg = ex[i]
        // A value flag with nothing after it used to throw
        // IndexOutOfBoundsException outside the try/catch below.
        fun nx(flag: String): String {
            if (i + 1 >= ex.size) fail("$flag needs a value")
            return ex[++i]
        }
        when (arg) {
            "--input" -> input = Paths.get(nx(arg))
            "--output" -> output = Paths.get(nx(arg))
            "--classpath_entry" -> cp.add(nx(arg))
            "--bootclasspath_entry" -> bcp.add(nx(arg))
            "--min_sdk_version" -> {
                val raw = nx(arg)
                minSdk = raw.toIntOrNull() ?: fail("--min_sdk_version needs an integer, got '$raw'")
            }
            // Accepted for compatibility: the Go CLI passes these two on
            // every run, so warning about them here would print a stderr
            // warning on every desugar run. They are NOT implemented
            // here — try-with-resources desugaring and bridge copying
            // are left to D8/R8 downstream — and that is intentional,
            // not something the caller needs to be told about each time.
            "--desugar_try_with_resources_if_needed", "--copy_bridges_from_classpath" -> {
                // Accepted and intentionally ignored; see above.
            }
            else -> fail("unknown flag '$arg' (did you mean --classpath_entry?); refusing to guess")
        }
        i++
    }

    if (input == null || output == null) {
        System.err.println("Usage: Desugar --input <input.jar> --output <output.jar> [--classpath_entry <cp>] [--bootclasspath_entry <bcp>] [--min_sdk_version <sdk>]")
        System.exit(1)
    }

    try {
        println("Starting clean-room desugaring of: $input")
        val d = Cx(input!!, output!!, cp, bcp, minSdk)
        d.run()
        println("Desugaring completed successfully. Output written to: $output")
    } catch (e: Exception) {
        System.err.println("Desugaring failed: ${e.javaClass.name}: ${e.message}")
        var cause = e.cause
        var depth = 0
        while (cause != null && depth < 6) {
            System.err.println("Caused by: ${cause.javaClass.name}: ${cause.message}")
            cause = cause.cause
            depth++
        }
        System.exit(1)
    }
}
