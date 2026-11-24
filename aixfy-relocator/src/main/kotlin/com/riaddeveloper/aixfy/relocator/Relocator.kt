package com.riaddeveloper.aixfy.relocator

import org.objectweb.asm.ClassReader
import org.objectweb.asm.ClassWriter
import org.objectweb.asm.commons.ClassRemapper
import org.objectweb.asm.commons.Remapper
import java.io.File
import java.nio.file.AtomicMoveNotSupportedException
import java.nio.file.Files
import java.nio.file.StandardCopyOption
import java.util.jar.JarEntry
import java.util.zip.ZipOutputStream
import kotlin.system.exitProcess

/**
 * Aixfy relocator — renames ("shades") bundled library classes under the
 * extension's own package, so two extensions shipping the same library
 * can never clash at runtime.
 *
 * Usage: java -jar aixfy-relocator.jar <input.jar> <output.jar> <spec.txt>
 *
 * The spec file has one directive per line:
 *   prefix <pkg/path>/repacked/   the prefix relocated classes move under
 *   class <internal-name>         e.g. class com/google/gson/Gson
 *   field <owner> <name> <new>    R-field renames (for resource libraries)
 *   keep-string <value>           string constants that must NOT be rewritten
 *
 * How it works: every .class entry is run through ASM's ClassRemapper,
 * which rewrites the constant pool (class names, descriptors, method
 * references, invokedynamic, annotations, signatures) and renames the
 * entry itself. String constants naming a moved class are rewritten too,
 * in the internal (com/google/gson/Gson), descriptor
 * (Lcom/google/gson/Gson; — as it appears in Kotlin @Metadata) and
 * dotted (com.google.gson.Gson) forms, so reflection keeps working.
 * META-INF/services files get their provider class names rewritten and
 * are renamed to the new interface name. Everything else is copied
 * verbatim, with entry timestamps preserved (reproducible builds).
 *
 * This is a clean-room implementation of the relocation technique: the
 * mechanism (ASM remapping + a text spec) is standard practice, and no
 * code from any other extension builder was used.
 */
data class RelocationSpec(
    val prefix: String,
    val classes: Set<String>,
    val fields: Map<String, String>,
    val keepStrings: Set<String>,
) {
    /** Package paths (with trailing slash) that contain relocated classes. */
    val packages: Set<String> =
        classes.map { it.substringBeforeLast('/', "") + "/" }.toSet()
}

fun parseSpec(file: File): RelocationSpec {
    var prefix = ""
    var prefixLine = -1
    val classes = sortedSetOf<String>()
    val fields = sortedMapOf<String, String>()
    val keepStrings = sortedSetOf<String>()
    for ((lineNo, raw) in file.readLines().withIndex()) {
        val line = raw.trim()
        if (line.isEmpty() || line.startsWith("#")) continue
        val parts = line.split("\\s+".toRegex())
        when (parts[0]) {
            "prefix" -> {
                require(parts.size == 2) { "relocation spec line ${lineNo + 1}: 'prefix' needs exactly one value" }
                require(prefix.isEmpty()) { "relocation spec line ${lineNo + 1}: duplicate 'prefix' line (first one is on line $prefixLine)" }
                prefix = parts[1]
                prefixLine = lineNo + 1
            }
            "class" -> {
                require(parts.size == 2) { "relocation spec line ${lineNo + 1}: 'class' needs exactly one class name" }
                classes.add(parts[1])
            }
            "field" -> {
                require(parts.size == 4) { "relocation spec line ${lineNo + 1}: 'field' needs '<owner> <name> <new-name>'" }
                fields["${parts[1]}.${parts[2]}"] = parts[3]
            }
            "keep-string" -> {
                require(parts.size > 1) { "relocation spec line ${lineNo + 1}: 'keep-string' needs a value" }
                // Keep the value's exact whitespace: splitting on \s+
                // and re-joining with single spaces used to collapse
                // "a  b" into "a b", so the keep never matched the
                // original constant. Take everything after the
                // directive word and its separator whitespace, verbatim.
                keepStrings.add(line.removePrefix("keep-string").dropWhile { it == ' ' || it == '\t' })
            }
            else -> throw IllegalArgumentException(
                "relocation spec line ${lineNo + 1}: unknown directive '${parts[0]}' (expected prefix, class, field or keep-string)"
            )
        }
    }
    require(prefix.isNotEmpty()) { "relocation spec has no prefix line" }
    require(prefix.endsWith("/")) {
        "relocation spec line $prefixLine: 'prefix' must end with '/' (got '$prefix'), or relocated names come out mangled (e.g. com/example/repackedcom/foo/Bar)"
    }
    return RelocationSpec(prefix, classes, fields, keepStrings)
}

