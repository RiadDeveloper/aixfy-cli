package com.riaddeveloper.aixfy.kotlincompiler

import java.io.File

/**
 * Parsed compilation arguments for AixfyC.
 *
 * AixfyC uses a clean, purpose-built CLI designed by the Aixfy team.
 * This is NOT a copy of KaptCli or any third-party CLI.
 */
data class CompilerArgs(
    /** Source files or directories to compile (.kt files). */
    val sources: List<String>,
    /** Output directory for compiled .class files. */
    val outputDir: String,
    /** Compile classpath JARs (colon/semicolon separated). */
    val classpath: List<String>,
    /** Annotation processor classpath (the aixfy-processor.jar). */
    val kaptClasspath: List<String>,
    /** Output directory for kapt generated stubs/classes/sources. */
    val kaptOutputDir: String,
    /** JVM bytecode target version (e.g. "1.8"). */
    val jvmTarget: String,
    /** Kotlin engine version in use (informational). */
    val kotlinVersion: String,
    /** Enable verbose output. */
    val verbose: Boolean,
    /** Print the version and exit. */
    val version: Boolean,
    /** Additional raw kotlinc flags passed through as-is. */
    val extraFlags: List<String>,
) {
    companion object {
        private val OS_SEPARATOR = if (System.getProperty("os.name").contains("win", ignoreCase = true)) ";" else ":"

        /**
         * Flags that take no value. Treating every --flag as taking a
         * value used to swallow the following positional source file
         * (--verbose Hi.kt ate Hi.kt as verbose's value, and the build
         * then failed with "no source files").
         */
        private val BOOLEAN_FLAGS = setOf("verbose", "version")

        /** Every --flag this CLI understands; anything else is warned about, not swallowed. */
        private val KNOWN_FLAGS = setOf(
            "src", "out", "cp", "kapt-cp", "kapt-out", "jvm-target",
            "kotlin-ver", "verbose", "flag", "version"
        )

        fun parse(args: Array<String>): CompilerArgs {
            val expanded = expandArgs(args)
            val map = mutableMapOf<String, MutableList<String>>()
            var i = 0
            while (i < expanded.size) {
                val arg = expanded[i]
                when {
                    arg.startsWith("--") -> {
                        // Split --key=value before the boolean/value
                        // logic: --verbose=true used to become key
                        // "verbose=true" and swallow the next argument
                        // as its value, and --flag=-X... was silently
                        // ignored (extraFlags only reads key "flag").
                        val raw = arg.removePrefix("--")
                        val eqIdx = raw.indexOf('=')
                        val key = if (eqIdx >= 0) raw.substring(0, eqIdx) else raw
                        val inlineValue = if (eqIdx >= 0) raw.substring(eqIdx + 1) else null
                        if (key !in KNOWN_FLAGS) {
                            System.err.println("warning: unknown option '--$key' ignored")
                        }
                        val value = when {
                            // An unknown flag takes no value: the old
                            // code ran the generic value logic for it
                            // too, so `--bogus src/MyExt.kt` silently
                            // ate the source file and the build failed
                            // with "no source files". The next token
                            // is a positional/source as usual.
                            key !in KNOWN_FLAGS -> ""
                            inlineValue != null -> inlineValue
                            key in BOOLEAN_FLAGS -> ""
                            i + 1 < expanded.size && !expanded[i + 1].startsWith("--") -> {
                                i++
                                expanded[i]
                            }
                            else -> ""
                        }
                        map.getOrPut(key) { mutableListOf() }.add(value)
                    }
                    else -> map.getOrPut("src") { mutableListOf() }.add(arg)
                }
                i++
            }

            fun get(key: String) = map[key]?.firstOrNull() ?: ""
            fun getList(key: String) = map[key]?.flatMap { it.split(OS_SEPARATOR).filter(String::isNotBlank) } ?: emptyList()

            return CompilerArgs(
                sources = getList("src"),
                outputDir = get("out"),
                classpath = getList("cp"),
                kaptClasspath = getList("kapt-cp"),
                kaptOutputDir = get("kapt-out").ifBlank { get("out") + "-kapt" },
                jvmTarget = get("jvm-target").ifBlank { "1.8" },
                kotlinVersion = get("kotlin-ver").ifBlank { "2.4.21" },
                verbose = map.containsKey("verbose"),
                version = map.containsKey("version"),
                extraFlags = map["flag"] ?: emptyList(),
            )
        }

        private fun expandArgs(args: Array<String>): List<String> {
            val result = mutableListOf<String>()
            for (arg in args) {
                if (arg.startsWith("@")) {
                    val file = File(arg.substring(1))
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

        fun usage(): String = """
            AixfyC — Aixfy Kotlin Compiler Driver
            Usage:
              java -cp <engine-jars>:aixfyc.jar com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt [options] [<source-files>]

            Options:
              --src <path>        Source file or directory (repeatable, or positional)
              --out <dir>         Output directory for compiled .class files
              --cp <jars>         Compile classpath (OS path separator separated)
              --kapt-cp <jars>    Annotation processor classpath (aixfy-processor.jar)
              --kapt-out <dir>    Output directory for kapt stubs/generated classes
              --jvm-target <ver>  JVM bytecode target (default: 1.8)
              --kotlin-ver <ver>  Kotlin engine version (informational, default: 2.4.21)
              --verbose           Enable verbose output
              --version           Print the version and exit
              --flag <flag>       Pass an extra raw flag to the underlying compiler

            Examples:
              java -cp engine.jar:aixfyc.jar com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt \
                --src src/main/kotlin \
                --out build/classes \
                --cp appinventor.jar \
                --kapt-cp aixfy-processor.jar \
                --jvm-target 1.8
        """.trimIndent()
    }
}
