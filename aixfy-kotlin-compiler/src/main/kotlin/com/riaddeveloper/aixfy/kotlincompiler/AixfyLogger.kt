package com.riaddeveloper.aixfy.kotlincompiler

/**
 * Structured logger for AixfyC.
 *
 * All output uses the same prefixes that the Go CLI's ParseAndLog function
 * recognises, so log lines are parsed and displayed correctly in the terminal.
 *
 * Prefix format: "info  ", "warn  ", "error ", "debug "
 */
object AixfyLogger {
    var verbose = false

    fun info(msg: String)  = println("info  $msg")
    fun warn(msg: String)  = println("warn  $msg")
    fun err(msg: String)   = System.err.println("error $msg")
    fun dbg(msg: String)   { if (verbose) println("debug $msg") }

    /**
     * Print a compiler diagnostic line.
     * If it is a plain warning/error string, wrap it with the correct prefix.
     */
    fun diag(line: String) {
        val lower = line.trimStart().lowercase()
        when {
            lower.startsWith("error:") || lower.startsWith("error ") -> err(line)
            lower.startsWith("warning:") || lower.startsWith("warning ") -> warn(line)
            lower.startsWith("note:") -> dbg(line)
            line.isBlank() -> { /* skip blank lines */ }
            else -> println(line)
        }
    }
}