class RelocationRemapper(private val spec: RelocationSpec) : Remapper() {
    // One precompiled boundary pattern per relocated class, in both
    // spellings (internal and dotted): replaceOnBoundaries used to
    // recompile a Pattern on every call — once per string constant
    // per relocated class, millions of compilations on a large jar.
    private val stringReplacements: List<Pair<java.util.regex.Pattern, String>> =
        spec.classes.flatMap { cls ->
            listOf(
                // Descriptor form, as it appears in Kotlin @Metadata (d2)
                // strings and in generic signatures: "L<cls>;" or
                // "L<cls><...". boundaryPattern's lookbehind treats the
                // leading 'L' as part of a longer identifier, so plain
                // descriptor occurrences were never rewritten — ProGuard
                // then failed on the stale names in the metadata
                // (GrpcClient, 2026-11-22: 6 surviving io.grpc refs).
                // The lookahead requires ';' or '<' right after the
                // name, so a longer name (L.../Barista when relocating
                // .../Bar) still never matches. Descriptor first: once
                // rewritten, the internal pattern cannot double-rewrite
                // it (its lookbehind rejects the '/' before the name).
                descriptorPattern(cls) to "L" + spec.prefix + cls,
                boundaryPattern(cls) to spec.prefix + cls,
                boundaryPattern(cls.replace('/', '.')) to (spec.prefix + cls).replace('/', '.')
            )
        }

    override fun map(internalName: String): String {
        return if (spec.classes.contains(internalName)) spec.prefix + internalName else internalName
    }

    override fun mapFieldName(owner: String, name: String, descriptor: String): String {
        return spec.fields["$owner.$name"] ?: name
    }

    override fun mapValue(value: Any): Any {
        // Non-string constants (class literals, method handles, constant
        // dynamics) must go through the base remapper, or LDC
        // `SomeClass.class` arguments — e.g. getAnnotation(X.class) and
        // the $assertionsDisabled checks — would keep their old names.
        if (value !is String) return super.mapValue(value)
        if (spec.keepStrings.contains(value)) return value
        if (!value.contains('/') && !value.contains('.')) return value
        var out: String = value
        for ((pattern, replacement) in stringReplacements) {
            out = replaceOnBoundaries(out, pattern, replacement)
        }
        return out
    }
}

/**
 * The token-boundary pattern for [from]: a match counts when it is
 * exact, or followed by a separator ('$', '/', '.', ';', ... — anything
 * that cannot continue an identifier), and preceded by the start or a
 * separator (never a letter/digit/_/$/'/'/'.', or the match would be
 * a suffix of a longer name). An occurrence that is part of a longer
 * identifier (com/foo/Barista when relocating com/foo/Bar) must NOT
 * be rewritten.
 */
private fun boundaryPattern(from: String): java.util.regex.Pattern {
    return java.util.regex.Pattern.compile(
        "(?<![A-Za-z0-9_\$/.])" + java.util.regex.Pattern.quote(from) + "(?![A-Za-z0-9_])"
    )
}

/**
 * The descriptor-form pattern for [from]: `L<from>` followed by `;`
 * (plain descriptor, e.g. `Lcom/foo/Bar;`) or `<` (generic arguments,
 * e.g. `Ljava/util/List<Lcom/foo/Bar;>;`), as they appear in Kotlin
 * @Metadata d2 strings and in generic signatures. The `L` is part of
 * the match so the boundary lookbehind sees the character *before*
 * the descriptor, not the `L` itself.
 */
