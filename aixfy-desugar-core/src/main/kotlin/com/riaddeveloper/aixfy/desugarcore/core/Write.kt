package com.riaddeveloper.aixfy.desugarcore.core

import java.io.BufferedInputStream
import java.io.BufferedOutputStream
import java.io.ByteArrayOutputStream
import java.nio.file.Files
import java.nio.file.Path
import java.util.zip.CRC32
import java.util.zip.ZipEntry
import java.util.zip.ZipInputStream
import java.util.zip.ZipOutputStream

/** Writes the transformed jar. [FIXED] layout: classes first, sorted
 * by class name, entry name `<internal-name>.class`, timestamps pinned;
 * then multi-release passthrough entries (sorted by entry path); then
 * non-class entries in input order (deduped — a duplicate resource
 * used to be emitted twice). Every entry timestamp = SOURCE_DATE_EPOCH
 * seconds x 1000 when set, else 0 (zip epoch 1980-01-01). */
internal fun Cx.wrJar() {
    // A bare output file name has a null parent; only create it when present.
    outJ.parent?.let { Files.createDirectories(it) }
    // Reproducible builds: pin every entry timestamp (SOURCE_DATE_EPOCH
    // when set, else the zip epoch 1980-01-01) and emit entries in a
    // fixed order, so the tool's own output is deterministic.
    val ft = System.getenv("SOURCE_DATE_EPOCH")?.toLongOrNull()?.let { it * 1000 } ?: 0L
    ZipInputStream(BufferedInputStream(Files.newInputStream(inJ))).use { zis ->
        ZipOutputStream(BufferedOutputStream(Files.newOutputStream(outJ))).use { zos ->
            val w = HashSet<String>()
            for ((cn, bytes) in ob.toSortedMap()) {
                val en = "$cn.class"
                zos.putNextEntry(ZipEntry(en).apply { time = ft })
                zos.write(bytes)
                zos.closeEntry()
                w.add(en)
            }
            // Multi-release variants pass through untouched (see
            // scan()): same class name as the base class, so
            // they live under their full entry path, not the class
            // name, and must be written out explicitly — the
            // non-class copy pass below skips anything ending in
            // ".class".
            for ((en, bytes) in pt.toSortedMap()) {
                if (w.add(en)) {
                    zos.putNextEntry(ZipEntry(en).apply { time = ft })
                    zos.write(bytes)
                    zos.closeEntry()
                }
            }
            var e: ZipEntry?
            val buf = ByteArray(4096)
            while (zis.nextEntry.also { e = it } != null) {
                val cur = e!!
                // Track non-class entries too: a duplicate resource in
                // the input used to be emitted twice in the output.
                if (!cur.name.endsWith(".class") && w.add(cur.name)) {
                    val oe = ZipEntry(cur.name).apply {
                        time = ft
                        // Preserve the entry's shape; a STORED entry
                        // needs its size/crc up front, and only when the
                        // input actually carries them.
                        if (cur.method == ZipEntry.STORED && cur.size >= 0 && cur.crc != -1L) {
                            method = ZipEntry.STORED
                            size = cur.size
                            compressedSize = cur.compressedSize
                            crc = cur.crc
                        } else {
                            method = ZipEntry.DEFLATED
                        }
                        extra = cur.extra
                        comment = cur.comment
                    }
                    zos.putNextEntry(oe)
                    var len: Int
                    while (zis.read(buf).also { len = it } != -1) {
                        zos.write(buf, 0, len)
                    }
                    zos.closeEntry()
                }
            }
        }
    }
}

/**
 * Copies [input] to [output] entry by entry, pinning every entry
 * timestamp (SOURCE_DATE_EPOCH when set, else the zip epoch) and
 * preserving each entry's compression method, extra data and
 * comment, so a byte-identical copy is still reproducible. Used by
 * the minSdk >= 24 fast path, which used to be a raw Files.copy
 * that kept the input's original timestamps.
 */
internal fun Cx.cpJar(input: Path, output: Path) {
    val ft = System.getenv("SOURCE_DATE_EPOCH")?.toLongOrNull()?.let { it * 1000 } ?: 0L
    ZipInputStream(BufferedInputStream(Files.newInputStream(input))).use { zis ->
        ZipOutputStream(BufferedOutputStream(Files.newOutputStream(output))).use { zos ->
            var e: ZipEntry?
            val buf = ByteArray(4096)
            // wrJar dedupes entries; this copy path used to
            // copy duplicates verbatim, so the two paths disagreed
            // on a jar carrying the same entry twice.
            val w = HashSet<String>()
            while (zis.nextEntry.also { e = it } != null) {
                val cur = e!!
                if (!w.add(cur.name)) {
                    System.err.println("warning: duplicate jar entry '${cur.name}' skipped")
                    continue
                }
                val bytes = ByteArrayOutputStream()
                var len: Int
                while (zis.read(buf).also { len = it } != -1) {
                    bytes.write(buf, 0, len)
                }
                val data = bytes.toByteArray()
                val oe = ZipEntry(cur.name).apply {
                    time = ft
                    extra = cur.extra
                    comment = cur.comment
                    if (cur.method == ZipEntry.STORED) {
                        // A STORED entry needs size/crc up front;
                        // recompute them from the bytes just read.
                        method = ZipEntry.STORED
                        size = data.size.toLong()
                        compressedSize = data.size.toLong()
                        crc = CRC32().apply { update(data) }.value
                    } else {
                        method = ZipEntry.DEFLATED
                    }
                }
                zos.putNextEntry(oe)
                zos.write(data)
                zos.closeEntry()
            }
        }
    }
}
