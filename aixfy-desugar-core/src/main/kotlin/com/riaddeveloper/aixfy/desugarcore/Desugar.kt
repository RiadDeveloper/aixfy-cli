package com.riaddeveloper.aixfy.desugarcore

import org.objectweb.asm.*
import org.objectweb.asm.commons.*
import org.objectweb.asm.tree.*
import java.io.*
import java.nio.file.*
import java.util.*
import java.util.zip.*

class ClassInfo {
    var name: String = ""
    var superName: String? = null
    var interfaces: Array<String> = emptyArray()
    var isInterface: Boolean = false
    /** True when the class comes from the input jar (not the classpath). */
    var fromInputJar: Boolean = false
    val declaredMethods = HashSet<String>() // name + desc
    val methods = HashMap<String, MethodNode>() // name + desc -> node (all methods)
    val defaultMethods = HashMap<String, MethodNode>() // name + desc -> node
    val staticMethods = HashMap<String, MethodNode>() // name + desc -> node
}

class DefaultMethodInfo(val methodNode: MethodNode, val owner: String)

/**
 * Clean-room Java 8 desugarer: rewrites lambdas and interface
 * default/static methods so the output runs on API 19 (class version
 * 1.7), where interfaces may only declare abstract methods.
 *
 * WHOLE-JAR ASSUMPTION (verified limitation, 2026-11-18): the rewrite
 * is only sound for code inside the input jar. A default/static
 * interface method is moved into a `$-CC` companion and every call
 * site *in this jar* is rewritten to call the companion — but a class
 * in another, untransformed jar cannot be rewritten, so:
 * - calling a moved *static* interface method from untransformed code
 *   fails at runtime with NoSuchMethodError (no stub is left on the
 *   interface; a V1_7 interface cannot carry a concrete method);
 * - calling a moved *default* method on an untransformed *implementer*
 *   fails with AbstractMethodError (the interface keeps only an
 *   abstract stub, and the implementer never got the synthetic bridge
 *   this tool adds to in-jar implementers).
 * There is no fix inside this tool: the call sites live in jars it
 * never sees. Callers must desugar the whole program together, or
 * keep such interfaces out of desugared jars. (Default methods called
 * on *in-jar* implementers do work: the implementer gets a bridge.)
 */