private fun descriptorPattern(from: String): java.util.regex.Pattern {
    return java.util.regex.Pattern.compile(
        "(?<![A-Za-z0-9_\$/.])L" + java.util.regex.Pattern.quote(from) + "(?=[;<])"
    )
}

/**
 * Replaces every occurrence of a token-boundary match of [pattern] in
 * [value] with [to] (see [boundaryPattern]).
 */
private fun replaceOnBoundaries(value: String, pattern: java.util.regex.Pattern, to: String): String {
    return pattern.matcher(value).replaceAll(java.util.regex.Matcher.quoteReplacement(to))
}

fun relocate(input: File, output: File, spec: RelocationSpec) {
    require(input.canonicalFile != output.canonicalFile) {
        "relocator: input and output must be different files ($input)"
    }
    // Write to a temp file in the output directory and move it into
    // place only on success: writing straight to the output used to
    // leave a partial jar behind when a later entry failed (a corrupt
    // class halfway through the jar), and a caller that only checks
    // the file exists could mistake it for a finished artifact. The
    // temp file lives next to the output, so the move stays on one
    // filesystem; a failed run deletes the temp file and leaves no
    // output at all.
    val parent = output.absoluteFile.parentFile
    parent.mkdirs()
    val tmp = Files.createTempFile(parent.toPath(), ".${output.name}.", ".tmp")
    try {
        relocateToTemp(input, tmp.toFile(), spec)
        try {
            Files.move(tmp, output.toPath(), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING)
        } catch (e: AtomicMoveNotSupportedException) {
            Files.move(tmp, output.toPath(), StandardCopyOption.REPLACE_EXISTING)
        }
    } catch (e: Exception) {
        Files.deleteIfExists(tmp)
        throw e
    }
}

private fun relocateToTemp(input: File, output: File, spec: RelocationSpec) {
    val remapper = RelocationRemapper(spec)
    // JarFile (not JarInputStream): entry comments and the central
    // directory's extra data are NOT in the local file headers a
    // streaming reader sees, so a JarInputStream-based copy silently
    // dropped every entry comment. JarFile reads the central
    // directory, so method/extra/comment/time all survive verbatim.
    // verify = false: never reject an input jar over signatures.
    java.util.jar.JarFile(input, false).use { jin ->
        // Plain ZipOutputStream, not JarOutputStream: JarOutputStream
        // unconditionally prepends a 4-byte 0xCAFE marker to every
        // entry's extra field (even entries that had none), so the
        // output could never be byte-identical to the input. A jar
        // is a zip; ZipOutputStream writes method/extra/comment/time
        // exactly as set, and nothing else.
        ZipOutputStream(output.outputStream().buffered()).use { jout ->
            // A jar may contain the same entry twice; emitting it twice
            // makes D8/javac fail or silently pick one. Keep the first.
            val writtenEntries = HashSet<String>()
            for (entry in jin.entries()) {
                val name = entry.name
                val outName = remapEntryName(name, spec)
                if (!writtenEntries.add(outName)) {
                    System.err.println("warning: duplicate jar entry '$outName' skipped")
                    continue
                }
                // Read the bytes first: a STORED entry needs its
                // size/crc set on the JarEntry before putNextEntry,
                // and non-class entries keep the input's compression
                // method, extra data and comment (the old code dropped
                // all three, so "copied verbatim" was a lie).
                val bytes = jin.getInputStream(entry).readBytes()
                val isTransformed = name.endsWith(".class") || name.startsWith("META-INF/services/")
                val outEntry = JarEntry(outName).apply {
                    time = entry.time // preserve timestamps
                    extra = entry.extra
                    comment = entry.comment
                    if (!isTransformed && entry.method == JarEntry.STORED) {
                        method = JarEntry.STORED
                        size = bytes.size.toLong()
                        compressedSize = bytes.size.toLong()
                        crc = java.util.zip.CRC32().apply { update(bytes) }.value
                    } else {
                        method = JarEntry.DEFLATED
                    }
                }
                jout.putNextEntry(outEntry)
                when {
                    name.endsWith(".class") -> {
                        val cr = ClassReader(bytes)
                        // Fresh constant pool (no reader): passing the
                        // reader would copy its whole pool, leaving the
                        // original class names in the output as dead
                        // entries. The remapper rewrites every live
                        // reference, including frames, signatures and
                        // annotation values.
                        val cw = ClassWriter(0)
                        cr.accept(ClassRemapper(cw, remapper), 0)
                        jout.write(cw.toByteArray())
                    }
                    name.startsWith("META-INF/services/") -> {
                        // A UTF-8 BOM at the start of the file is not
                        // whitespace: String.trim() leaves U+FEFF in
                        // place, so the first provider line never
                        // matched a relocated class and was silently
                        // left under its old name (while the entry
                        // itself was renamed). Strip the BOM first —
                        // it is nonstandard in a services file, and
                        // dropping it makes the output loadable.
                        val text = String(bytes, Charsets.UTF_8).removePrefix("\uFEFF")
                        val rewritten = text
                            .lines()
                            .joinToString("\n") { line ->
                                val trimmed = line.trim()
                                if (trimmed.isEmpty() || trimmed.startsWith("#")) {
                                    line
                                } else {
                                    remapServiceName(trimmed, spec)
                                }
                            }
                        jout.write(rewritten.toByteArray(Charsets.UTF_8))
                    }
                    else -> jout.write(bytes)
                }
                jout.closeEntry()
            }
        }
    }
}

