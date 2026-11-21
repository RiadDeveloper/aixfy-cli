package com.google.appinventor.components.annotations

/**
 * Annotation to indicate Android permissions required by a
 * component, copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/UsesPermissions.java
 * in appinventor-sources). Class-level and method-level (the
 * method form is the conditional, per-block form): at class level
 * MIT gathers `permissionNames()` (comma-split), `value()` and
 * every constraint's `name()` into the `"permissions"` build-info
 * key, with the constraints themselves under
 * `"permissionConstraints"`; at method level MIT gathers only
 * `value()` + constraints into the `"conditionals"` object —
 * `permissionNames()` is ignored there, and aixfy mirrors that.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS, AnnotationTarget.FUNCTION)
annotation class UsesPermissions(
    val permissionNames: String = "",
    val value: Array<String> = [],
    val constraints: Array<PermissionConstraint> = []
)
