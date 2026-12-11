package com.riaddeveloper.aixfy.kotlincompiler

import org.jetbrains.kotlin.cli.jvm.K2JVMCompiler
import org.jetbrains.kotlin.cli.common.ExitCode
import org.jetbrains.kotlin.cli.common.arguments.K2JVMCompilerArguments
import org.jetbrains.kotlin.cli.common.messages.CompilerMessageSeverity
import org.jetbrains.kotlin.cli.common.messages.CompilerMessageSourceLocation
import org.jetbrains.kotlin.cli.common.messages.MessageCollector
import org.jetbrains.kotlin.config.Services
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.ObjectOutputStream
import java.util.Base64

/**
 * KotlinCompiler — the core compilation engine for AixfyC.
 *
 * Drives the Kotlin compiler programmatically using the public, stable
 * K2JVMCompiler API. This avoids depending on fragile internal
 * compiler APIs, making AixfyC robust across Kotlin version upgrades.
 *
 * Authored by the Aixfy project. Not derived from Fast CLI or any third-party CLI.
 */
object KotlinCompiler {
    private const val ENGINE_VERSION = "2.4.21"

    private class Version(val major: Int, val minor: Int, val patch: Int) : Comparable<Version> {
        override fun compareTo(other: Version): Int {
            if (major != other.major) return major.compareTo(other.major)
            if (minor != other.minor) return minor.compareTo(other.minor)
            return patch.compareTo(other.patch)
        }

        fun toLanguageVersionString(): String {
            return "$major.$minor"
        }

        companion object {
            fun parse(versionStr: String): Version? {
                val cleaned = versionStr.trim().removeSurrounding("\"").removeSurrounding("'")
                val parts = cleaned.split(".")
                if (parts.size < 2) return null
                val major = parts[0].toIntOrNull() ?: return null
                val minor = parts[1].toIntOrNull() ?: return null
                val patch = if (parts.size >= 3) parts[2].toIntOrNull() ?: 0 else 0
                return Version(major, minor, patch)
            }
        }
    }

    data class CompileResult(
        val success: Boolean,
        val exitCode: Int,
    )

