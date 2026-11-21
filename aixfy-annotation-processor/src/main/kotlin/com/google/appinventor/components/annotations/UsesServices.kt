package com.google.appinventor.components.annotations

import com.google.appinventor.components.annotations.androidmanifest.ServiceElement

/**
 * Annotation to indicate services used by a component, copied
 * field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/UsesServices.java
 * in appinventor-sources). Class-level and method-level (the
 * method form is the conditional, per-block form). Rendered to
 * `<service>` XML strings in the `"services"` build-info key.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS, AnnotationTarget.FUNCTION)
annotation class UsesServices(
    val services: Array<ServiceElement>
)
