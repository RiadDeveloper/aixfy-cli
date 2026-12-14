package com.riaddeveloper.aixfy.annotationprocessor.util

// Per-request environment for the warm javac daemon.
//
// The processor reads its inputs (project root, dependency
// classpath, ...) from AIXFY_* environment variables, which a cold
// javac spawn gets from the build. A warm daemon JVM cannot change
// its environment per request, so the daemon instead sets
// `aixfy.env.<NAME>` system properties from the request's env
// sidecar file before each pass and clears them after (see
// AixfyJavacDaemon). A property that is present wins over the
// process environment — including an empty value, which means
// "explicitly unset for this request" (the daemon's spawn-time
// environment may carry another project's values and must never
// leak into a later project's processor run). With no property
// set (cold spawn, one-shot), the environment is read exactly as
// before.
fun aixfyEnv(name: String): String? {
    val prop = System.getProperty("aixfy.env.$name")
    if (prop != null) {
        return prop.takeIf { it.isNotEmpty() }
    }
    return System.getenv(name)
}
