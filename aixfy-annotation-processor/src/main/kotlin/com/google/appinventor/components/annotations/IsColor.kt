package com.google.appinventor.components.annotations

/**
 * Marker annotation: the annotated parameter (or method) is a color.
 * MIT nb207's IsColor carries no elements — it is an empty marker —
 * so the processor treats presence as the signal and emits
 * `"isColor": true` in components.json (a boolean: Go parses that
 * field strictly as bool).
 */
@Retention(AnnotationRetention.RUNTIME)
@Target(AnnotationTarget.VALUE_PARAMETER, AnnotationTarget.FUNCTION)
annotation class IsColor
