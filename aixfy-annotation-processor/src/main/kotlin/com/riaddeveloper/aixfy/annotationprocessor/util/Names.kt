package com.riaddeveloper.aixfy.annotationprocessor.util

import java.util.regex.Pattern

// Naming-convention regexes — copied verbatim, quirks included:
// matched with .find(), not a full match (the ^…$ anchors make that
// equivalent in practice, but keep .find()).
fun camel(t: String): Boolean =
    Pattern.compile("""^[a-z]([A-Z0-9]*[a-z][a-z0-9]*[A-Z]|[a-z0-9]*[A-Z][A-Z0-9]*[a-z])?[A-Za-z0-9]*$""")
        .matcher(t).find()

fun pasc(t: String): Boolean =
    Pattern.compile("""^[A-Z]([A-Z0-9]*[a-z][a-z0-9]*[A-Z]|[a-z0-9]*[A-Z][A-Z0-9]*[a-z])?[A-Za-z0-9]*$""")
        .matcher(t).find()
