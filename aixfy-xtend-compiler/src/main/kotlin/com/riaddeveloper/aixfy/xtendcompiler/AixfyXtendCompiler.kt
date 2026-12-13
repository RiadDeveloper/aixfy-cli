package com.riaddeveloper.aixfy.xtendcompiler

import kotlin.system.exitProcess

/**
 * AixfyXtendCompiler — main entry point for the AixfyXtend driver.
 *
 * AixfyXtend is Aixfy's own Xtend compiler: our package, our JAR, our
 * CLI — driving Eclipse's Xtend 2.38.0 engine in-process (the engine
 * itself is Eclipse EPL-2.0 code, bundled unmodified; see README.md).
 *
 * Version: 1.0.0
 * Xtend engine: 2.38.0
 *
 * Usage:
 *   java -jar aixfy-xtend-compiler-2.38.0.jar --cp <project-cp> --out <gen-dir> <src-dirs>
 *
 * See XtendCompilerArgs.usage() for the full option reference. Exit
 * code is 0 only when compilation succeeded with zero ERROR issues.
 */
fun main(rawArgs: Array<String>) {
    // Token gate FIRST: this jar only runs under the aixfy CLI.
    try {
        TokenGate.requireValidToken()
    } catch (e: IllegalStateException) {
        System.err.println(e.message)
        exitProcess(1)
    }
    if (rawArgs.isEmpty() || rawArgs.any { it == "--help" || it == "-h" }) {
        println(XtendCompilerArgs.usage())
        exitProcess(0)
    }
    val args = try {
        XtendCompilerArgs.parse(rawArgs)
    } catch (e: IllegalArgumentException) {
        System.err.println("error ${e.message}")
        println(XtendCompilerArgs.usage())
        exitProcess(1)
    }
    if (args.version) {
        println("AixfyXtend 1.0.0 (Xtend engine 2.38.0)")
        exitProcess(0)
    }
    if (args.outputDir.isBlank()) {
        System.err.println("error Missing required argument: --out <output-directory>")
        exitProcess(1)
    }
    if (args.sources.isEmpty()) {
        System.err.println("error No source files or directories specified (use --src <path> or positional args)")
        exitProcess(1)
    }
    // ENGINE_FAILURE is the daemon's cold-fallback signal; on
    // the cold path it is simply a failed compile, exit 1.
    val code = AixfyXtendDriver.run(args)
    exitProcess(if (code == AixfyXtendDriver.ENGINE_FAILURE) 1 else code)
}
