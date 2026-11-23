package com.riaddeveloper.aixfy.desugarcore.core

import java.io.File
import java.io.FileInputStream
import java.io.IOException
import java.io.InputStream
import java.util.zip.ZipFile

/**
 * Classpath lookup over dirs, jars/zips and .jmod files, in the order
 * entries were added. [FIXED]: a `.jmod` entry is read under `classes/`;
 * ZipFiles are cached and closed by [close] at the end of a run, so a
 * returned stream must NOT close its zip.
 */
class Cp {
    private val fs = ArrayList<File>()

    /**
     * Open ZipFiles, one per archive entry: getResourceAsStream used
     * to open a fresh ZipFile for every lookup (frame computation does
     * many lookups), and closed it when the returned stream closed.
     * The cached files are closed by [close] at the end of a run, so
     * a returned stream must NOT close its zip anymore.
     */
    private val zs = HashMap<File, ZipFile>()

    fun add(p: String?) {
        if (!p.isNullOrBlank()) fs.add(File(p))
    }

    @Throws(IOException::class)
    fun stream(cn: String): InputStream? {
        val r = cn.replace('.', '/') + ".class"
        for (f in fs) {
            if (f.isDirectory) {
                val cf = File(f, r)
                if (cf.exists()) return FileInputStream(cf)
            } else if (f.isFile && (f.name.endsWith(".jar") || f.name.endsWith(".zip") || f.name.endsWith(".jmod"))) {
                val z = zs.getOrPut(f) { ZipFile(f) }
                val e = z.getEntry(r) ?: if (f.name.endsWith(".jmod")) z.getEntry("classes/$r") else null
                if (e != null) return z.getInputStream(e)
            }
        }
        return null
    }

    /** Closes every ZipFile opened by [stream]. */
    fun close() {
        for (z in zs.values) {
            try {
                z.close()
            } catch (_: IOException) {
                // Best effort at shutdown of a run; the run's own
                // result must not be masked by a close failure.
            }
        }
        zs.clear()
    }
}
