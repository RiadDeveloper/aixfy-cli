package com.riaddeveloper.aixfy.xtendcompiler

import org.apache.log4j.ConsoleAppender
import org.apache.log4j.Logger
import org.apache.log4j.PatternLayout
import org.eclipse.xtend.core.XtendInjectorSingleton
import org.eclipse.xtend.core.compiler.batch.XtendBatchCompiler
import org.eclipse.xtend.core.macro.AnnotationProcessor
import org.eclipse.xtext.diagnostics.Severity
import org.eclipse.xtext.validation.Issue

/**
 * AixfyXtendDriver — the engine driver. Owns the Xtend compiler's
 * entry point: same Guice wiring Eclipse's batch Main uses
 * (XtendInjectorSingleton.INJECTOR), same compiler (XtendBatchCompiler),
 * but the failure signal is ours. Main exits 1 only when compile()
 * returns false, and compile() can return true while ERROR issues were
 * reported (a missing xbase.lib logs errors yet exits 0 with no
 * output) — so this subclass counts ERROR issues in reportIssues and
 * fails the run when any were reported, even if compile() said true.
 * Warnings never fail a build; only ERROR does.
 */
object AixfyXtendDriver {
    private const val ENGINE = "2.38.0"

    /**
     * Distinct from a compile failure (1): the engine itself
     * threw. The daemon maps this to an ERROR reply so the
     * client falls back to a cold compile (the same treatment
     * every other tool's daemon gives an unexpected exception);
     * the cold main maps it back to exit 1, so cold behaviour
     * is unchanged. Returning 1 here — the old shape — made a
     * daemon engine crash indistinguishable from a real
     * compile error, and the build failed with no cold retry.
     */
    const val ENGINE_FAILURE = -1

    // The engine reports issues through log4j. A ConsoleAppender
    // binds System.err when it is created — in the daemon that is
    // the FIRST compile's capture stream, closed when that
    // compile ends, so every later compile's issue details were
    // written into a dead stream and the build showed only
    // "Xtend compilation failed with N error(s)" with no file,
    // line or message. Rebind a fresh appender on every run:
    // the daemon is single-threaded and the cold path runs once
    // per JVM, so replacing (never adding) cannot duplicate.
    private fun rebindLogging() {
        val root = Logger.getRootLogger()
        root.removeAllAppenders()
        val appender = ConsoleAppender(
            PatternLayout("%r [%t] %-5p %c %x - %m%n"),
            ConsoleAppender.SYSTEM_ERR,
        )
        appender.activateOptions()
        root.addAppender(appender)
    }

    private class CountingCompiler : XtendBatchCompiler() {
        var errors = 0
            private set

        override fun reportIssues(issues: Iterable<Issue>) {
            super.reportIssues(issues)
            errors += issues.count { it.severity == Severity.ERROR }
        }
    }

    fun run(a: XtendCompilerArgs): Int {
        rebindLogging()
        AixfyXtendLogger.verbose = a.verbose
        AixfyXtendLogger.dbg("AixfyXtend 1.0.0 starting (engine $ENGINE)")
        // Explicit setter calls, not Kotlin property syntax: the
        // compiler declares protected fields with the same names as
        // its public setters, and Kotlin resolves property access to
        // the (inaccessible) field instead of the setter.
        val c = XtendInjectorSingleton.INJECTOR.getInstance(CountingCompiler::class.java)
        if (a.classpath.isNotEmpty()) c.setClassPath(a.classpath)
        c.setOutputPath(a.outputDir)
        c.setFileEncoding(a.encoding)
        // Source roots are one path-separator-joined string, exactly
        // as Eclipse's Main builds it from its positional args:
        // getSourcePathDirectories() derives a fresh list from that
        // string on every call, so adding to the list is a no-op.
        c.setSourcePath(a.sources.joinToString(java.io.File.pathSeparator))
        c.setVerbose(a.verbose)
        if (a.javaSourceVersion.isNotEmpty()) c.setJavaSourceVersion(a.javaSourceVersion)
        if (a.tempDir.isNotEmpty()) c.setTempDirectory(a.tempDir)
        if (a.noSuppressWarnings) c.setGenerateSyntheticSuppressWarnings(false)
        if (a.noUseXbaseGenerated) c.setUseXbaseGenerated(false)
        if (a.generateGeneratedAnnotation) c.setGenerateGeneratedAnnotation(true)
        if (a.includeDateInGeneratedAnnotation) c.setIncludeDateInGeneratedAnnotation(true)
        if (a.generatedAnnotationComment.isNotEmpty()) c.setGeneratedAnnotationComment(a.generatedAnnotationComment)
        if (a.useCurrentClassLoader) c.setUseCurrentClassLoaderAsParent(true)
        if (a.writeTraceFiles) c.setWriteTraceFiles(true)
        AixfyXtendLogger.dbg("  Output dir : ${a.outputDir}")
        AixfyXtendLogger.dbg("  Sources    : ${a.sources}")
        val ok = try {
            c.compile()
        } catch (t: Throwable) {
            AixfyXtendLogger.err("Xtend compiler failed: ${t.message ?: t.javaClass.name}")
            return ENGINE_FAILURE
        }
        if (!ok || c.errors > 0) {
            if (c.errors > 0) AixfyXtendLogger.err("Xtend compilation failed with ${c.errors} error(s)")
            return 1
        }
        XtendInjectorSingleton.INJECTOR
            .getInstance(AnnotationProcessor.CancellationObserver::class.java).stop()
        return 0
    }
}
