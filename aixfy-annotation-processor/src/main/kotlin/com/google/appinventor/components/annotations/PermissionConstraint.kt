package com.google.appinventor.components.annotations

/**
 * A constraint on one permission (for example a maximum SDK
 * version), copied field-for-field from MIT's own annotation
 * (appinventor/components/src/com/google/appinventor/components/annotations/PermissionConstraint.java
 * in appinventor-sources). MIT renders it into the
 * `"permissionConstraints"` object as
 * `{ "maxSdkVersion": <n>, "usesPermissionFlags": "<flags>" }`,
 * omitting each field when unset (`maxSdkVersion` only when > 0,
 * flags only when non-empty), and omits the whole key when a
 * component has no constraints.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.CLASS, AnnotationTarget.FUNCTION)
annotation class PermissionConstraint(
    val name: String,
    val maxSdkVersion: Int = -1,
    val usesPermissionFlags: String = ""
)
