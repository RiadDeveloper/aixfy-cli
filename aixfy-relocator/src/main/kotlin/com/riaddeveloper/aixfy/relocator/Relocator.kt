package com.riaddeveloper.aixfy.relocator

import org.objectweb.asm.ClassReader
import org.objectweb.asm.ClassWriter
import org.objectweb.asm.commons.ClassRemapper
import org.objectweb.asm.commons.Remapper
import java.io.File
import java.util.jar.JarEntry
import java.util.jar.JarInputStream
import java.util.jar.JarOutputStream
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
 * in both the internal (com/google/gson/Gson) and the dotted
 * (com.google.gson.Gson) form, so reflection keeps working.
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
                keepStrings.add(parts.drop(1).joinToString(" "))
            }
            else -> throw IllegalArgumentException(
                "relocation spec line ${lineNo + 1}: unknown directive '${parts[0]}' (expected prefix, class, field or keep-string)"
            )
        }
    }
    require(prefix.isNotEmpty()) { "relocation spec has no prefix line" }
    return RelocationSpec(prefix, classes, fields, keepStrings)
}

class RelocationRemapper(private val spec: RelocationSpec) : Remapper() {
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
        for (cls in spec.classes) {
            if (out.contains(cls)) {
                out = out.replace(cls, spec.prefix + cls)
            }
            val dotted = cls.replace('/', '.')
            if (out.contains(dotted)) {
                out = out.replace(dotted, (spec.prefix + cls).replace('/', '.'))
            }
        }
        return out
    }
}

fun relocate(input: File, output: File, spec: RelocationSpec) {
    require(input.canonicalFile != output.canonicalFile) {
        "relocator: input and output must be different files ($input)"
    }
    output.parentFile?.mkdirs()
    val remapper = RelocationRemapper(spec)
    JarInputStream(input.inputStream().buffered()).use { jin ->
        JarOutputStream(output.outputStream().buffered()).use { jout ->
            // A jar may contain the same entry twice; emitting it twice
            // makes D8/javac fail or silently pick one. Keep the first.
            val writtenEntries = HashSet<String>()
            var entry = jin.nextJarEntry
            while (entry != null) {
                val name = entry.name
                val outName = remapEntryName(name, spec)
                if (!writtenEntries.add(outName)) {
                    System.err.println("warning: duplicate jar entry '$outName' skipped")
                    entry = jin.nextJarEntry
                    continue
                }
                val outEntry = JarEntry(outName)
                outEntry.time = entry.time // preserve timestamps
                jout.putNextEntry(outEntry)
                val bytes = jin.readBytes()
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
                        val rewritten = String(bytes, Charsets.UTF_8)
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
                entry = jin.nextJarEntry
            }
        }
    }
}

/** Renames a jar entry: relocated classes move under the prefix, the
 * META-INF/services file of a relocated interface is renamed to the new
 * interface name, and a directory that holds only relocated classes
 * moves with them. Everything else keeps its name. */
fun remapEntryName(name: String, spec: RelocationSpec): String {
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
