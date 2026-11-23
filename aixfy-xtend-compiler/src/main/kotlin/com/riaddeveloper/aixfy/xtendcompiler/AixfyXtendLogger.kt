package com.riaddeveloper.aixfy.xtendcompiler

/**
 * Log lines for AixfyXtend. Prefixes match the Go CLI's ParseAndLog
 * format ("info  ", "warn  ", "error ", "debug "), same as AixfyC.
 */
object AixfyXtendLogger {
    var verbose = false

    fun info(msg: String) = println("info  $msg")
    fun warn(msg: String) = println("warn  $msg")
    fun err(msg: String) = System.err.println("error $msg")
    fun dbg(msg: String) { if (verbose) println("debug $msg") }
}
