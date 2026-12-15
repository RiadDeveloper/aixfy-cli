// The kotlin.Metadata JVM interface uses SHORT member names
// (k/mv/bv/d1/d2/xi/xs/pn); the Kotlin-facing long names
// (kind/metadataVersion/...) are only aliases in the stdlib source.
// The proxy below must answer the short names, and the class-file
// parser must read the short member names too.
@file:Suppress("DEPRECATION", "DEPRECATION_ERROR")

package com.riaddeveloper.aixfy.annotationprocessor.helper

import com.riaddeveloper.aixfy.annotationprocessor.util.bn
import kotlinx.metadata.KmAnnotation
import kotlinx.metadata.KmAnnotationArgument
import kotlinx.metadata.KmClass
import kotlinx.metadata.KmExtensionType
import kotlinx.metadata.KmType
import kotlinx.metadata.KmTypeExtensionVisitor
import kotlinx.metadata.KmTypeVisitor
import kotlinx.metadata.jvm.JvmTypeExtensionVisitor
import kotlinx.metadata.jvm.KotlinClassMetadata
import java.lang.reflect.Proxy
import javax.lang.model.element.ExecutableElement
import javax.lang.model.element.TypeElement
import kotlin.Metadata

// K05 residual fix (2026-11-27): a getter-only Kotlin property or
// function whose @Options lives only on the return type used to ship
// WITHOUT a helper. kapt drops the return-type @Options from the stub
// AND kotlinc emits no RuntimeVisibleTypeAnnotations for it in the
// class file, so the annotation mirrors the processor normally reads
// (Helpers.kt) are empty for it.
//
// The annotation is NOT lost, though: kotlinc records it in the
// compiled class's kotlin.Metadata. The first attempt (a hand-rolled
// scan of the d2 string table) was WRONG in principle: d2 is a
// string POOL, not a per-member record — the annotation strings sit
// wherever the pool puts them, so a `val Mode` property's @Options
// (which lives in the pool next to the sibling `fun Speed()`'s
// entries) was missed, and a scan could misattribute one member's
// enum to another. The fix reads the metadata PROPERLY, with
// JetBrains' own kotlinx-metadata-jvm (0.9.0, pinned — the newest
// version the sandbox proxy serves; its readLenient() reads Kotlin
// 2.4 metadata, which 0.6.0 refuses).
//
// The class itself is never loaded — no linking, no static
// initialisers. The class BYTES are read through the helper
// classloader (compiled classes dir first), the kotlin.Metadata
// payload (d1/d2/mv/kind) is parsed out of them by hand (the Reader
// below; every read is bounds-checked, malformed input returns null,
// never crashes), and CONSTANT_Utf8 entries are decoded as MODIFIED
// UTF-8 (JVMS 4.4.7) — standard UTF-8 corrupts the d1 protobuf,
// because a 0x00 byte rides as 0xC0 0x80 and bytes 0x80-0xFF as
// two-byte sequences; readLenient then fails with an invalid wire
// type. A dynamic proxy serves that payload as a
// kotlin.Metadata annotation to readLenient(). The @Options enum then
// comes from the return type's JVM extension
// (JvmTypeExtension.annotations) of the matching KmFunction (fun
// shape) or KmProperty (val shape, matched by getter name — both
// `Mode` and `mode` are tried, Kotlin keeps the property's case
// while JavaBeans decapitalizes).
//
// Two seams are pinned-version specific and documented here:
//   - readLenient() (not read()): 0.9.0's strict read rejects
//     metadata newer than its own; lenient reads Kotlin 2.4 fine.
//   - The type annotations are read through the library's own
//     visitor API (KmType.accept + JvmTypeExtensionVisitor), NOT
//     through the internal getExtensions$kotlinx_metadata accessor:
//     that accessor is a stringly-typed reflective call, and
//     ProGuard renames it when the uber jar is obfuscated, which
//     would silently break this whole fix. The visitor calls are
//     virtual/interface calls, renamed consistently on both sides.
//     The visitor API is deprecated as an ERROR in 0.9.0 ("use
//     nodes and their properties"), but no node exposes a type's
//     extensions — getExtensions$kotlinx_metadata is the only
//     accessor, and it is internal — so the visitor API is the
//     only public way to read type-use annotations at all. Hence
//     the @file:Suppress("DEPRECATION", "DEPRECATION_ERROR"):
//     DEPRECATION alone does NOT suppress error-level
//     deprecations; the DEPRECATION_ERROR key is required.
//
// This only ever ADDS a helper the mirrors missed; it never removes
// or changes one the mirrors found. A missing class file, missing
// metadata, or any parse/read failure yields null — the build then
// behaves exactly as before this fix.
internal object KotlinMetadata {

