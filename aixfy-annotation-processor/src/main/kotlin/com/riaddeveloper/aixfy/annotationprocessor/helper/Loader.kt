package com.riaddeveloper.aixfy.annotationprocessor.helper

import java.io.File
import java.net.URLClassLoader
import java.nio.file.Paths

// The OptionList classloader: a URLClassLoader (parent = the
// processor's own classloader) over, in order:
//   1. <project>/.AIXFY/build/classes/ (compiled extension classes —
//      this is what makes project-defined OptionList enums loadable
//      in the deferred pass),
//   2. annotations.jar (from AIXFY_ANNOTATIONS_JAR, else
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
// K05 residual (bounded, verified live 2026-11-23): a getter-only
// Kotlin property whose @Options lives only on the return type still
// ships WITHOUT a helper — kapt drops the return-type @Options from
// the stub AND kotlinc emits no RuntimeVisibleTypeAnnotations for it
// in the class file, so neither the stub pass nor a reflection
// fallback can see it. Do NOT "fix" it by inventing a helper from
// somewhere else.
internal object Hldr {
    // Stores OptionListData of enums already processed.
    val cache = mutableMapOf<String, OLd>()

    val cl: ClassLoader

    init {
        // Fail with a clear message when the build did not set the env
        // vars, instead of a NullPointerException from Paths.get(null)
        // at class-init time.
        val pr = System.getenv("AIXFY_PROJECT_ROOT")
            ?: throw IllegalStateException(
                "AIXFY_PROJECT_ROOT environment variable is not set; the build must set it to the " +
                "extension project directory before running the annotation processor."
            )
        val home = System.getenv("AIXFY_HOME")
            ?: throw IllegalStateException(
                "AIXFY_HOME environment variable is not set; the build must set it to the Aixfy " +
                "installation directory before running the annotation processor."
            )
        val clsDir = Paths.get(pr, ".AIXFY", "build", "classes")
        // The jars live in lib/appinventor/, not libs/: there is no
        // libs/ directory anywhere, and no runtime.jar at all, so the
        // old URLs were dead. annotations.jar is the one that exists;
        // the runtime.jar entry is dropped, not re-pointed — the
        // runtime classes are already visible through the parent
        // classloader (AndroidRuntime.jar is on javac's classpath).
        //
        // The build passes the resolved path as
        // AIXFY_ANNOTATIONS_JAR. AIXFY_HOME is the per-user DATA dir
        // in a non-portable install, so "$AIXFY_HOME/lib/..." does
        // NOT exist there (the tool jars sit at the data dir's top
        // level instead) — the old lookup silently pointed at a
        // missing jar. It was harmless: a URLClassLoader tolerates a
        // missing jar, and every class in annotations.jar is also in
        // aixfy-processor.jar, which the parent classloader already
        // provides (the loader below only ever loads OptionList
        // enums). It is still fixed here, so a future annotations.jar
        // class that is NOT in the processor jar does not break
        // non-portable installs. The fallback keeps old builds
        // working when the env var is unset.
        val annJar = System.getenv("AIXFY_ANNOTATIONS_JAR")
            ?.takeIf { it.isNotBlank() }
            ?.let { Paths.get(it) }
            ?: Paths.get(home, "lib", "appinventor", "annotations.jar")

        val urls = mutableListOf(
            clsDir.toUri().toURL(),
            annJar.toUri().toURL()
        )

        // The jars the extension compiles against, passed by the build as
        // AIXFY_DEPENDENCY_CLASSPATH (OS path-separator joined). An
        // OptionList enum may come from a dependency instead of the
        // project's own sources — without these jars it fails to load.
        val depCp = System.getenv("AIXFY_DEPENDENCY_CLASSPATH")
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