class Desugar(
    private val inputJar: Path,
    private val outputJar: Path,
    classpath: List<String>,
    bootclasspath: List<String>,
    private val minSdk: Int
) {
    private val classInfoMap = HashMap<String, ClassInfo>()
    private val outputClassBytes = HashMap<String, ByteArray>()
    /**
     * Multi-release (META-INF/versions/<n>/) class variants, keyed by
     * full entry path. They are copied through untouched: keying them by
     * class name like the base classes would collide with (and silently
     * drop) the base variant, since both share one class name.
     */
    private val passthroughEntries = HashMap<String, ByteArray>()
    private val generatedLambdaClasses = HashMap<String, ByteArray>()
    private var lambdaCounter = 0
    /** Library interfaces whose default/static methods were called: their
     * $-CC companion has to be synthesised, because no companion exists
     * for a class that is not in the input jar. Owner -> method keys. */
    private val neededLibraryCompanions = HashMap<String, MutableSet<String>>()

    private val resolver = ClassPathResolver().apply {
        classpath.forEach { addEntry(it) }
        bootclasspath.forEach { addEntry(it) }
        addEntry(inputJar.toString())
    }

    fun run() {
        try {
            // Canonical, not absolute+normalized: input and output that
            // are the same file via a symlink alias would pass the old
            // check, and writeOutputJar would then truncate the input
            // while reading it.
            require(inputJar.toFile().canonicalFile != outputJar.toFile().canonicalFile) {
                "Desugar: input and output must be different files ($inputJar)"
            }
            if (minSdk >= 24) {
                // Default/static interface methods are natively supported from
                // API 24, and lambdas are desugared downstream by D8/R8 (which
                // always runs after this step in the Aixfy build), so there is
                // nothing left for this tool to do: copy the jar unchanged,
                // with entry timestamps pinned like the transform path does,
                // so the output stays reproducible.
                println("min_sdk_version is $minSdk (>= 24): interface default/static methods are natively supported; copying input jar unchanged.")
                outputJar.parent?.let { Files.createDirectories(it) }
                copyJarWithPinnedTimestamps(inputJar, outputJar)
                return
            }
            analyzeInputJar()
            transformClasses()
            writeOutputJar()
        } finally {
            resolver.close()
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
    private fun copyJarWithPinnedTimestamps(input: Path, output: Path) {
        val fixedTime = System.getenv("SOURCE_DATE_EPOCH")?.toLongOrNull()?.let { it * 1000 } ?: 0L
        ZipInputStream(BufferedInputStream(Files.newInputStream(input))).use { zis ->
            ZipOutputStream(BufferedOutputStream(Files.newOutputStream(output))).use { zos ->
                var entry: ZipEntry?
                val buffer = ByteArray(4096)
                // writeOutputJar dedupes entries; this copy path used to
                // copy duplicates verbatim, so the two paths disagreed
                // on a jar carrying the same entry twice.
                val writtenEntries = HashSet<String>()
                while (zis.nextEntry.also { entry = it } != null) {
                    val currentEntry = entry!!
                    if (!writtenEntries.add(currentEntry.name)) {
                        System.err.println("warning: duplicate jar entry '${currentEntry.name}' skipped")
                        continue
                    }
                    val bytes = ByteArrayOutputStream()
                    var len: Int
                    while (zis.read(buffer).also { len = it } != -1) {
                        bytes.write(buffer, 0, len)
                    }
                    val data = bytes.toByteArray()
                    val outEntry = ZipEntry(currentEntry.name).apply {
                        time = fixedTime
                        extra = currentEntry.extra
                        comment = currentEntry.comment
                        if (currentEntry.method == ZipEntry.STORED) {
                            // A STORED entry needs size/crc up front;
                            // recompute them from the bytes just read.
                            method = ZipEntry.STORED
                            size = data.size.toLong()
                            compressedSize = data.size.toLong()
                            crc = java.util.zip.CRC32().apply { update(data) }.value
                        } else {
                            method = ZipEntry.DEFLATED
                        }
                    }
                    zos.putNextEntry(outEntry)
                    zos.write(data)
                    zos.closeEntry()
                }
            }
        }
    }

    private fun analyzeInputJar() {
        ZipInputStream(BufferedInputStream(Files.newInputStream(inputJar))).use { zis ->
            var entry: ZipEntry?
            while (zis.nextEntry.also { entry = it } != null) {
                val currentEntry = entry!!
                if (currentEntry.name.endsWith(".class")) {
                    val baos = ByteArrayOutputStream()
                    val buffer = ByteArray(4096)
                    var len: Int
                    while (zis.read(buffer).also { len = it } != -1) {
                        baos.write(buffer, 0, len)
                    }
                    val bytes = baos.toByteArray()
                    // A multi-release variant (META-INF/versions/<n>/) has
                    // the same class name as the base class: keying it by
                    // name would collide with (and silently drop) one of
                    // the two. Copy versioned variants through untouched
                    // instead — the Android runtime loads the base class
                    // at minSdk < 24, so the variant never needs
                    // desugaring here.
                    if (currentEntry.name.startsWith("META-INF/versions/")) {
                        passthroughEntries[currentEntry.name] = bytes
                        continue
                    }
                    val cr = ClassReader(bytes)
                    val cn = ClassNode()
                    cr.accept(cn, ClassReader.SKIP_DEBUG or ClassReader.SKIP_FRAMES)

                    val ci = ClassInfo().apply {
                        name = cn.name
                        superName = cn.superName
                        interfaces = cn.interfaces.toTypedArray()
                        isInterface = (cn.access and Opcodes.ACC_INTERFACE) != 0
                        fromInputJar = true
                    }

                    for (mn in cn.methods) {
                        val key = mn.name + mn.desc
                        ci.declaredMethods.add(key)
                        ci.methods[key] = mn

                        if (ci.isInterface) {
                            if ((mn.access and Opcodes.ACC_STATIC) != 0) {
                                ci.staticMethods[key] = mn
                            } else if ((mn.access and Opcodes.ACC_ABSTRACT) == 0 && (mn.access and Opcodes.ACC_PRIVATE) == 0 && mn.name != "<init>" && mn.name != "<clinit>") {
                                // A private method is not a default method:
                                // it stays in the interface and must never
                                // be moved to a companion or bridged.
                                ci.defaultMethods[key] = mn
                            }
                        }
                    }

                    classInfoMap[cn.name] = ci
                    outputClassBytes[cn.name] = bytes
                }
            }
        }
    }

    private fun transformClasses() {
        val transformedClasses = HashMap<String, ByteArray>()

        for ((className, bytes) in outputClassBytes) {
            val cr = ClassReader(bytes)
            val cw = ResolverClassWriter(ClassWriter.COMPUTE_MAXS or ClassWriter.COMPUTE_FRAMES)

            val ci = classInfoMap[className]
            val cv = ClassDesugarVisitor(Opcodes.ASM9, cw, className, ci, collectLambdaImplMethods(bytes, className))
            cr.accept(cv, 0)

            transformedClasses[className] = cw.toByteArray()
        }

        outputClassBytes.putAll(transformedClasses)

        // Companions for default/static methods called on library
        // interfaces (not in the input jar): no companion exists for them
        // yet, so synthesise one from the interface's own method bodies.
        generateLibraryCompanions()

        // Generated $$Lambda$ / $-CC classes must never silently
        // overwrite a user class that happens to carry a
        // compiler-generated name (e.g. a hand-written class literally
        // named Foo$$Lambda$0): fail loudly instead of losing it.
        for (generatedName in generatedLambdaClasses.keys) {
            if (outputClassBytes.containsKey(generatedName)) {
                throw IllegalStateException(
                    "Desugar: generated class $generatedName collides with a class of the same name " +
                    "in the input jar; rename the input class (its name looks like a " +
                    "compiler-generated \$\$Lambda\$ or \$-CC class)."
                )
            }
        }
        outputClassBytes.putAll(generatedLambdaClasses)
    }

    /**
     * Finds the methods of [className] that implement a lambda or method
     * reference in this class (the invokedynamic bootstrap's implementation
     * handle). javac makes those synthetic methods private, but the
     * generated $$Lambda$ class is a *different* class and may not call a
     * private method: the caller strips ACC_PRIVATE from exactly these
     * methods (see ClassDesugarVisitor.visitMethod).
     */
    private fun collectLambdaImplMethods(bytes: ByteArray, className: String): Set<String> {
        val impls = HashSet<String>()
        val cr = ClassReader(bytes)
        cr.accept(object : ClassVisitor(Opcodes.ASM9) {
            override fun visitMethod(access: Int, name: String, desc: String, signature: String?, exceptions: Array<String>?): MethodVisitor? {
                return object : MethodVisitor(Opcodes.ASM9) {
                    override fun visitInvokeDynamicInsn(
                        name: String, descriptor: String, bootstrapMethodHandle: Handle, vararg bootstrapMethodArguments: Any
                    ) {
                        if (bootstrapMethodHandle.owner == "java/lang/invoke/LambdaMetafactory" &&
                            bootstrapMethodArguments.size > 1 && bootstrapMethodArguments[1] is Handle
                        ) {
                            val impl = bootstrapMethodArguments[1] as Handle
                            if (impl.owner == className) {
                                impls.add(impl.name + impl.desc)
                            }
                        }
                    }
                }
            }
        }, ClassReader.SKIP_DEBUG or ClassReader.SKIP_FRAMES)
        return impls
    }

    /**
     * Generates `$-CC` companion classes for library interfaces whose
     * default/static methods were called from the input jar. The companion
     * holds the interface's method bodies as static methods (receiver as
     * first parameter), exactly like the companions generated for
     * in-jar interfaces. Runs to a fixpoint: a companion body may itself
     * call another library interface's default method.
     */
    private fun generateLibraryCompanions() {
        while (neededLibraryCompanions.isNotEmpty()) {
            val pending = neededLibraryCompanions.toMap()
            neededLibraryCompanions.clear()
            for ((owner, methodKeys) in pending) {
                val companionName = "$owner\$-CC"
                if (outputClassBytes.containsKey(companionName)) continue
                val ci = classInfoMap[owner] ?: continue
                // A default method's body may contain a lambda: its synthetic
                // implementation method is a private method of the library
                // interface, which is never transformed, so the generated
                // $$Lambda$ class could not call it. Copy those methods
                // into the companion (private flag stripped) and rewrite
                // the invokedynamic handle to the copy. An instance lambda
                // method (javac generates those for lambdas inside
                // interface methods) is copied as a static method with the
                // receiver prepended, exactly like a default method.
                val implMethodsToCopy = collectLibraryLambdaImpls(ci, methodKeys, owner)
                val implOwnerRewrite = HashMap<String, Handle>()
                for (implKey in implMethodsToCopy) {
                    val implNode = ci.methods[implKey] ?: continue
                    val isStatic = (implNode.access and Opcodes.ACC_STATIC) != 0
                    implOwnerRewrite["$owner#$implKey"] = if (isStatic) {
                        Handle(Opcodes.H_INVOKESTATIC, companionName, implNode.name, implNode.desc, false)
                    } else {
                        val implArgs = Type.getArgumentTypes(implNode.desc)
                        val newImplArgs = arrayOf(Type.getObjectType(owner), *implArgs)
                        val newImplDesc = Type.getMethodDescriptor(Type.getReturnType(implNode.desc), *newImplArgs)
                        Handle(Opcodes.H_INVOKESTATIC, companionName, implNode.name, newImplDesc, false)
                    }
                }
                val cw = ResolverClassWriter(ClassWriter.COMPUTE_MAXS or ClassWriter.COMPUTE_FRAMES)
                cw.visit(Opcodes.V1_7, Opcodes.ACC_PUBLIC or Opcodes.ACC_SYNTHETIC, companionName, null, "java/lang/Object", null)
                for (key in methodKeys) {
                    val mn = ci.defaultMethods[key] ?: ci.staticMethods[key] ?: continue
                    val isStatic = ci.staticMethods.containsKey(key)
                    if (isStatic) {
                        val mv = cw.visitMethod(mn.access, mn.name, mn.desc, mn.signature, mn.exceptions?.toTypedArray())
                            ?: continue
                        mn.accept(MethodDesugarVisitor(Opcodes.ASM9, mv, companionName, implOwnerRewrite))
                    } else {
                        val args = Type.getArgumentTypes(mn.desc)
                        val newArgs = arrayOf(Type.getObjectType(owner), *args)
                        val companionDesc = Type.getMethodDescriptor(Type.getReturnType(mn.desc), *newArgs)
                        val newAccess = (mn.access and Opcodes.ACC_PUBLIC.inv()) or Opcodes.ACC_PUBLIC or Opcodes.ACC_STATIC
                        val mv = cw.visitMethod(newAccess, mn.name, companionDesc, mn.signature, mn.exceptions?.toTypedArray())
                            ?: continue
                        mn.accept(MethodDesugarVisitor(Opcodes.ASM9, mv, companionName, implOwnerRewrite))
                    }
                }
                for (implKey in implMethodsToCopy) {
                    val implNode = ci.methods[implKey] ?: continue
                    val isStatic = (implNode.access and Opcodes.ACC_STATIC) != 0
                    if (isStatic) {
                        val mv = cw.visitMethod(
                            implNode.access and Opcodes.ACC_PRIVATE.inv(),
                            implNode.name, implNode.desc, implNode.signature, implNode.exceptions?.toTypedArray()
                        ) ?: continue
                        implNode.accept(MethodDesugarVisitor(Opcodes.ASM9, mv, companionName, implOwnerRewrite))
                    } else {
                        // Instance lambda method -> static, receiver first.
                        // The body uses local 0 as `this`, which is exactly
                        // the receiver parameter in the static version.
                        val implArgs = Type.getArgumentTypes(implNode.desc)
                        val newImplArgs = arrayOf(Type.getObjectType(owner), *implArgs)
                        val newImplDesc = Type.getMethodDescriptor(Type.getReturnType(implNode.desc), *newImplArgs)
                        val newImplAccess = (implNode.access and Opcodes.ACC_PRIVATE.inv() and Opcodes.ACC_PUBLIC.inv()) or Opcodes.ACC_PUBLIC or Opcodes.ACC_STATIC
                        val mv = cw.visitMethod(
                            newImplAccess,
                            implNode.name, newImplDesc, implNode.signature, implNode.exceptions?.toTypedArray()
                        ) ?: continue
                        implNode.accept(MethodDesugarVisitor(Opcodes.ASM9, mv, companionName, implOwnerRewrite))
                    }
                }
                cw.visitEnd()
                outputClassBytes[companionName] = cw.toByteArray()
            }
        }
    }

    /**
     * Finds the private methods of a library interface that implement
     * lambdas inside the moved default/static methods (transitively: a
     * lambda body may contain another lambda). Both static and instance
     * ones are collected; the instance ones are copied into the companion
     * as static methods with the receiver prepended.
     */
    private fun collectLibraryLambdaImpls(ci: ClassInfo, methodKeys: Set<String>, owner: String): Set<String> {
        val result = HashSet<String>()
        val worklist = ArrayDeque<MethodNode>()
        for (key in methodKeys) {
            (ci.defaultMethods[key] ?: ci.staticMethods[key])?.let { worklist.add(it) }
        }
        while (worklist.isNotEmpty()) {
            val mn = worklist.removeFirst()
            for (insn in mn.instructions) {
                if (insn is InvokeDynamicInsnNode &&
                    insn.bsm.owner == "java/lang/invoke/LambdaMetafactory" &&
                    insn.bsmArgs.size > 1 && insn.bsmArgs[1] is Handle
                ) {
                    val impl = insn.bsmArgs[1] as Handle
                    if (impl.owner == owner) {
                        val key = impl.name + impl.desc
                        val target = ci.methods[key]
                        if (target != null && (target.access and Opcodes.ACC_PRIVATE) != 0 && result.add(key)) {
                            worklist.add(target)
                        }
                    }
                }
            }
        }
        return result
    }

    /**
     * Records that a call was rewritten to the `$-CC` companion of [owner].
     * For an interface from the input jar the companion is generated by its
     * own transformation; for a library interface it has to be synthesised
     * afterwards (see [generateLibraryCompanions]).
     */
    private fun ensureCompanion(owner: String, methodKey: String) {
        val ci = classInfoMap[owner] ?: return
        if (ci.fromInputJar) return
        neededLibraryCompanions.getOrPut(owner) { HashSet() }.add(methodKey)
    }

    private fun writeOutputJar() {
        // A bare output file name has a null parent; only create it when present.
        outputJar.parent?.let { Files.createDirectories(it) }
        // Reproducible builds: pin every entry timestamp (SOURCE_DATE_EPOCH
        // when set, else the zip epoch 1980-01-01) and emit entries in a
        // fixed order, so the tool's own output is deterministic.
        val fixedTime = System.getenv("SOURCE_DATE_EPOCH")?.toLongOrNull()?.let { it * 1000 } ?: 0L
        ZipInputStream(BufferedInputStream(Files.newInputStream(inputJar))).use { zis ->
            ZipOutputStream(BufferedOutputStream(Files.newOutputStream(outputJar))).use { zos ->
                val writtenEntries = HashSet<String>()
                for ((className, bytes) in outputClassBytes.toSortedMap()) {
                    val entryName = "$className.class"
                    zos.putNextEntry(ZipEntry(entryName).apply { time = fixedTime })
                    zos.write(bytes)
                    zos.closeEntry()
                    writtenEntries.add(entryName)
                }

                // Multi-release variants pass through untouched (see
                // analyzeInputJar): same class name as the base class, so
                // they live under their full entry path, not the class
                // name, and must be written out explicitly — the
                // non-class copy pass below skips anything ending in
                // ".class".
                for ((entryName, bytes) in passthroughEntries.toSortedMap()) {
                    if (writtenEntries.add(entryName)) {
                        zos.putNextEntry(ZipEntry(entryName).apply { time = fixedTime })
                        zos.write(bytes)
                        zos.closeEntry()
                    }
                }

                var entry: ZipEntry?
                val buffer = ByteArray(4096)
                while (zis.nextEntry.also { entry = it } != null) {
                    val currentEntry = entry!!
                    // Track non-class entries too: a duplicate resource in
                    // the input used to be emitted twice in the output.
                    if (!currentEntry.name.endsWith(".class") && writtenEntries.add(currentEntry.name)) {
                        val outEntry = ZipEntry(currentEntry.name).apply {
                            time = fixedTime
                            // Preserve the entry's shape; a STORED entry
                            // needs its size/crc up front, and only when the
                            // input actually carries them.
                            if (currentEntry.method == ZipEntry.STORED && currentEntry.size >= 0 && currentEntry.crc != -1L) {
                                method = ZipEntry.STORED
                                size = currentEntry.size
                                compressedSize = currentEntry.compressedSize
                                crc = currentEntry.crc
                            } else {
                                method = ZipEntry.DEFLATED
                            }
                            extra = currentEntry.extra
                            comment = currentEntry.comment
                        }
                        zos.putNextEntry(outEntry)
                        var len: Int
                        while (zis.read(buffer).also { len = it } != -1) {
                            zos.write(buffer, 0, len)
                        }
                        zos.closeEntry()
                    }
                }
            }
        }
    }

    private fun getClassInfo(className: String): ClassInfo? {
        val normalized = className.replace('.', '/')
        classInfoMap[normalized]?.let { return it }

        try {
            resolver.getResourceAsStream(normalized)?.use { isStream ->
                val cr = ClassReader(isStream)
                val cn = ClassNode()
                cr.accept(cn, ClassReader.SKIP_DEBUG or ClassReader.SKIP_FRAMES)

                val ci = ClassInfo().apply {
                    name = cn.name
                    superName = cn.superName
                    interfaces = cn.interfaces.toTypedArray()
                    isInterface = (cn.access and Opcodes.ACC_INTERFACE) != 0
                }

                for (mn in cn.methods) {
                    val key = mn.name + mn.desc
                    ci.declaredMethods.add(key)
                    ci.methods[key] = mn
                    if (ci.isInterface) {
                        if ((mn.access and Opcodes.ACC_STATIC) != 0) {
                            ci.staticMethods[key] = mn
                        } else if ((mn.access and Opcodes.ACC_ABSTRACT) == 0 && (mn.access and Opcodes.ACC_PRIVATE) == 0 && mn.name != "<init>" && mn.name != "<clinit>") {
                            ci.defaultMethods[key] = mn
                        }
                    }
                }
                classInfoMap[normalized] = ci
                return ci
            }
        } catch (e: IOException) {
            // A corrupt/unreadable classpath entry used to fail silently
            // (null -> Object fallback, call-site rewrites skipped). Say so.
            System.err.println("Desugar: warning: could not read class $normalized from the classpath: ${e.message}")
        }
        return null
    }

    // A ClassWriter that resolves common superclasses through the
    // desugarer's own classpath resolver instead of reflection.
    //
    // ASM's default getCommonSuperClass() calls Class.forName(), which
    // only sees the JVM's system classpath (the desugar jar itself).
    // That breaks on any class the input jar references but the JVM
    // cannot load — library types like org.xmlpull.v1.XmlPullParser,
    // and even classes inside the input jar itself. Resolving through
    // the resolver (which reads class bytes from the --classpath_entry
    // jars, the bootclasspath and the input jar) fixes it, and an
    // unresolvable type safely falls back to java/lang/Object (a
    // supertype of everything, so the frame stays valid).
    private inner class ResolverClassWriter(flags: Int) : ClassWriter(flags) {
        override fun getCommonSuperClass(type1: String, type2: String): String {
            if (type1 == type2) return type1
            val info1 = getClassInfo(type1) ?: return "java/lang/Object"
            val info2 = getClassInfo(type2) ?: return "java/lang/Object"
            if (info1.isInterface || info2.isInterface) {
                if (isAssignable(type1, type2)) return type2
                if (isAssignable(type2, type1)) return type1
                return "java/lang/Object"
            }
            val supers = HashSet<String>()
            var c: String? = type1
            // Visited sets: a cyclic superclass chain (corrupt input) used
            // to spin both loops forever and hang the build.
            while (c != null && supers.add(c)) {
                c = getClassInfo(c)?.superName
            }
            var d: String? = type2
            val seen2 = HashSet<String>()
            while (d != null && seen2.add(d)) {
                if (supers.contains(d)) return d
                d = getClassInfo(d)?.superName
            }
            return "java/lang/Object"
        }

        private fun isAssignable(from: String, to: String, visited: HashSet<String> = HashSet()): Boolean {
            if (from == to) return true
            if (!visited.add(from)) return false
            val info = getClassInfo(from) ?: return false
            info.superName?.let { if (isAssignable(it, to, visited)) return true }
            for (iface in info.interfaces) {
                if (isAssignable(iface, to, visited)) return true
            }
            return false
        }
    }

    // JLS 9.4.1 default-method resolution for bridge generation:
    //  - a method declared (concrete or abstract) anywhere up the
    //    class's own superclass chain shadows an interface default
    //    with the same signature — a class method always takes
    //    precedence over an interface default, so no bridge may
    //    override it (e.g. a class extending HashMap must keep
    //    HashMap's overrides, not Map's defaults). A private
    //    superclass method does not count: private methods are never
    //    inherited and never override (JLS 8.4.8), so the default
    //    still applies.
    //  - among the inherited defaults for one signature, the most
    //    specific subinterface's default wins: if B extends A and
    //    both declare default m, a class implementing A and B gets
    //    B's m. (Two unrelated defaults for one signature cannot
    //    occur in valid compiled code — javac rejects the class
    //    unless it overrides m — so the first candidate wins there.)
    private fun getInheritedDefaultMethods(className: String): List<DefaultMethodInfo> {
        val shadowed = HashSet<String>()
        var c: String? = className
        val seenClasses = HashSet<String>()
        while (c != null && seenClasses.add(c)) {
            val ci = getClassInfo(c) ?: break
            // Only classes in this chain can shadow: when className is
            // an interface (the INVOKESPECIAL fallback path) the chain
            // is just the interface itself, and its own defaults must
            // NOT shadow themselves.
            if (!ci.isInterface) {
                for ((key, mn) in ci.methods) {
                    if ((mn.access and Opcodes.ACC_PRIVATE) == 0) {
                        shadowed.add(key)
                    }
                }
            }
            c = ci.superName
        }

        val candidates = LinkedHashMap<String, MutableList<DefaultMethodInfo>>()
        collectDefaultMethods(className, candidates, HashSet())
        val list = ArrayList<DefaultMethodInfo>()
        for ((sig, defaults) in candidates) {
            if (!shadowed.contains(sig)) {
                list.add(mostSpecificDefault(defaults))
            }
        }
        return list
    }

    private fun collectDefaultMethods(
        className: String,
        candidates: MutableMap<String, MutableList<DefaultMethodInfo>>,
        visited: HashSet<String>
    ) {
        if (!visited.add(className)) return
        val ci = getClassInfo(className) ?: return

        if (ci.isInterface) {
            for (mn in ci.defaultMethods.values) {
                val key = mn.name + mn.desc
                candidates.getOrPut(key) { ArrayList() }.add(DefaultMethodInfo(mn, ci.name))
            }
        }

        for (iface in ci.interfaces) {
            collectDefaultMethods(iface, candidates, visited)
        }

        ci.superName?.let {
            collectDefaultMethods(it, candidates, visited)
        }
    }

    /** The most specific default for one signature: the candidate whose
     * owner is a subinterface of every other candidate's owner. */
    private fun mostSpecificDefault(candidates: List<DefaultMethodInfo>): DefaultMethodInfo {
        var best = candidates[0]
        for (i in 1 until candidates.size) {
            if (isSubinterfaceOf(candidates[i].owner, best.owner)) {
                best = candidates[i]
            }
        }
        return best
    }

    private fun isSubinterfaceOf(sub: String, superIface: String, visited: HashSet<String> = HashSet()): Boolean {
        if (sub == superIface) return true
        if (!visited.add(sub)) return false
        val ci = getClassInfo(sub) ?: return false
        for (iface in ci.interfaces) {
            if (isSubinterfaceOf(iface, superIface, visited)) return true
        }
        return false
    }

    private fun generateLambdaClass(
        lambdaClassName: String,
        interfaceName: String,
        samMethodName: String,
        samMethodType: Type,
        implMethod: Handle,
        capturedTypes: Array<Type>,
        serializable: Boolean = false
    ): ByteArray {
        val cw = ResolverClassWriter(ClassWriter.COMPUTE_MAXS or ClassWriter.COMPUTE_FRAMES)
        // A serializable lambda (see visitInvokeDynamicInsn) also
        // implements java.io.Serializable, or the lambda fails
        // instanceof/cast checks and serialization outright.
        val interfaces = if (serializable) arrayOf(interfaceName, "java/io/Serializable") else arrayOf(interfaceName)
        cw.visit(Opcodes.V1_7, Opcodes.ACC_PUBLIC or Opcodes.ACC_FINAL or Opcodes.ACC_SUPER,
            lambdaClassName, null, "java/lang/Object", interfaces)

        for (i in capturedTypes.indices) {
            cw.visitField(Opcodes.ACC_PRIVATE or Opcodes.ACC_FINAL, "arg$" + (i + 1),
                capturedTypes[i].descriptor, null, null).visitEnd()
        }

        val initDescriptor = Type.getMethodDescriptor(Type.VOID_TYPE, *capturedTypes)
        var mv = cw.visitMethod(Opcodes.ACC_PUBLIC, "<init>", initDescriptor, null, null)
        mv.visitCode()
        mv.visitVarInsn(Opcodes.ALOAD, 0)
        mv.visitMethodInsn(Opcodes.INVOKESPECIAL, "java/lang/Object", "<init>", "()V", false)
        // Captured values start at slot 1 (slot 0 is `this`), but a
        // long/double capture occupies TWO slots: accumulate the slot
        // index by each capture's size, or every capture after a wide
        // one loads from the wrong slot (VerifyError: "long_2nd is not
        // assignable to integer"). The get$Lambda factory below already
        // did this correctly; the constructor did not.
        var slot = 1
        for (i in capturedTypes.indices) {
            mv.visitVarInsn(Opcodes.ALOAD, 0)
            mv.visitVarInsn(capturedTypes[i].getOpcode(Opcodes.ILOAD), slot)
            mv.visitFieldInsn(Opcodes.PUTFIELD, lambdaClassName, "arg$" + (i + 1), capturedTypes[i].descriptor)
            slot += capturedTypes[i].size
        }
        mv.visitInsn(Opcodes.RETURN)
        mv.visitMaxs(0, 0)
        mv.visitEnd()

        val factoryDescriptor = Type.getMethodDescriptor(Type.getObjectType(interfaceName), *capturedTypes)
        mv = cw.visitMethod(Opcodes.ACC_PUBLIC or Opcodes.ACC_STATIC, "get\$Lambda", factoryDescriptor, null, null)
        mv.visitCode()
        mv.visitTypeInsn(Opcodes.NEW, lambdaClassName)
        mv.visitInsn(Opcodes.DUP)
        var varIdx = 0
        for (i in capturedTypes.indices) {
            mv.visitVarInsn(capturedTypes[i].getOpcode(Opcodes.ILOAD), varIdx)
            varIdx += capturedTypes[i].size
        }
        mv.visitMethodInsn(Opcodes.INVOKESPECIAL, lambdaClassName, "<init>", initDescriptor, false)
        mv.visitInsn(Opcodes.ARETURN)
        mv.visitMaxs(0, 0)
        mv.visitEnd()

        val interfaceMethodDescriptor = samMethodType.descriptor
        mv = cw.visitMethod(Opcodes.ACC_PUBLIC, samMethodName, interfaceMethodDescriptor, null, null)
        mv.visitCode()

        val implTag = implMethod.tag
        if (implTag == Opcodes.H_GETFIELD || implTag == Opcodes.H_PUTFIELD ||
            implTag == Opcodes.H_GETSTATIC || implTag == Opcodes.H_PUTSTATIC) {
            // A field reference (obj::field, Class::staticField) carries a
            // field, not a method, in the bootstrap handle. Generate a SAM
            // method that reads or writes the field.
            emitFieldAccess(mv, lambdaClassName, implMethod, capturedTypes, samMethodType)
        } else {
            emitMethodCall(mv, lambdaClassName, implMethod, capturedTypes, samMethodType)
        }

        mv.visitMaxs(0, 0)
        mv.visitEnd()

        cw.visitEnd()
        return cw.toByteArray()
    }

    /**
     * Emits the SAM method body for a method/constructor reference or a
     * lambda. The SAM method uses the *erased* signature, while the
     * implementation uses the *instantiated* one, so every argument (and
     * the return value) is adapted: a checkcast when the implementation
     * wants a narrower reference type, boxing/unboxing across the
     * primitive/reference boundary. Without this, any generic lambda
     * (e.g. Function<String,Integer>) generated unverifiable code.
     */
    private fun emitMethodCall(
        mv: MethodVisitor,
        lambdaClassName: String,
        implMethod: Handle,
        capturedTypes: Array<Type>,
        samMethodType: Type,
    ) {
        val implTag = implMethod.tag
        val invokeOpcode = when (implTag) {
            Opcodes.H_INVOKESTATIC -> Opcodes.INVOKESTATIC
            Opcodes.H_INVOKEVIRTUAL -> Opcodes.INVOKEVIRTUAL
            Opcodes.H_INVOKEINTERFACE -> Opcodes.INVOKEINTERFACE
            Opcodes.H_INVOKESPECIAL, Opcodes.H_NEWINVOKESPECIAL -> Opcodes.INVOKESPECIAL
            else -> throw IllegalArgumentException("Unsupported lambda method tag: $implTag")
        }

        val isConstructor = (implTag == Opcodes.H_NEWINVOKESPECIAL)
        val isStatic = (implTag == Opcodes.H_INVOKESTATIC)
        // An unbound instance reference (String::trim) has no captured
        // receiver: the first SAM argument IS the receiver.
        val receiverFromSamArg = !isStatic && !isConstructor && capturedTypes.isEmpty()
        if (isConstructor) {
            mv.visitTypeInsn(Opcodes.NEW, implMethod.owner)
            mv.visitInsn(Opcodes.DUP)
        }

        // Captured values first: for a bound reference captured[0] is the
        // receiver, for a static implementation they are the leading
        // parameters, in order.
        for (i in capturedTypes.indices) {
            mv.visitVarInsn(Opcodes.ALOAD, 0)
            mv.visitFieldInsn(Opcodes.GETFIELD, lambdaClassName, "arg$" + (i + 1), capturedTypes[i].descriptor)
        }

        val interfaceMethodArgs = Type.getArgumentTypes(samMethodType.descriptor)
        val implParamTypes = Type.getArgumentTypes(implMethod.desc)
        // SAM argument i maps to implementation parameter
        // (implParamOffset + i - samArgOffset).
        val samArgOffset = if (receiverFromSamArg) 1 else 0
        val implParamOffset = if (isStatic || isConstructor) capturedTypes.size else 0
        var localIdx = 1
        for (i in interfaceMethodArgs.indices) {
            mv.visitVarInsn(interfaceMethodArgs[i].getOpcode(Opcodes.ILOAD), localIdx)
            localIdx += interfaceMethodArgs[i].size
            if (i == 0 && receiverFromSamArg) {
                // Narrow the receiver to the class that declares the method.
                mv.visitTypeInsn(Opcodes.CHECKCAST, implMethod.owner)
            } else {
                val implParamIndex = implParamOffset + i - samArgOffset
                if (implParamIndex in implParamTypes.indices) {
                    adaptValue(mv, interfaceMethodArgs[i], implParamTypes[implParamIndex])
                }
            }
        }

        if (isConstructor) {
            mv.visitMethodInsn(Opcodes.INVOKESPECIAL, implMethod.owner, "<init>", implMethod.desc, false)
        } else {
            mv.visitMethodInsn(invokeOpcode, implMethod.owner, implMethod.name, implMethod.desc,
                implTag == Opcodes.H_INVOKEINTERFACE)
        }

        // Adapt the implementation's return value to the SAM's return type
        // (boxing a primitive result, narrowing a reference one). For a
        // constructor the new object is already on the stack.
        val samReturn = Type.getReturnType(samMethodType.descriptor)
        if (!isConstructor) {
            adaptValue(mv, Type.getReturnType(implMethod.desc), samReturn)
        }
        mv.visitInsn(samReturn.getOpcode(Opcodes.IRETURN))
    }

    /**
     * Emits the SAM method body for a field reference: a getter reads the
     * field, a setter writes it. The receiver is a captured value for a
     * bound reference (obj::field) or the first SAM argument for an
     * unbound one (Foo::field).
     */
    private fun emitFieldAccess(
        mv: MethodVisitor,
        lambdaClassName: String,
        implMethod: Handle,
        capturedTypes: Array<Type>,
        samMethodType: Type,
    ) {
        val implTag = implMethod.tag
        val isStatic = implTag == Opcodes.H_GETSTATIC || implTag == Opcodes.H_PUTSTATIC
        val isGetter = implTag == Opcodes.H_GETFIELD || implTag == Opcodes.H_GETSTATIC
        val fieldType = Type.getType(implMethod.desc)
        val samArgs = Type.getArgumentTypes(samMethodType.descriptor)

        val receiverFromSamArg = !isStatic && capturedTypes.isEmpty()
        if (!isStatic) {
            if (receiverFromSamArg) {
                mv.visitVarInsn(Opcodes.ALOAD, 1)
                mv.visitTypeInsn(Opcodes.CHECKCAST, implMethod.owner)
            } else {
                mv.visitVarInsn(Opcodes.ALOAD, 0)
                mv.visitFieldInsn(Opcodes.GETFIELD, lambdaClassName, "arg$1", capturedTypes[0].descriptor)
            }
        }

        if (isGetter) {
            if (isStatic) {
                mv.visitFieldInsn(Opcodes.GETSTATIC, implMethod.owner, implMethod.name, implMethod.desc)
            } else {
                mv.visitFieldInsn(Opcodes.GETFIELD, implMethod.owner, implMethod.name, implMethod.desc)
            }
            // The field's type is the instantiated return type; adapt it to
            // the SAM's erased return type (boxing a primitive field).
            val samReturn = Type.getReturnType(samMethodType.descriptor)
            adaptValue(mv, fieldType, samReturn)
            mv.visitInsn(samReturn.getOpcode(Opcodes.IRETURN))
        } else {
            // Setter: the value is the last SAM argument (after the
            // receiver, when the receiver comes from a SAM argument).
            val valueArgIndex = if (receiverFromSamArg) 1 else 0
            require(valueArgIndex < samArgs.size) {
                "Field setter reference ${implMethod.owner}.${implMethod.name} has no value argument"
            }
            var localIdx = 1
            for (i in 0 until valueArgIndex) localIdx += samArgs[i].size
            mv.visitVarInsn(samArgs[valueArgIndex].getOpcode(Opcodes.ILOAD), localIdx)
            adaptValue(mv, samArgs[valueArgIndex], fieldType)
            if (isStatic) {
                mv.visitFieldInsn(Opcodes.PUTSTATIC, implMethod.owner, implMethod.name, implMethod.desc)
            } else {
                mv.visitFieldInsn(Opcodes.PUTFIELD, implMethod.owner, implMethod.name, implMethod.desc)
            }
            mv.visitInsn(Opcodes.RETURN)
        }
    }

    /**
     * Adapts a value of type [from] to type [to]: a checkcast when the
     * target is a narrower reference type, boxing when a primitive value
     * must become a reference, unboxing for the reverse. A void source
     * (a constructor's new object is already on the stack) is a no-op.
     */
    private fun adaptValue(mv: MethodVisitor, from: Type, to: Type) {
        if (from == to || from.sort == Type.VOID || to.sort == Type.VOID) return
        if (to.sort == Type.OBJECT || to.sort == Type.ARRAY) {
            if (from.sort != Type.OBJECT && from.sort != Type.ARRAY) {
                boxPrimitive(mv, from)
                // A boxed primitive only needs a checkcast when the target
                // is not the wrapper itself (and never to java/lang/Object).
                val wrapper = boxedType(from)
                if (wrapper.internalName != to.internalName && to.internalName != "java/lang/Object") {
                    mv.visitTypeInsn(Opcodes.CHECKCAST, to.internalName)
                }
            } else if (to.internalName != "java/lang/Object") {
                mv.visitTypeInsn(Opcodes.CHECKCAST, to.internalName)
            }
            return
        }
        // Primitive target: unbox a reference source.
        if (from.sort == Type.OBJECT || from.sort == Type.ARRAY) {
            val wrapper = boxedType(to)
            mv.visitTypeInsn(Opcodes.CHECKCAST, wrapper.internalName)
            unboxPrimitive(mv, to)
        }
        // Primitive -> different primitive never occurs for a lambda
        // (javac's instantiated types already match); leave it as-is.
    }

    private fun boxPrimitive(mv: MethodVisitor, type: Type) {
        when (type.sort) {
            Type.INT -> mv.visitMethodInsn(Opcodes.INVOKESTATIC, "java/lang/Integer", "valueOf", "(I)Ljava/lang/Integer;", false)
            Type.LONG -> mv.visitMethodInsn(Opcodes.INVOKESTATIC, "java/lang/Long", "valueOf", "(J)Ljava/lang/Long;", false)
            Type.FLOAT -> mv.visitMethodInsn(Opcodes.INVOKESTATIC, "java/lang/Float", "valueOf", "(F)Ljava/lang/Float;", false)
            Type.DOUBLE -> mv.visitMethodInsn(Opcodes.INVOKESTATIC, "java/lang/Double", "valueOf", "(D)Ljava/lang/Double;", false)
            Type.BOOLEAN -> mv.visitMethodInsn(Opcodes.INVOKESTATIC, "java/lang/Boolean", "valueOf", "(Z)Ljava/lang/Boolean;", false)
            Type.BYTE -> mv.visitMethodInsn(Opcodes.INVOKESTATIC, "java/lang/Byte", "valueOf", "(B)Ljava/lang/Byte;", false)
            Type.CHAR -> mv.visitMethodInsn(Opcodes.INVOKESTATIC, "java/lang/Character", "valueOf", "(C)Ljava/lang/Character;", false)
            Type.SHORT -> mv.visitMethodInsn(Opcodes.INVOKESTATIC, "java/lang/Short", "valueOf", "(S)Ljava/lang/Short;", false)
        }
    }

    private fun boxedType(type: Type): Type = when (type.sort) {
        Type.INT -> Type.getObjectType("java/lang/Integer")
        Type.LONG -> Type.getObjectType("java/lang/Long")
        Type.FLOAT -> Type.getObjectType("java/lang/Float")
        Type.DOUBLE -> Type.getObjectType("java/lang/Double")
        Type.BOOLEAN -> Type.getObjectType("java/lang/Boolean")
        Type.BYTE -> Type.getObjectType("java/lang/Byte")
        Type.CHAR -> Type.getObjectType("java/lang/Character")
        Type.SHORT -> Type.getObjectType("java/lang/Short")
        else -> type
    }

    private fun unboxPrimitive(mv: MethodVisitor, type: Type) {
        when (type.sort) {
            Type.INT -> mv.visitMethodInsn(Opcodes.INVOKEVIRTUAL, "java/lang/Integer", "intValue", "()I", false)
            Type.LONG -> mv.visitMethodInsn(Opcodes.INVOKEVIRTUAL, "java/lang/Long", "longValue", "()J", false)
            Type.FLOAT -> mv.visitMethodInsn(Opcodes.INVOKEVIRTUAL, "java/lang/Float", "floatValue", "()F", false)
            Type.DOUBLE -> mv.visitMethodInsn(Opcodes.INVOKEVIRTUAL, "java/lang/Double", "doubleValue", "()D", false)
            Type.BOOLEAN -> mv.visitMethodInsn(Opcodes.INVOKEVIRTUAL, "java/lang/Boolean", "booleanValue", "()Z", false)
            Type.BYTE -> mv.visitMethodInsn(Opcodes.INVOKEVIRTUAL, "java/lang/Byte", "byteValue", "()B", false)
            Type.CHAR -> mv.visitMethodInsn(Opcodes.INVOKEVIRTUAL, "java/lang/Character", "charValue", "()C", false)
            Type.SHORT -> mv.visitMethodInsn(Opcodes.INVOKEVIRTUAL, "java/lang/Short", "shortValue", "()S", false)
        }
    }

    inner class ClassDesugarVisitor(
        api: Int,
        classVisitor: ClassVisitor,
        private val className: String,
        private val classInfo: ClassInfo?,
        private val lambdaImplMethods: Set<String> = emptySet()
    ) : ClassVisitor(api, classVisitor) {
        private var isCompanionGenerated = false
        private var companionWriter: ClassWriter? = null

        /**
         * Handle rewrites for lambda implementations that move into this
         * class's $-CC companion (interfaces only). A lambda implementation
         * method of an interface cannot stay in the interface: at class
         * version 1.7 an interface may only declare abstract methods, so
         * a concrete (or private) method left there is a ClassFormatError.
         * Static and default implementations move with their descriptor
         * unchanged (static) or with the receiver prepended (default /
         * private instance lambda method); the invokedynamic handle is
         * rewritten to the static companion method. Keyed by
         * "owner#name+desc", as MethodDesugarVisitor expects.
         */
        private val interfaceLambdaImplRewrites: Map<String, Handle> =
            if (classInfo?.isInterface == true) {
                lambdaImplMethods.mapNotNull { key ->
                    val mn = classInfo.methods[key] ?: return@mapNotNull null
                    val isStatic = (mn.access and Opcodes.ACC_STATIC) != 0
                    val isPrivate = (mn.access and Opcodes.ACC_PRIVATE) != 0
                    val isSynthetic = (mn.access and Opcodes.ACC_SYNTHETIC) != 0
                    val isDefault = (mn.access and Opcodes.ACC_ABSTRACT) == 0 && !isPrivate &&
                        mn.name != "<init>" && mn.name != "<clinit>"
                    val replacement = when {
                        isStatic -> Handle(Opcodes.H_INVOKESTATIC, "$className\$-CC", mn.name, mn.desc, false)
                        isDefault || (isPrivate && isSynthetic) -> {
                            val args = Type.getArgumentTypes(mn.desc)
                            val newArgs = arrayOf(Type.getObjectType(className), *args)
                            val newDesc = Type.getMethodDescriptor(Type.getReturnType(mn.desc), *newArgs)
                            Handle(Opcodes.H_INVOKESTATIC, "$className\$-CC", mn.name, newDesc, false)
                        }
                        // A genuine private helper (non-synthetic) that is
                        // only ever used as a method reference: it stays in
                        // the interface, and the generated lambda cannot
                        // call it. Cannot occur in Java 8 source (private
                        // interface methods are Java 9+); visitMethod below
                        // now fails loudly on it instead of shipping a jar
                        // that dies at runtime with ClassFormatError.
                        else -> null
                    }
                    replacement?.let { "$className#$key" to it }
                }.toMap()
            } else emptyMap()

        private fun initCompanionWriter() {
            val companionName = "$className\$-CC"
            val cwCc = ResolverClassWriter(ClassWriter.COMPUTE_MAXS or ClassWriter.COMPUTE_FRAMES)
            cwCc.visit(Opcodes.V1_7, Opcodes.ACC_PUBLIC or Opcodes.ACC_SYNTHETIC, companionName, null, "java/lang/Object", null)
            companionWriter = cwCc
            isCompanionGenerated = true
        }

        override fun visit(version: Int, access: Int, name: String, signature: String?, superName: String?, interfaces: Array<String>?) {
            super.visit(Opcodes.V1_7, access, name, signature, superName, interfaces)
        }

        // Java 9+ features with no Java 7 equivalent: fail loudly here
        // instead of emitting a jar that is silently broken. A record
        // forced to V1_7 keeps its Record attribute but the JVM ignores
        // it below class version 60, so isRecord() goes false and
        // getRecordComponents() returns null; a sealed class likewise
        // loses its PermittedSubclasses (isSealed() false). There is no
        // faithful V1_7 form of either, so refusing is the honest
        // behaviour — the same reason minSdk >= 24 skips desugaring
        // entirely (see run()).
        override fun visitRecordComponent(
            name: String?,
            descriptor: String?,
            signature: String?
        ): RecordComponentVisitor? {
            throw IllegalStateException(
                "Desugar cannot desugar $className: it is a record (Java 16+), which has no Java 7 " +
                "equivalent — forcing it to class version 1.7 would silently drop its record components " +
                "(isRecord() false, getRecordComponents() null). Remove the record or raise minSdk to 24+."
            )
        }

        override fun visitPermittedSubclass(permittedSubclass: String?) {
            throw IllegalStateException(
                "Desugar cannot desugar $className: it is a sealed class (Java 17+), which has no Java 7 " +
                "equivalent — forcing it to class version 1.7 would silently drop its permitted subclasses " +
                "(isSealed() false). Remove the sealed modifier or raise minSdk to 24+."
            )
        }

        override fun visitMethod(access: Int, name: String, desc: String, signature: String?, exceptions: Array<String>?): MethodVisitor? {
            // A lambda's synthetic implementation method is private, but the
            // generated $$Lambda$ class (a different class, same package)
            // calls it: strip the private flag or the call fails at runtime
            // with IllegalAccessError. Package-private is enough for a
            // class — but an interface method must be public or private,
            // so in an interface the method becomes public instead.
            val effectiveAccess =
                if (lambdaImplMethods.contains(name + desc)) {
                    val stripped = access and Opcodes.ACC_PRIVATE.inv()
                    if (classInfo?.isInterface == true) stripped or Opcodes.ACC_PUBLIC else stripped
                } else access

            if (classInfo != null && classInfo.isInterface) {
                // NB: privateness is judged on the ORIGINAL access flags.
                // A lambda implementation method has its private flag
                // stripped above (effectiveAccess), so judging it there
                // would mistake it for a default method and move it to the
                // companion with a bogus abstract stub left behind.
                val isStatic = (access and Opcodes.ACC_STATIC) != 0
                // A private method is not a default method: it stays in the
                // interface (only its own methods can call it). Treating it
                // as a default used to move it to the companion and leave a
                // bogus abstract stub behind.
                val isDefault = (access and Opcodes.ACC_ABSTRACT) == 0 &&
                    (access and Opcodes.ACC_PRIVATE) == 0 &&
                    name != "<init>" && name != "<clinit>"
                // A private synthetic instance method that implements a
                // lambda: it cannot stay in the interface (at class version
                // 1.7 an interface may only declare abstract methods), so
                // it moves to the companion as a static method, receiver
                // first, with no abstract stub left behind.
                val isPrivateLambdaImpl = (access and Opcodes.ACC_PRIVATE) != 0 &&
                    (access and Opcodes.ACC_STATIC) == 0 &&
                    (access and Opcodes.ACC_SYNTHETIC) != 0 &&
                    lambdaImplMethods.contains(name + desc)

                if (isStatic || isDefault) {
                    if (!isCompanionGenerated) {
                        initCompanionWriter()
                    }
                    val companionName = "$className\$-CC"

                    if (isStatic) {
                        val mvCc = companionWriter!!.visitMethod(effectiveAccess, name, desc, signature, exceptions)
                        return MethodDesugarVisitor(api, mvCc, companionName, interfaceLambdaImplRewrites)
                    } else {
                        val args = Type.getArgumentTypes(desc)
                        val newArgs = arrayOf(Type.getObjectType(className), *args)
                        val companionDesc = Type.getMethodDescriptor(Type.getReturnType(desc), *newArgs)
                        val newAccess = (effectiveAccess and Opcodes.ACC_PUBLIC.inv()) or Opcodes.ACC_PUBLIC or Opcodes.ACC_STATIC

                        val mvCc = companionWriter!!.visitMethod(newAccess, name, companionDesc, signature, exceptions)
                        super.visitMethod(effectiveAccess or Opcodes.ACC_ABSTRACT, name, desc, signature, exceptions)?.visitEnd()
                        return MethodDesugarVisitor(api, mvCc, companionName, interfaceLambdaImplRewrites)
                    }
                }

                if (isPrivateLambdaImpl) {
                    if (!isCompanionGenerated) {
                        initCompanionWriter()
                    }
                    val companionName = "$className\$-CC"
                    val args = Type.getArgumentTypes(desc)
                    val newArgs = arrayOf(Type.getObjectType(className), *args)
                    val companionDesc = Type.getMethodDescriptor(Type.getReturnType(desc), *newArgs)
                    val newAccess = (access and Opcodes.ACC_PRIVATE.inv() and Opcodes.ACC_PUBLIC.inv()) or Opcodes.ACC_PUBLIC or Opcodes.ACC_STATIC
                    val mvCc = companionWriter!!.visitMethod(newAccess, name, companionDesc, signature, exceptions)
                    return MethodDesugarVisitor(api, mvCc, companionName, interfaceLambdaImplRewrites)
                }

                // A genuine private instance method (Java 9+) that is not
                // a synthetic lambda implementation: it cannot move to the
                // companion and cannot stay in the interface either — at
                // class version 1.7 an interface method must be abstract
                // or (public) static, so leaving it here ships a jar that
                // fails at runtime with ClassFormatError ("illegal
                // modifiers: 0x2"). Fail here, loudly, instead.
                if ((access and Opcodes.ACC_PRIVATE) != 0 && (access and Opcodes.ACC_STATIC) == 0) {
                    throw IllegalStateException(
                        "Desugar cannot desugar $className: private interface method $name$desc is a Java 9+ " +
                        "feature with no Java 7 equivalent — it would stay in the interface and the class " +
                        "would fail to load (ClassFormatError: illegal modifiers). Make the method public, " +
                        "move it out of the interface, or raise minSdk to 24+."
                    )
                }
            }

            val mv = super.visitMethod(effectiveAccess, name, desc, signature, exceptions) ?: return null
            return MethodDesugarVisitor(api, mv, className)
        }

        override fun visitEnd() {
            if (isCompanionGenerated && companionWriter != null) {
                val companionName = "$className\$-CC"
                companionWriter!!.visitEnd()
                generatedLambdaClasses[companionName] = companionWriter!!.toByteArray()
            }

            if (classInfo != null && !classInfo.isInterface) {
                val inheritedDefaults = getInheritedDefaultMethods(className)
                for (dmi in inheritedDefaults) {
                    val mn = dmi.methodNode
                    val methodKey = mn.name + mn.desc
                    if (!classInfo.declaredMethods.contains(methodKey)) {
                        val companionName = "${dmi.owner}\$-CC"
                        val args = Type.getArgumentTypes(mn.desc)
                        val newArgs = arrayOf(Type.getObjectType(dmi.owner), *args)
                        val companionDesc = Type.getMethodDescriptor(Type.getReturnType(mn.desc), *newArgs)

                        val mv = super.visitMethod(Opcodes.ACC_PUBLIC or Opcodes.ACC_SYNTHETIC, mn.name, mn.desc, null, null) ?: continue
                        mv.visitCode()
                        mv.visitVarInsn(Opcodes.ALOAD, 0)
                        var localIdx = 1
                        for (arg in args) {
                            mv.visitVarInsn(arg.getOpcode(Opcodes.ILOAD), localIdx)
                            localIdx += arg.size
                        }
                        mv.visitMethodInsn(Opcodes.INVOKESTATIC, companionName, mn.name, companionDesc, false)
                        val retType = Type.getReturnType(mn.desc)
                        mv.visitInsn(retType.getOpcode(Opcodes.IRETURN))
                        mv.visitMaxs(0, 0)
                        mv.visitEnd()
                    }
                }
            }
            super.visitEnd()
        }
    }

    inner class MethodDesugarVisitor(
        api: Int,
        methodVisitor: MethodVisitor,
        private val className: String,
        /**
         * Rewrites lambda implementation handles: "owner#name+desc" -> the
         * replacement handle. Used when a library interface's default
         * method is moved into a $-CC companion: its synthetic lambda
         * methods are copied into the companion too, and the handle has
         * to point at the copy (the original is private to the library
         * interface, which is never transformed). An instance lambda
         * method is copied as a static method with the receiver prepended,
         * so its replacement handle is H_INVOKESTATIC with the widened
         * descriptor.
         */
        private val implOwnerRewrite: Map<String, Handle> = emptyMap()
    ) : MethodVisitor(api, methodVisitor) {
        override fun visitInvokeDynamicInsn(name: String, descriptor: String, bootstrapMethodHandle: Handle, vararg bootstrapMethodArguments: Any) {
            if (bootstrapMethodHandle.owner == "java/lang/invoke/LambdaMetafactory") {
                val lambdaClassName = className + "\$\$Lambda\$" + (lambdaCounter++)

                val functionalInterface = Type.getReturnType(descriptor)
                val interfaceName = functionalInterface.internalName

                val samMethodType = bootstrapMethodArguments[0] as Type
                val rawImplMethod = bootstrapMethodArguments[1] as Handle
                val rewriteKey = rawImplMethod.owner + "#" + rawImplMethod.name + rawImplMethod.desc
                val implMethod = implOwnerRewrite[rewriteKey] ?: rawImplMethod

                val capturedTypes = Type.getArgumentTypes(descriptor)

                // A serializable lambda ((Runnable & Serializable) () -> ...):
                // javac emits altMetafactory with FLAG_SERIALIZABLE (bit 0
                // of the flags argument, bootstrap args index 3). The
                // generated class must implement java.io.Serializable too,
                // or the lambda fails instanceof/cast checks and
                // serialization (ClassCastException / NotSerializableException).
                // The `interface T extends Runnable, Serializable` form needs
                // no flag: the generated class inherits Serializable through
                // the SAM interface. Other altMetafactory flags (markers,
                // bridges) are not handled: a lambda cast to an intersection
                // with a non-Serializable marker interface still loses it.
                val serializable = bootstrapMethodHandle.name == "altMetafactory" &&
                    bootstrapMethodArguments.size > 3 &&
                    (bootstrapMethodArguments[3] as? Int)?.let { it and 1 != 0 } == true

                val lambdaClassBytes = generateLambdaClass(
                    lambdaClassName, interfaceName, name, samMethodType, implMethod, capturedTypes, serializable
                )
                generatedLambdaClasses[lambdaClassName] = lambdaClassBytes

                val factoryDescriptor = Type.getMethodDescriptor(functionalInterface, *capturedTypes)
                super.visitMethodInsn(Opcodes.INVOKESTATIC, lambdaClassName, "get\$Lambda", factoryDescriptor, false)
            } else {
                super.visitInvokeDynamicInsn(name, descriptor, bootstrapMethodHandle, *bootstrapMethodArguments)
            }
        }

        override fun visitMethodInsn(opcode: Int, owner: String, name: String, descriptor: String, isInterface: Boolean) {
            if (opcode == Opcodes.INVOKESTATIC && isInterface) {
                val ci = getClassInfo(owner)
                if (ci != null && ci.staticMethods.containsKey(name + descriptor)) {
                    ensureCompanion(owner, name + descriptor)
                    super.visitMethodInsn(opcode, "$owner\$-CC", name, descriptor, false)
                    return
                }
            }

            if (opcode == Opcodes.INVOKESPECIAL && isInterface) {
                val ci = getClassInfo(owner)
                if (ci != null) {
                    val key = name + descriptor
                    // The default method may be declared on this interface
                    // itself, or inherited from a superinterface and invoked
                    // through this (sub)interface: find the interface that
                    // actually declares it.
                    val declaringOwner: String? = when {
                        ci.defaultMethods.containsKey(key) -> owner
                        else -> getInheritedDefaultMethods(owner)
                            .firstOrNull { it.methodNode.name == name && it.methodNode.desc == descriptor }?.owner
                    }
                    if (declaringOwner != null) {
                        ensureCompanion(declaringOwner, key)
                        val args = Type.getArgumentTypes(descriptor)
                        val newArgs = arrayOf(Type.getObjectType(declaringOwner), *args)
                        val newDesc = Type.getMethodDescriptor(Type.getReturnType(descriptor), *newArgs)
                        // The companion method is static, so this must be
                        // INVOKESTATIC: INVOKESPECIAL on a static method
                        // fails verification ("Illegal type at constant
                        // pool entry").
                        super.visitMethodInsn(Opcodes.INVOKESTATIC, "$declaringOwner\$-CC", name, newDesc, false)
                        return
                    }
                }
            }

            super.visitMethodInsn(opcode, owner, name, descriptor, isInterface)
        }
    }
}

class ClassPathResolver {
    private val files = ArrayList<File>()

    /**
     * Open ZipFiles, one per archive entry: getResourceAsStream used
     * to open a fresh ZipFile for every lookup (frame computation does
     * many lookups), and closed it when the returned stream closed.
     * The cached files are closed by [close] at the end of a run, so
     * a returned stream must NOT close its zip anymore.
     */
    private val openZips = HashMap<File, ZipFile>()

    fun addEntry(path: String?) {
        if (!path.isNullOrBlank()) {
            files.add(File(path))
        }
    }

    @Throws(IOException::class)
    fun getResourceAsStream(className: String): InputStream? {
        val classResource = className.replace('.', '/') + ".class"
        for (file in files) {
            if (file.isDirectory) {
                val classFile = File(file, classResource)
                if (classFile.exists()) {
                    return FileInputStream(classFile)
                }
            } else if (file.isFile && (file.name.endsWith(".jar") || file.name.endsWith(".zip") || file.name.endsWith(".jmod"))) {
                val zip = openZips.getOrPut(file) { ZipFile(file) }
                val entry = zip.getEntry(classResource)
                    ?: if (file.name.endsWith(".jmod")) zip.getEntry("classes/$classResource") else null
                if (entry != null) {
                    return zip.getInputStream(entry)
                }
            }
        }
        return null
    }

    /** Closes every ZipFile opened by [getResourceAsStream]. */
    fun close() {
        for (zip in openZips.values) {
            try {
                zip.close()
            } catch (_: IOException) {
                // Best effort at shutdown of a run; the run's own
                // result must not be masked by a close failure.
            }
        }
        openZips.clear()
    }
}

/** Prints [message] and exits with code 2 (bad invocation). */
fun fail(message: String): Nothing {
    System.err.println("Desugar: $message")
    System.exit(2)
    throw IllegalStateException("unreachable")
}

fun main(args: Array<String>) {
    val expandedArgs = ArrayList<String>()
    for (arg in args) {
        if (arg.startsWith("@")) {
            val argFile = Paths.get(arg.substring(1))
            try {
                // Blank lines (including whitespace-only ones) are
                // skipped: an empty line used to become an empty arg,
                // which the flag parser below rejected as
                // "unknown flag ''" — a trailing blank line in the
                // argfile failed the whole desugar run for no reason.
                // (The Go caller never writes blank lines, but the
                // tool must not die on them either.)
                for (line in Files.readAllLines(argFile)) {
                    if (line.isNotBlank()) expandedArgs.add(line)
                }
            } catch (e: IOException) {
                System.err.println("Failed to read args file: $argFile")
                e.printStackTrace()
                System.exit(1)
            }
        } else {
            expandedArgs.add(arg)
        }
    }

    var input: Path? = null
    var output: Path? = null
    val cp = ArrayList<String>()
    val bcp = ArrayList<String>()
    // Default for direct CLI invocation only: the Go CLI always passes
    // --min_sdk_version explicitly. 19 is the floor this desugarer was
    // written for — below API 24 lambdas and default/static interface
    // methods need rewriting, and 19 is the lowest minSdk the tool
    // targets (older targets are untested).
    var minSdk = 19

    var i = 0
    while (i < expandedArgs.size) {
        val arg = expandedArgs[i]
        // A value flag with nothing after it used to throw
        // IndexOutOfBoundsException outside the try/catch below.
        fun nextValue(flag: String): String {
            if (i + 1 >= expandedArgs.size) fail("$flag needs a value")
            return expandedArgs[++i]
        }
        when (arg) {
            "--input" -> input = Paths.get(nextValue(arg))
            "--output" -> output = Paths.get(nextValue(arg))
            "--classpath_entry" -> cp.add(nextValue(arg))
            "--bootclasspath_entry" -> bcp.add(nextValue(arg))
            "--min_sdk_version" -> {
                val raw = nextValue(arg)
                minSdk = raw.toIntOrNull() ?: fail("--min_sdk_version needs an integer, got '$raw'")
            }
            // Accepted for compatibility: the Go CLI passes these two on
            // every run, so warning about them here would print a stderr
            // warning on every desugar run. They are NOT implemented
            // here — try-with-resources desugaring and bridge copying
            // are left to D8/R8 downstream — and that is intentional,
            // not something the caller needs to be told about each time.
            "--desugar_try_with_resources_if_needed", "--copy_bridges_from_classpath" -> {
                // Accepted and intentionally ignored; see above.
            }
            else -> fail("unknown flag '$arg' (did you mean --classpath_entry?); refusing to guess")
        }
        i++
    }

    if (input == null || output == null) {
        System.err.println("Usage: Desugar --input <input.jar> --output <output.jar> [--classpath_entry <cp>] [--bootclasspath_entry <bcp>] [--min_sdk_version <sdk>]")
        System.exit(1)
    }

    try {
        println("Starting clean-room desugaring of: $input")
        val desugarer = Desugar(input!!, output!!, cp, bcp, minSdk)
        desugarer.run()
        println("Desugaring completed successfully. Output written to: $output")
    } catch (e: Exception) {
        System.err.println("Desugaring failed with exception:")
        e.printStackTrace()
        System.exit(1)
    }
}