    private const val OPTIONS_CLASS = "com/google/appinventor/components/annotations/Options"
    private const val METADATA_DESC = "Lkotlin/Metadata;"

    private val cache = mutableMapOf<String, String?>()

    // Parsed KmClass per binary name (null = no kotlin.Metadata, the
    // common case for Java/Xtend components). Without this, every
    // block method of a component re-read its class bytes and
    // re-parsed the whole metadata payload — JFR on AdMob showed
    // this parse as the processor's top leaf frame. The processor
    // instance (and its classloader) is fresh per compile, so the
    // cache can never serve a previous build's class.
    private val classCache = mutableMapOf<String, KmClass?>()

    // The @Options enum's binary name (dots, $ for nested) for a
    // getter method element, or null when the compiled class carries
    // no such annotation in its kotlin.Metadata.
    fun optionsEnumBinaryName(e: ExecutableElement): String? {
        val enclosing = e.enclosingElement as? TypeElement ?: return null
        val bin = bn(enclosing)
        val key = "$bin#${e.simpleName}"
        if (cache.containsKey(key)) return cache[key]
        val result = runCatching { readOptionsEnum(bin, e.simpleName.toString()) }.getOrNull()
        cache[key] = result
        return result
    }

    private fun loadKmClass(binaryName: String): KmClass? {
        if (classCache.containsKey(binaryName)) return classCache[binaryName]
        val result = runCatching {
            val path = binaryName.replace('.', '/') + ".class"
            val bytes = Hldr.cl.getResourceAsStream(path)?.use { it.readBytes() } ?: return@runCatching null
            val payload = metadataPayload(bytes) ?: return@runCatching null
            val km = KotlinClassMetadata.readLenient(metadataProxy(payload)) ?: return@runCatching null
            (km as? KotlinClassMetadata.Class)?.kmClass
        }.getOrNull()
        classCache[binaryName] = result
        return result
    }

    private fun readOptionsEnum(binaryName: String, methodName: String): String? {
        val kmClass = loadKmClass(binaryName) ?: return null
        // Fun shape: a KmFunction with this name.
        for (fn in kmClass.functions) {
            if (fn.name == methodName) return optionsFromType(fn.returnType)
        }
        // Val shape: the getter getXxx/isXxx belongs to a KmProperty.
        for (name in propertyCandidates(methodName)) {
            val prop = kmClass.properties.firstOrNull { it.name == name } ?: continue
            return optionsFromType(prop.returnType)
        }
        return null
    }

    // The @Options enum's binary name from a return type's
    // annotations, or null. The type-use annotations live in the
    // type's JVM extension; they are read through the library's
    // visitor API (KmType.accept hands each extension to the
    // visitor returned by visitExtensions, and the JVM extension
    // delivers its annotations through JvmTypeExtensionVisitor).
    // Any failure degrades to null (never a crash).
    private fun optionsFromType(type: KmType): String? {
        var found: String? = null
        val visitor = object : KmTypeVisitor() {
            override fun visitExtensions(type: KmExtensionType): KmTypeExtensionVisitor? {
                if (type != JvmTypeExtensionVisitor.TYPE) return null
                return object : JvmTypeExtensionVisitor() {
                    override fun visitAnnotation(annotation: KmAnnotation) {
                        if (found != null || annotation.className != OPTIONS_CLASS) return
                        val arg = annotation.arguments["value"] as? KmAnnotationArgument.KClassValue ?: return
                        found = arg.className.replace('/', '.')
                    }
                }
            }
        }
        runCatching { type.accept(visitor) }.getOrNull()
        return found
    }

