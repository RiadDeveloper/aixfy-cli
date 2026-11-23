package com.riaddeveloper.aixfy.desugarcore.core

import com.riaddeveloper.aixfy.desugarcore.model.mkCi
import org.objectweb.asm.ClassReader
import org.objectweb.asm.tree.ClassNode
import java.io.BufferedInputStream
import java.io.ByteArrayOutputStream
import java.nio.file.Files
import java.util.zip.ZipEntry
import java.util.zip.ZipInputStream

/** Reads the input jar: base classes go into [Cx.ob]/[Cx.m], versioned
 * variants into [Cx.pt]. [FIXED] duplicate class entries: LAST wins
 * (the map assignment is unconditional); a class entry that fails
 * ClassReader throws out of here with no friendly message (unlike the
 * classpath path, which warns). */
internal fun Cx.scan() {
    ZipInputStream(BufferedInputStream(Files.newInputStream(inJ))).use { zis ->
        var e: ZipEntry?
        while (zis.nextEntry.also { e = it } != null) {
            val cur = e!!
            if (cur.name.endsWith(".class")) {
                val baos = ByteArrayOutputStream()
                val buf = ByteArray(4096)
                var len: Int
                while (zis.read(buf).also { len = it } != -1) {
                    baos.write(buf, 0, len)
                }
                val bytes = baos.toByteArray()
                // A multi-release variant (META-INF/versions/<n>/) has
                // the same class name as the base class: keying it by
                // name would collide with (and silently drop) one of
                // the two. Copy versioned variants through untouched
                // instead — the Android runtime loads the base class
                // at minSdk < 24, so the variant never needs
                // desugaring here.
                if (cur.name.startsWith("META-INF/versions/")) {
                    pt[cur.name] = bytes
                    continue
                }
                val cr = ClassReader(bytes)
                val cn = ClassNode()
                cr.accept(cn, ClassReader.SKIP_DEBUG or ClassReader.SKIP_FRAMES)
                val ci = mkCi(cn, fromIn = true)
                m[cn.name] = ci
                ob[cn.name] = bytes
            }
        }
    }
}