    fun compile(args: CompilerArgs): CompileResult {
        AixfyLogger.dbg("AixfyC Kotlin compiler starting")
        AixfyLogger.dbg("  JVM target   : ${args.jvmTarget}")
        AixfyLogger.dbg("  Kotlin engine: ${args.kotlinVersion}")
        AixfyLogger.dbg("  Sources      : ${args.sources}")
        AixfyLogger.dbg("  Output dir   : ${args.outputDir}")

        // Collect all .kt source files
        val sourceFiles = args.sources.flatMap { path ->
            val f = File(path)
            when {
                f.isFile && f.extension == "kt" -> listOf(f)
                f.isDirectory -> f.walkTopDown().filter { it.isFile && it.extension == "kt" }.toList()
                else -> emptyList()
            }
        }

        if (sourceFiles.isEmpty()) {
            AixfyLogger.err("No Kotlin source files found in: ${args.sources}")
            return CompileResult(success = false, exitCode = 1)
        }

        AixfyLogger.info("Picked ${sourceFiles.size} source file(s)")

        // Resolve language/API version to target.
        // AixfyC always uses the latest embedded engine (2.4.21) but can compile
        // in any older Kotlin language mode the engine still accepts
        // (2.0 and up) via -language-version / -api-version.
        // Kotlin 2.4 removed language versions 1.x entirely: a user
        // pinning kotlin_version: '1.9.x'/'1.8.x' must fail LOUDLY
        // here (config validation normally catches it first — this
        // is the backstop for direct AixfyC use), never silently
        // clamp to 2.0, which would change the code's meaning.
        val engineVersion = Version.parse(ENGINE_VERSION)
        val requestedVersion = Version.parse(args.kotlinVersion)
        if (requestedVersion != null && requestedVersion.major < 2) {
            AixfyLogger.err(
                "Kotlin version ${args.kotlinVersion} is no longer supported — " +
                "the Kotlin 2.4 compiler dropped language versions 1.x. " +
                "Remove the kotlin_version pin or raise it to 2.0 or newer."
            )
            return CompileResult(success = false, exitCode = 1)
        }
        val targetLangVer: String? = when {
            requestedVersion == null -> null
            engineVersion != null && requestedVersion > engineVersion -> {
                AixfyLogger.warn(
                    "Requested Kotlin ${args.kotlinVersion} is newer than the compiler engine ($ENGINE_VERSION). " +
                    "Compiling with engine version instead."
                )
                engineVersion.toLanguageVersionString()
            }
            else -> requestedVersion.toLanguageVersionString()
        }

        if (targetLangVer != null) {
            AixfyLogger.dbg("  Language ver : $targetLangVer (engine: $ENGINE_VERSION)")
        }

        val compilerArguments = K2JVMCompilerArguments().apply {
            destination = args.outputDir
            classpath = args.classpath.joinToString(File.pathSeparator)
            jvmTarget = args.jvmTarget
            noStdlib = true
            // AixfyC only ever compiles .kt sources (the source
            // collection above filters to .kt), so the default
            // scripting plugin can never contribute anything —
            // but the compiler still tries to load it on every
            // exec, fails (the scripting jars are not in this
            // fat jar), and prints an "Exception on loading
            // scripting plugin" error line per stage. Disabling
            // it removes that dead load attempt and the noise;
            // class and stub output are byte-identical with it
            // on or off (T3 harness, KtBasic).
            disableDefaultScriptingPlugin = true
            freeArgs = sourceFiles.map { it.absolutePath }
            // Tell the compiler which Kotlin language version to target.
            // Engine (2.4.21) accepts language versions 2.0–2.4
            // (2.0/2.1 deprecated, 2.4 the default); 1.x is rejected
            // above, before it can reach the compiler.
            if (targetLangVer != null) {
                languageVersion = targetLangVer
                apiVersion      = targetLangVer
            }
            applyExtraFlags(this, args.extraFlags)
        }

        // Kapt configuration if processor classpath is specified
        if (args.kaptClasspath.isNotEmpty()) {
            val kaptJar = findKaptJar()
            if (kaptJar != null) {
                compilerArguments.pluginClasspaths = arrayOf(kaptJar.absolutePath)

                val kaptOut = File(args.kaptOutputDir).apply { mkdirs() }
                val kaptStubs = File(kaptOut, "stubs").apply { mkdirs() }
                val kaptSources = File(kaptOut, "sources").apply { mkdirs() }
                val kaptClasses = File(kaptOut, "classes").apply { mkdirs() }

                val options = mutableListOf<String>()
                options.add("plugin:org.jetbrains.kotlin.kapt3:sources=${kaptSources.absolutePath}")
                options.add("plugin:org.jetbrains.kotlin.kapt3:classes=${kaptClasses.absolutePath}")
                options.add("plugin:org.jetbrains.kotlin.kapt3:stubs=${kaptStubs.absolutePath}")
                options.add("plugin:org.jetbrains.kotlin.kapt3:apclasspath=${args.kaptClasspath.joinToString(File.pathSeparator)}")
                // Kapt runs in stubs-only mode (aptMode=stubs): it
                // generates the Java stubs for the Kotlin sources and
                // does NOT run the annotation processor. The processor
                // runs afterwards, in a single deferred `javac
                // -proc:only` pass over the Java sources plus these
                // stubs (see BuildCommand.runProcessorPass) — that
                // ordering is what lets it load project-defined
                // Kotlin enums for @Options (K05): kapt runs before
                // kotlinc has written any classes, so a processor run
                // inside kapt can never load them. Keep passing
                // apclasspath: without it the stubs-mode run exits 0
                // and writes nothing at all, silently.
                options.add("plugin:org.jetbrains.kotlin.kapt3:aptMode=stubs")
                options.add("plugin:org.jetbrains.kotlin.kapt3:correctErrorTypes=true")
                options.add("plugin:org.jetbrains.kotlin.kapt3:stripMetadata=true")
                options.add("plugin:org.jetbrains.kotlin.kapt3:useLightAnalysis=true")

                // Encode javac options (Kapt expects serialized int size + UTF key/value pairs in ObjectOutputStream).
                // The target follows --jvm-target instead of hardcoding 1.8.
                val javacTarget = args.jvmTarget.removePrefix("1.").ifBlank { "8" }
                val javacOpts = mapOf("-source" to javacTarget, "-target" to javacTarget)
                val encodedJavac = encodeJavacOptions(javacOpts)
                options.add("plugin:org.jetbrains.kotlin.kapt3:javacArguments=$encodedJavac")

                compilerArguments.pluginOptions = options.toTypedArray()
            } else {
                // Kapt is what generates the stubs the deferred
                // processor pass runs over: without it no
                // components.json is generated and the build fails
                // later with an obscure error. Fail here, loudly,
                // instead of silently compiling without stubs.
                AixfyLogger.err(
                    "Could not locate kotlin-annotation-processing-embeddable jar on the classpath, so Kapt cannot run. " +
                    "Kapt generates the stubs the annotation processor runs over (it generates components.json). Aborting instead of compiling without it."
                )
                return CompileResult(success = false, exitCode = 1)
            }
        }

        if (args.kaptClasspath.isNotEmpty()) {
            // Stage 2 arguments: compile class files without the
            // Kapt plugin options. Same classpath, jvm-target and
            // language/api versions as stage 1.
            val compileArguments = K2JVMCompilerArguments().apply {
                destination = args.outputDir
                classpath = args.classpath.joinToString(File.pathSeparator)
                jvmTarget = args.jvmTarget
                noStdlib = true
                disableDefaultScriptingPlugin = true
                freeArgs = sourceFiles.map { it.absolutePath }
                if (targetLangVer != null) {
                    languageVersion = targetLangVer
                    apiVersion      = targetLangVer
                }
                applyExtraFlags(this, args.extraFlags)
            }

            // The two stages are independent: stage 1 (kapt,
            // stubs only) writes the stub sources under the kapt
            // dir, stage 2 (plain) writes the class files to the
            // output dir; neither reads the other's output, and
            // both read the same sources and classpath. They used
            // to run back to back, so a warm daemon compile paid
            // two full frontend analyses in series (~45% kapt
            // stubs + ~55% codegen on KtBasic, T3 profile). Run
            // them concurrently — each on its own K2JVMCompiler
            // instance with its own buffering message collector —
            // and replay the buffered messages stage 1 first, so
            // the printed diagnostics and the exit-code choice
            // are exactly what the sequential run produced (a
            // stage-1 failure still wins and is reported first;
            // stage 2's messages are then dropped, as they were
            // when stage 2 never ran). Class and stub bytes are
            // identical to the sequential run (T3 harness, 17
            // parallel runs byte-compared; KtBasic pin).
            AixfyLogger.dbg("Invoking K2JVMCompiler programmatically (Stage 1: Kapt + Stage 2: Code Compilation, in parallel)")
            val kaptCollector = BufferingMessageCollector()
            val codeCollector = BufferingMessageCollector()
            var exitCode1: ExitCode? = null
            var stage1Failure: Throwable? = null
            val kaptThread = Thread {
                try {
                    exitCode1 = K2JVMCompiler().exec(kaptCollector, Services.EMPTY, compilerArguments)
                } catch (t: Throwable) {
                    stage1Failure = t
                }
            }
            kaptThread.name = "aixfy-kapt-stubs"
            kaptThread.start()
            val exitCode2 = try {
                K2JVMCompiler().exec(codeCollector, Services.EMPTY, compileArguments)
            } catch (t: Throwable) {
                kaptThread.join()
                throw t
            }
            kaptThread.join()
            stage1Failure?.let { throw it }
            val kaptExit = exitCode1 ?: ExitCode.INTERNAL_ERROR
            kaptCollector.replay()
            if (kaptExit != ExitCode.OK || kaptCollector.hasErrors()) {
                return CompileResult(success = false, exitCode = kaptExit.code)
            }
            codeCollector.replay()
            return CompileResult(
                success = exitCode2 == ExitCode.OK && !codeCollector.hasErrors(),
                exitCode = exitCode2.code
            )
        } else {
            AixfyLogger.dbg("Invoking K2JVMCompiler programmatically")
            val msgCollector = BufferingMessageCollector()
            val exitCode = K2JVMCompiler().exec(msgCollector, Services.EMPTY, compilerArguments)
            msgCollector.replay()
            return CompileResult(
                success = exitCode == ExitCode.OK && !msgCollector.hasErrors(),
                exitCode = exitCode.code
            )
        }
    }