    // Kotlin property names behind a getter method name. Both cases:
    // getMode is the getter of `val Mode` AND of `val mode` — the
    // Kotlin name keeps its case, the JavaBeans name decapitalizes.
    // Overloaded same-name getters with different @Options enums share
    // one property lookup, so the first match wins; that shape is
    // vanishingly rare in extensions, and the old behaviour (no helper
    // at all) was strictly worse.
    private fun propertyCandidates(methodName: String): List<String> {
        val out = ArrayList<String>(3)
        when {
            methodName.startsWith("get") && methodName.length > 3 -> {
                val base = methodName.substring(3)
                out += base
                out += base[0].lowercaseChar() + base.substring(1)
            }
            methodName.startsWith("is") && methodName.length > 2 -> {
                val base = methodName.substring(2)
                out += base
                out += base[0].lowercaseChar() + base.substring(1)
                out += methodName
            }
            else -> out += methodName
        }
        return out.distinct()
    }

    // The kotlin.Metadata payload of a class file, parsed out of its
    // bytes (see metadataPayload).
    private class MetadataPayload(
        val kind: Int,
        val metadataVersion: IntArray,
        val binaryVersion: IntArray,
        val data1: List<String>,
        val data2: List<String>,
        val extraString: String,
        val packageName: String,
        val extraInt: Int,
    )

    // A kotlin.Metadata annotation instance for a class whose bytes we
    // read but never load: a dynamic proxy serving the parsed payload.
    // readLenient only calls the annotation's members; toString /
    // hashCode / equals are answered sanely anyway.
    private fun metadataProxy(p: MetadataPayload): Metadata {
        return Proxy.newProxyInstance(
            Metadata::class.java.classLoader,
            arrayOf(Metadata::class.java)
        ) { proxy, method, args ->
            // Short JVM member names — see the file header note.
            when (method.name) {
                "k" -> p.kind
                "mv" -> p.metadataVersion
                "bv" -> p.binaryVersion
                "d1" -> p.data1.toTypedArray()
                "d2" -> p.data2.toTypedArray()
                "xs" -> p.extraString
                "pn" -> p.packageName
                "xi" -> p.extraInt
                "annotationType" -> Metadata::class.java
                "toString" -> "@kotlin.Metadata(kind=${p.kind})"
                "hashCode" -> System.identityHashCode(proxy)
                "equals" -> proxy === args?.firstOrNull()
                else -> throw UnsupportedOperationException("Metadata.${method.name}")
            }
        } as Metadata
    }

    // The kotlin.Metadata payload of a class file's bytes, or null when
    // the class has none / is malformed. Walks the constant pool and
    // the class-level attributes by hand (JVMS class-file format);
    // every read is bounds-checked and any inconsistency returns null
    // instead of throwing.
    private fun metadataPayload(bytes: ByteArray): MetadataPayload? {
        return try {
            val r = Reader(bytes)
            if (r.u4() != 0xCAFEBABEu.toInt()) return null
            r.u2() // minor_version
            r.u2() // major_version
            val cpCount = r.u2()
            val utf8 = arrayOfNulls<String>(cpCount)
            // CONSTANT_Integer pool entries, by index: an 'I'
            // element_value holds a POOL INDEX, not the int itself.
            val ints = HashMap<Int, Int>()
            var i = 1
            while (i < cpCount) {
                when (r.u1()) {
                    1 -> {
                        val len = r.u2()
                        // Modified UTF-8 (JVMS 4.4.7), NOT standard
                        // UTF-8: the JVM's CONSTANT_Utf8. The d1
                        // protobuf bytes ride as one char per byte,
                        // so a 0x00 byte is stored as 0xC0 0x80 and
                        // bytes 0x80-0xFF as two-byte sequences.
                        // Standard UTF-8 decoding mangles both
                        // (0xC0 0x80 becomes U+FFFD, and two-byte
                        // sequences collapse), which corrupts the
                        // protobuf — readLenient then fails with an
                        // invalid wire type. Decode by hand.
                        utf8[i] = readModifiedUtf8(r.bytes(len))
                    }
                    3 -> ints[i] = r.u4()
                    4 -> r.u4()
                    5, 6 -> {
                        r.u4()
                        r.u4()
                        i++ // long/double take two pool slots
                    }
                    7, 8, 16, 19, 20 -> r.u2()
                    9, 10, 11, 12, 17, 18 -> {
                        r.u2()
                        r.u2()
                    }
                    15 -> {
                        r.u1()
                        r.u2()
                    }
                    else -> return null
                }
                i++
            }
            r.u2() // access_flags
            r.u2() // this_class
            r.u2() // super_class
            val ifCount = r.u2()
            repeat(ifCount) { r.u2() }
            // Fields and methods: same shape (access, name, descriptor,
            // attributes) — skip them whole, attribute by attribute.
            repeat(2) {
                val count = r.u2()
                repeat(count) {
                    r.u2()
                    r.u2()
                    r.u2()
                    val attrCount = r.u2()
                    repeat(attrCount) {
                        r.u2()
                        val len = r.u4()
                        r.skip(len)
                    }
                }
            }
            val attrCount = r.u2()
            repeat(attrCount) {
                val nameIdx = r.u2()
                val len = r.u4()
                val name = if (nameIdx in 1 until cpCount) utf8[nameIdx] else null
                if (name == "RuntimeVisibleAnnotations") {
                    val attrStart = r.pos
                    val payload = metadataPayloadFromAnnotations(r, utf8, ints)
                    if (payload != null) return payload
                    // No Metadata here: skip whatever is left of
                    // this attribute so the next one starts clean.
                    val consumed = r.pos - attrStart
                    if (consumed < len) r.skip(len - consumed)
                } else {
                    r.skip(len)
                }
            }
            null
        } catch (_: Exception) {
            null
        }
    }

