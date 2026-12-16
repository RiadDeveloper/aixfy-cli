package com.riaddeveloper.aixfy.annotationprocessor.helper

import com.riaddeveloper.aixfy.annotationprocessor.util.aixfyBuildClassesDir
import com.riaddeveloper.aixfy.annotationprocessor.util.aixfyEnv

import java.io.File
import java.net.URLClassLoader
import java.nio.file.Paths

// The OptionList classloader: a URLClassLoader (parent = the
// processor's own classloader) over, in order:
//   1. <project>/.AIXFY/build/classes/ (compiled extension classes —
//      this is what makes project-defined OptionList enums loadable
//      in the deferred pass),
//   2. annotations.jar (from AIXFY_ANNOTATIONS_JAR, else
//      $AIXFY_HOME/runtime/annotations.jar — old portable installs:
//      $AIXFY_HOME/lib/appinventor/annotations.jar),
//   3. every entry of AIXFY_DEPENDENCY_CLASSPATH (dependency-jar enums).
// It loads ONLY OptionList enum classes (via loadClass(binaryName) +
// reflective toUnderlyingValue() invocation). Closed by a JVM shutdown
// hook (Windows jar locking).
// Cache: one load per enum per processor run, keyed by canonical name.
//
// K05 (fixed 2026-11-23): @Options with a project-defined Kotlin enum
// works ONLY because of the deferred single javac -proc:only pass over
// kapt stubs with compiled classes on -cp. The old KotlinOptionsEnumRule
// ERROR diagnostic was deleted. Do NOT reintroduce any Kotlin-enum
// rejection — a project-defined Kotlin enum MUST load here.
// K05 residual FIXED 2026-11-27: a getter-only Kotlin property
// whose @Options lives only on the return type now ships WITH a
// helper — the processor recovers the annotation from the compiled
// class's kotlin.Metadata (helper/KotlinMetadata.kt), which kotlinc
// does fill in even though it emits no RuntimeVisibleTypeAnnotations
// for it. The enum itself is still loaded here, exactly as before;
// the fix only recovers WHICH enum the annotation named, from the
// real compiled class — never invented.
internal object Hldr {
    // Stores OptionListData of enums already processed.
    val cache = mutableMapOf<String, OLd>()

    val cl: ClassLoader

    init {
        // Fail with a clear message when the build did not set the env
        // vars, instead of a NullPointerException from Paths.get(null)
        // at class-init time.
        val pr = aixfyEnv("AIXFY_PROJECT_ROOT")
            ?: throw IllegalStateException(
                "AIXFY_PROJECT_ROOT environment variable is not set; the build must set it to the " +
                "extension project directory before running the annotation processor."
            )
        val home = aixfyEnv("AIXFY_HOME")
            ?: throw IllegalStateException(
                "AIXFY_HOME environment variable is not set; the build must set it to the Aixfy " +
                "installation directory before running the annotation processor."
            )
        val clsDir = aixfyBuildClassesDir(pr)
        // annotations.jar lives at runtime/annotations.jar under the
        // install root (new layout); there is no runtime.jar at all,
        // so the old runtime.jar URL was dead and is dropped, not
        // re-pointed — the runtime classes are already visible
        // through the parent classloader (AndroidRuntime.jar is on
        // javac's classpath).
        //
        // The build passes the resolved path as
        // AIXFY_ANNOTATIONS_JAR (see FileService.AnnotationsJarEnv).
        // The fallback below is only for a direct processor run with
        // the env var unset: runtime/annotations.jar first, then the
        // old portable-layout lib/appinventor/annotations.jar. A
        // missing jar is harmless here: a URLClassLoader tolerates
        // it, and every class in annotations.jar is also in
        // aixfy-processor.jar, which the parent classloader already
        // provides (the loader below only ever loads OptionList
        // enums). The fallback matters only if a future
        // annotations.jar class is NOT in the processor jar.
        val annJars = aixfyEnv("AIXFY_ANNOTATIONS_JAR")
            ?.takeIf { it.isNotBlank() }
            ?.let { listOf(Paths.get(it)) }
            ?: listOf(
                Paths.get(home, "runtime", "annotations.jar"),
                // Old portable-layout location, kept as a second
                // fallback so an unmigrated install still resolves.
                Paths.get(home, "lib", "appinventor", "annotations.jar")
            )

        val urls = mutableListOf(clsDir.toUri().toURL())
        urls += annJars.map { it.toUri().toURL() }

        // The jars the extension compiles against, passed by the build as
        // AIXFY_DEPENDENCY_CLASSPATH (OS path-separator joined). An
        // OptionList enum may come from a dependency instead of the
        // project's own sources — without these jars it fails to load.
        val depCp = aixfyEnv("AIXFY_DEPENDENCY_CLASSPATH")
        if (!depCp.isNullOrBlank()) {
            for (part in depCp.split(File.pathSeparator)) {
                if (part.isNotBlank()) {
                    urls += Paths.get(part).toUri().toURL()
                }
            }
        }

        cl = URLClassLoader(
            urls.toTypedArray(),
            Hldr::class.java.classLoader
        )

        // An open URLClassLoader keeps its jars locked on Windows, so they
        // cannot be deleted or replaced while the compiler JVM lives.
        // Close it when the JVM exits.
        Runtime.getRuntime().addShutdownHook(Thread {
            try {
                (cl as? URLClassLoader)?.close()
            } catch (_: Exception) {
                // Nothing useful to do at shutdown.
            }
        })
    }
}
