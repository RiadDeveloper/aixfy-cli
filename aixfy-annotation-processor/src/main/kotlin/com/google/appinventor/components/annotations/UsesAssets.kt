package com.google.appinventor.components.annotations

/**
 * Annotation to indicate asset files required by a component,
 * copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/UsesAssets.java
 * in appinventor-sources). The file names go into the `"assets"`
 * build-info key (merged with the `assets:` list from aixfy.yml,
 * deduped); the files themselves live under the project's
 * `assets/` directory and are staged into the `.aix` at
 * `assets/<name>`, the directory MIT's build server copies
 * extension assets from. A listed file that is not there fails
 * the build loudly.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class UsesAssets(
    val fileNames: String = ""
)