    private fun metadataPayloadFromAnnotations(r: Reader, utf8: Array<String?>, ints: Map<Int, Int>): MetadataPayload? {
        val numAnnotations = r.u2()
        repeat(numAnnotations) {
            val typeIdx = r.u2()
            if (utf8.getOrNull(typeIdx) == METADATA_DESC) {
                val numPairs = r.u2()
                var kind = 1
                var mv: IntArray? = null
                var bv: IntArray? = null
                var d1: List<String>? = null
                var d2: List<String>? = null
                var extraString = ""
                var packageName = ""
                var xi = 0
                repeat(numPairs) {
                    val nameIdx = r.u2()
                    when (utf8.getOrNull(nameIdx)) {
                        "d1" -> d1 = readStringArray(r, utf8)
                        "d2" -> d2 = readStringArray(r, utf8)
                        "mv" -> mv = readIntArray(r, ints)
                        "bv" -> bv = readIntArray(r, ints)
                        "k" -> kind = readInt(r, ints)
                        "xi" -> xi = readInt(r, ints)
                        "xs" -> readString(r, utf8)?.let { extraString = it }
                        "pn" -> readString(r, utf8)?.let { packageName = it }
                        else -> skipElementValue(r)
                    }
                }
                val data1 = d1 ?: return null
                val data2 = d2 ?: return null
                return MetadataPayload(kind, mv ?: intArrayOf(1, 0, 0), bv ?: intArrayOf(1, 0, 0), data1, data2, extraString, packageName, xi)
            } else {
                skipAnnotation(r)
            }
        }
        return null
    }

    // Decodes a CONSTANT_Utf8 byte array as modified UTF-8
    // (JVMS 4.4.7): 0x01-0x7F one byte, 0xC0 0x80 is U+0000,
    // 0xC0-0xDF two bytes, 0xE0-0xEF three bytes (a surrogate pair
    // arrives as two three-byte units and forms the supplementary
    // character naturally). Malformed input degrades to U+FFFD
    // per unit rather than failing the whole class.
    private fun readModifiedUtf8(bytes: ByteArray): String {
        val out = StringBuilder(bytes.size)
        var i = 0
        while (i < bytes.size) {
            val x = bytes[i].toInt() and 0xFF
            when {
                x == 0 -> {
                    out.append('\uFFFD')
                    i++
                }
                x < 0x80 -> {
                    out.append(x.toChar())
                    i++
                }
                x in 0xC0..0xDF && i + 1 < bytes.size -> {
                    val y = bytes[i + 1].toInt() and 0xFF
                    out.append((((x and 0x1F) shl 6) or (y and 0x3F)).toChar())
                    i += 2
                }
                x in 0xE0..0xEF && i + 2 < bytes.size -> {
                    val y = bytes[i + 1].toInt() and 0xFF
                    val z = bytes[i + 2].toInt() and 0xFF
                    out.append((((x and 0x0F) shl 12) or ((y and 0x3F) shl 6) or (z and 0x3F)).toChar())
                    i += 3
                }
                else -> {
                    out.append('\uFFFD')
                    i++
                }
            }
        }
        return out.toString()
    }