    /**
     * A MessageCollector that buffers instead of printing, so the
     * two parallel compile stages never interleave their
     * diagnostics: each stage collects into its own instance and
     * the caller replays them in stage order through AixfyLogger,
     * with the same severity routing the direct collector used.
     */
    private class BufferingMessageCollector : MessageCollector {
        private val messages = mutableListOf<Pair<CompilerMessageSeverity, String>>()
        private var errors = false

        override fun clear() {
            messages.clear()
            errors = false
        }

        override fun hasErrors() = errors

        override fun report(
            severity: CompilerMessageSeverity,
            message: String,
            location: CompilerMessageSourceLocation?,
        ) {
            if (severity == CompilerMessageSeverity.ERROR ||
                severity == CompilerMessageSeverity.EXCEPTION
            ) {
                errors = true
            }
            val loc = location?.let { " (${it.path}:${it.line}:${it.column})" } ?: ""
            messages.add(severity to "$message$loc")
        }

        fun replay() {
            for ((severity, full) in messages) {
                when (severity) {
                    CompilerMessageSeverity.ERROR, CompilerMessageSeverity.EXCEPTION ->
                        AixfyLogger.err(full)
                    CompilerMessageSeverity.WARNING, CompilerMessageSeverity.STRONG_WARNING ->
                        AixfyLogger.warn(full)
                    CompilerMessageSeverity.INFO -> AixfyLogger.info(full)
                    else -> AixfyLogger.dbg(full)
                }
            }
        }
    }

