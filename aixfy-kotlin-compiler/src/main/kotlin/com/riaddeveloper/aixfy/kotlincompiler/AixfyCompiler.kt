package com.riaddeveloper.aixfy.kotlincompiler

import kotlin.system.exitProcess

/**
 * AixfyCompiler — main entry point for the AixfyC Kotlin compiler driver.
 *
 * AixfyC is a purpose-built Kotlin compilation tool owned by the Aixfy project.
 * It wraps the Kotlin compiler embeddable API with a clean, versioned interface.
 *
 * Version: 1.0.0
 * Kotlin engine: 1.9.24 (configurable via --kotlin-ver)
 *
 * Usage:
 *   java -cp kotlinc-engine.jar:aixfyc.jar com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt [options] [sources]
 *
 * See CompilerArgs.usage() for full option reference.
 */
fun main(rawArgs: Array<String>) {
    if (rawArgs.isEmpty() || rawArgs.any { it == "--help" || it == "-h" }) {
        println(CompilerArgs.usage())
        exitProcess(0)
    }

    if (rawArgs.any { it == "--version" || it == "-v" }) {
        println("AixfyC 1.0.0 (Kotlin engine 1.9.24)")
        exitProcess(0)
    }

    val args = CompilerArgs.parse(rawArgs)
    AixfyLogger.verbose = args.verbose

    AixfyLogger.dbg("AixfyC 1.0.0 starting")

    if (args.outputDir.isBlank()) {
        AixfyLogger.err("Missing required argument: --out <output-directory>")
        exitProcess(1)
    }
    if (args.sources.isEmpty()) {
        AixfyLogger.err("No source files or directories specified (use --src <path> or positional args)")
        exitProcess(1)
    }

    val result = KotlinCompiler.compile(args)

    if (!result.success) {
        exitProcess(1)
    }

    exitProcess(0)
}