    // Reads one element_value whose tag is '[' (array of strings) and
    // returns the strings; anything else yields null.
    private fun readStringArray(r: Reader, utf8: Array<String?>): List<String>? {
        if (r.u1() != '['.code) return null
        val count = r.u2()
        val out = ArrayList<String>(count)
        repeat(count) {
            if (r.u1() != 's'.code) return null
            val idx = r.u2()
            out += utf8.getOrNull(idx) ?: return null
        }
        return out
    }

    // Reads one element_value whose tag is '[' (array of ints) and
    // returns the ints; anything else yields null. Each element is a
    // CONSTANT_Integer pool index, resolved through ints.
    private fun readIntArray(r: Reader, ints: Map<Int, Int>): IntArray? {
        if (r.u1() != '['.code) return null
        val count = r.u2()
        val out = IntArray(count)
        for (i in 0 until count) {
            if (r.u1() != 'I'.code) return null
            out[i] = ints[r.u2()] ?: return null
        }
        return out
    }

    // Reads one element_value whose tag is 'I' (an int); anything else
    // throws, so a malformed Metadata annotation fails the whole
    // payload instead of silently returning a wrong kind. The value
    // is a CONSTANT_Integer pool index, resolved through ints.
    private fun readInt(r: Reader, ints: Map<Int, Int>): Int {
        if (r.u1() != 'I'.code) throw IllegalArgumentException("not an int element value")
        return ints[r.u2()] ?: throw IllegalArgumentException("int element value is not a CONSTANT_Integer")
    }

    // Reads one element_value whose tag is 's' (a string); anything
    // else yields null.
    private fun readString(r: Reader, utf8: Array<String?>): String? {
        if (r.u1() != 's'.code) return null
        val idx = r.u2()
        return utf8.getOrNull(idx)
    }

    // Skips one element_value (tag byte + payload).
    private fun skipElementValue(r: Reader) {
        when (r.u1()) {
            'B'.code, 'C'.code, 'D'.code, 'F'.code, 'I'.code,
            'J'.code, 'S'.code, 'Z'.code, 's'.code -> r.u2()
            'e'.code -> {
                r.u2()
                r.u2()
            }
            'c'.code -> r.u2()
            '['.code -> {
                val n = r.u2()
                repeat(n) { skipElementValue(r) }
            }
            '@'.code -> skipAnnotation(r)
            else -> throw IllegalArgumentException("bad element_value tag")
        }
    }

    // Skips one annotation body AFTER its type_index was read:
    // num_element_value_pairs + pairs.
    private fun skipAnnotation(r: Reader) {
        val numPairs = r.u2()
        repeat(numPairs) {
            r.u2()
            skipElementValue(r)
        }
    }

    // Bounds-checked big-endian reader over a byte array.
    private class Reader(private val buf: ByteArray) {
        var pos = 0

        fun u1(): Int {
            if (pos + 1 > buf.size) throw IndexOutOfBoundsException("class file truncated")
            return buf[pos++].toInt() and 0xFF
        }

        fun u2(): Int = (u1() shl 8) or u1()

        fun u4(): Int = (u1() shl 24) or (u1() shl 16) or (u1() shl 8) or u1()

        fun bytes(n: Int): ByteArray {
            if (n < 0 || pos + n > buf.size) throw IndexOutOfBoundsException("class file truncated")
            return buf.copyOfRange(pos, pos + n).also { pos += n }
        }

        fun skip(n: Int) {
            if (n < 0 || pos + n > buf.size) throw IndexOutOfBoundsException("class file truncated")
            pos += n
        }
    }
}