    private fun findKaptJar(): File? {
        val cp = System.getProperty("java.class.path") ?: ""
        val paths = cp.split(File.pathSeparator)
        // Prefer the real Kapt jar: the old single-pass match accepted
        // any name containing "kotlin-compiler", and the compiler jar
        // comes first on the classpath, so Kapt silently ran (or failed
        // to run) off the wrong jar. Only fall back to the compiler jar
        // when no annotation-processing jar is on the classpath at all.
        for (path in paths) {
            val file = File(path)
            val name = file.name.lowercase()
            if (file.isFile && (
                name.contains("kotlin-annotation-processing-embeddable") ||
                name.contains("kotlin-annotation-processing.jar")
            )) {
                return file
            }
        }
        for (path in paths) {
            val file = File(path)
            val name = file.name.lowercase()
            if (file.isFile && name.contains("kotlin-compiler")) {
                return file
            }
        }
        try {
            val uri = KotlinCompiler::class.java.protectionDomain.codeSource?.location?.toURI()
            if (uri != null) {
                val file = File(uri)
                if (file.isFile) {
                    return file
                }
            }
        } catch (e: Exception) {
            // fallback
        }
        return null
    }

    /**
     * Applies --flag values to the compiler arguments. K2JVMCompilerArguments
     * has no catch-all for raw kotlinc flags, so the flags the API accepts
     * are mapped onto their fields; anything else is warned about loudly
     * instead of being silently dropped (the old behaviour).
     */
    private fun applyExtraFlags(compilerArgs: K2JVMCompilerArguments, extraFlags: List<String>) {
        for (flag in extraFlags) {
            when {
                flag == "-Xno-param-assertions" -> compilerArgs.noParamAssertions = true
                flag == "-Xno-call-assertions" -> compilerArgs.noCallAssertions = true
                flag == "-Xno-receiver-assertions" -> compilerArgs.noReceiverAssertions = true
                flag.startsWith("-Xjvm-default=") -> compilerArgs.jvmDefault = flag.removePrefix("-Xjvm-default=")
                // -jvm-default is the stable spelling since 2.2;
                // accept it alongside the old experimental -X form.
                flag.startsWith("-jvm-default=") -> compilerArgs.jvmDefault = flag.removePrefix("-jvm-default=")
                else -> AixfyLogger.warn("Ignoring unsupported --flag '$flag' (not a recognised kotlinc flag for AixfyC)")
            }
        }
    }

    private fun encodeJavacOptions(options: Map<String, String>): String {
        val baos = ByteArrayOutputStream()
        val oos = ObjectOutputStream(baos)
        oos.writeInt(options.size)
        for ((k, v) in options) {
            oos.writeUTF(k)
            oos.writeUTF(v)
        }
        oos.close()
        return Base64.getEncoder().encodeToString(baos.toByteArray())
    }
}