/** Renames a jar entry: relocated classes move under the prefix, the
 * META-INF/services file of a relocated interface is renamed to the new
 * interface name, and a directory that holds only relocated classes
 * moves with them. Everything else keeps its name. */
fun remapEntryName(name: String, spec: RelocationSpec): String {
    // A multi-release entry (META-INF/versions/<n>/...) carries the
    // version prefix in front of the class path: remap the remainder
    // and reattach the prefix. Without this the entry kept its old
    // path while its bytes were already renamed to the new class
    // name, so the runtime could never find the versioned class.
    val versionsPrefix = Regex("^META-INF/versions/[^/]+/").find(name)?.value
    if (versionsPrefix != null) {
        val rest = name.removePrefix(versionsPrefix)
        val remapped = remapEntryName(rest, spec)
        return if (remapped == rest) name else versionsPrefix + remapped
    }
    if (name.endsWith(".class")) {
        val internal = name.removeSuffix(".class")
        if (spec.classes.contains(internal)) return spec.prefix + name
        return name
    }
    if (name.startsWith("META-INF/services/")) {
        val iface = name.removePrefix("META-INF/services/")
        val relocated = remapDottedName(iface, spec)
        if (relocated != iface) return "META-INF/services/$relocated"
        return name
    }
    if (name.endsWith("/")) {
        val dir = name.removeSuffix("/")
        if (spec.packages.contains("$dir/")) return spec.prefix + name
        return name
    }
    return name
}

/** Rewrites a dotted class name (service provider, service interface)
 * to its relocated form, or returns it unchanged. */
fun remapDottedName(dotted: String, spec: RelocationSpec): String {
    val internal = dotted.replace('.', '/')
    return if (spec.classes.contains(internal)) (spec.prefix + internal).replace('/', '.') else dotted
}

fun remapServiceName(name: String, spec: RelocationSpec): String {
    return remapDottedName(name, spec)
}

fun main(args: Array<String>) {
    // Token gate FIRST: this jar only runs under the aixfy CLI.
    try {
        TokenGate.requireValidToken()
    } catch (e: IllegalStateException) {
        System.err.println(e.message)
        exitProcess(1)
    }
    if (args.size != 3) {
        System.err.println("Usage: relocator.jar <input.jar> <output.jar> <spec.txt>")
        exitProcess(2)
    }
    try {
        val spec = parseSpec(File(args[2]))
        relocate(File(args[0]), File(args[1]), spec)
    } catch (e: Exception) {
        System.err.println("relocator: ${e.message}")
        exitProcess(1)
    }
}
