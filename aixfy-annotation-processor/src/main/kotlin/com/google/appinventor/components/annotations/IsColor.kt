package com.google.appinventor.components.annotations

/**
 * Marker annotation: the annotated parameter (or method) is a color.
 * MIT nb207's IsColor carries no elements — it is an empty marker —
 * so the processor treats presence as the signal and uses white as
 * the default color value in components.json.
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.VALUE_PARAMETER, AnnotationTarget.FUNCTION)
annotation class IsColor
