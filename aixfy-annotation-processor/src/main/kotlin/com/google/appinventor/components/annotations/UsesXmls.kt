package com.google.appinventor.components.annotations

/**
 * Annotation to indicate XML resource files required by a
 * component, copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/UsesXmls.java
 * in appinventor-sources). Each element renders to one
 * `"dir/name:content"` string in the `"xmls"` build-info key,
 * exactly the way MIT's ComponentProcessor renders it — the same
 * shape aixfy's `xmls:` config entries already produce, so the
 * two paths merge (deduped) into one array.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS)
annotation class UsesXmls(
    val xmls: Array<XmlElement>
)
