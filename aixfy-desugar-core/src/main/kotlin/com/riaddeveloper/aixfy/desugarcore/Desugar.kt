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
    val declaredMethods = HashSet<String>() // name + desc
    val defaultMethods = HashMap<String, MethodNode>() // name + desc -> node
    val staticMethods = HashMap<String, MethodNode>() // name + desc -> node
}

class DefaultMethodInfo(val methodNode: MethodNode, val owner: String)

class Desugar(
    private val inputJar: Path,
    private val outputJar: Path,
    classpath: List<String>,
    bootclasspath: List<String>,
    private val minSdk: Int
) {
    private val classInfoMap = HashMap<String, ClassInfo>()
    private val outputClassBytes = HashMap<String, ByteArray>()
    private val generatedLambdaClasses = HashMap<String, ByteArray>()
    private var lambdaCounter = 0

    private val resolver = ClassPathResolver().apply {
        classpath.forEach { addEntry(it) }
        bootclasspath.forEach { addEntry(it) }
        addEntry(inputJar.toString())
    }

    fun run() {
        analyzeInputJar()
        transformClasses()
        writeOutputJar()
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
                    val cr = ClassReader(bytes)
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

                        if (ci.isInterface) {
                            if ((mn.access and Opcodes.ACC_STATIC) != 0) {
                                ci.staticMethods[key] = mn
                            } else if ((mn.access and Opcodes.ACC_ABSTRACT) == 0 && mn.name != "<init>" && mn.name != "<clinit>") {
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
            val cv = ClassDesugarVisitor(Opcodes.ASM9, cw, className, ci)
            cr.accept(cv, 0)

            transformedClasses[className] = cw.toByteArray()
        }

        outputClassBytes.putAll(transformedClasses)
        outputClassBytes.putAll(generatedLambdaClasses)
    }

    private fun writeOutputJar() {
        Files.createDirectories(outputJar.parent)
        ZipInputStream(BufferedInputStream(Files.newInputStream(inputJar))).use { zis ->
            ZipOutputStream(BufferedOutputStream(Files.newOutputStream(outputJar))).use { zos ->
                val writtenEntries = HashSet<String>()
                for ((className, bytes) in outputClassBytes) {
                    val entryName = "$className.class"
                    zos.putNextEntry(ZipEntry(entryName))
                    zos.write(bytes)
                    zos.closeEntry()
                    writtenEntries.add(entryName)
                }

                var entry: ZipEntry?
                val buffer = ByteArray(4096)
                while (zis.nextEntry.also { entry = it } != null) {
                    val currentEntry = entry!!
                    if (!currentEntry.name.endsWith(".class") && !writtenEntries.contains(currentEntry.name)) {
                        val outEntry = ZipEntry(currentEntry.name).apply {
                            time = currentEntry.time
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
                    if (ci.isInterface) {
                        if ((mn.access and Opcodes.ACC_STATIC) != 0) {
                            ci.staticMethods[key] = mn
                        } else if ((mn.access and Opcodes.ACC_ABSTRACT) == 0 && mn.name != "<init>" && mn.name != "<clinit>") {
                            ci.defaultMethods[key] = mn
                        }
                    }
                }
                classInfoMap[normalized] = ci
                return ci
            }
        } catch (e: IOException) {
            // Ignore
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
            while (c != null) {
                supers.add(c)
                c = getClassInfo(c)?.superName
            }
            var d: String? = type2
            while (d != null) {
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

    private fun getInheritedDefaultMethods(className: String): List<DefaultMethodInfo> {
        val list = ArrayList<DefaultMethodInfo>()
        val visited = HashSet<String>()
        val addedSignatures = HashSet<String>()
        collectDefaultMethods(className, list, visited, addedSignatures)
        return list
    }

    private fun collectDefaultMethods(
        className: String,
        list: ArrayList<DefaultMethodInfo>,
        visited: HashSet<String>,
        addedSignatures: HashSet<String>
    ) {
        if (visited.contains(className)) return
        visited.add(className)

        val ci = getClassInfo(className) ?: return

        if (ci.isInterface) {
            for (mn in ci.defaultMethods.values) {
                val key = mn.name + mn.desc
                if (!addedSignatures.contains(key)) {
                    list.add(DefaultMethodInfo(mn, ci.name))
                    addedSignatures.add(key)
                }
            }
        }

        for (iface in ci.interfaces) {
            collectDefaultMethods(iface, list, visited, addedSignatures)
        }

        ci.superName?.let {
            collectDefaultMethods(it, list, visited, addedSignatures)
        }
    }

    private fun generateLambdaClass(
        lambdaClassName: String,
        interfaceName: String,
        samMethodName: String,
        samMethodType: Type,
        implMethod: Handle,
        instantiatedMethodType: Type,
        capturedTypes: Array<Type>
    ): ByteArray {
        val cw = ResolverClassWriter(ClassWriter.COMPUTE_MAXS or ClassWriter.COMPUTE_FRAMES)
        cw.visit(Opcodes.V1_7, Opcodes.ACC_PUBLIC or Opcodes.ACC_FINAL or Opcodes.ACC_SUPER,
            lambdaClassName, null, "java/lang/Object", arrayOf(interfaceName))

        for (i in capturedTypes.indices) {
            cw.visitField(Opcodes.ACC_PRIVATE or Opcodes.ACC_FINAL, "arg$" + (i + 1),
                capturedTypes[i].descriptor, null, null).visitEnd()
        }

        val initDescriptor = Type.getMethodDescriptor(Type.VOID_TYPE, *capturedTypes)
        var mv = cw.visitMethod(Opcodes.ACC_PUBLIC, "<init>", initDescriptor, null, null)
        mv.visitCode()
        mv.visitVarInsn(Opcodes.ALOAD, 0)
        mv.visitMethodInsn(Opcodes.INVOKESPECIAL, "java/lang/Object", "<init>", "()V", false)
        for (i in capturedTypes.indices) {
            mv.visitVarInsn(Opcodes.ALOAD, 0)
            mv.visitVarInsn(capturedTypes[i].getOpcode(Opcodes.ILOAD), i + 1)
            mv.visitFieldInsn(Opcodes.PUTFIELD, lambdaClassName, "arg$" + (i + 1), capturedTypes[i].descriptor)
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
        val invokeOpcode = when (implTag) {
            Opcodes.H_INVOKESTATIC -> Opcodes.INVOKESTATIC
            Opcodes.H_INVOKEVIRTUAL -> Opcodes.INVOKEVIRTUAL
            Opcodes.H_INVOKEINTERFACE -> Opcodes.INVOKEINTERFACE
            Opcodes.H_INVOKESPECIAL, Opcodes.H_NEWINVOKESPECIAL -> Opcodes.INVOKESPECIAL
            else -> throw IllegalArgumentException("Unsupported lambda method tag: $implTag")
        }

        val isConstructor = (implTag == Opcodes.H_NEWINVOKESPECIAL)
        if (isConstructor) {
            mv.visitTypeInsn(Opcodes.NEW, implMethod.owner)
            mv.visitInsn(Opcodes.DUP)
        }

        for (i in capturedTypes.indices) {
            mv.visitVarInsn(Opcodes.ALOAD, 0)
            mv.visitFieldInsn(Opcodes.GETFIELD, lambdaClassName, "arg$" + (i + 1), capturedTypes[i].descriptor)
        }

        val interfaceMethodArgs = Type.getArgumentTypes(interfaceMethodDescriptor)
        var localIdx = 1
        for (i in interfaceMethodArgs.indices) {
            mv.visitVarInsn(interfaceMethodArgs[i].getOpcode(Opcodes.ILOAD), localIdx)
            localIdx += interfaceMethodArgs[i].size
        }

        if (isConstructor) {
            mv.visitMethodInsn(Opcodes.INVOKESPECIAL, implMethod.owner, "<init>", implMethod.desc, false)
        } else {
            mv.visitMethodInsn(invokeOpcode, implMethod.owner, implMethod.name, implMethod.desc,
                implTag == Opcodes.H_INVOKEINTERFACE)
        }

        val returnType = Type.getReturnType(interfaceMethodDescriptor)
        mv.visitInsn(returnType.getOpcode(Opcodes.IRETURN))
        mv.visitMaxs(0, 0)
        mv.visitEnd()

        cw.visitEnd()
        return cw.toByteArray()
    }

    inner class ClassDesugarVisitor(
        api: Int,
        classVisitor: ClassVisitor,
        private val className: String,
        private val classInfo: ClassInfo?
    ) : ClassVisitor(api, classVisitor) {
        private var isCompanionGenerated = false
        private var companionWriter: ClassWriter? = null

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

        override fun visitMethod(access: Int, name: String, desc: String, signature: String?, exceptions: Array<String>?): MethodVisitor? {
            if (classInfo != null && classInfo.isInterface) {
                val isStatic = (access and Opcodes.ACC_STATIC) != 0
                val isDefault = (access and Opcodes.ACC_ABSTRACT) == 0 && name != "<init>" && name != "<clinit>"

                if (isStatic || isDefault) {
                    if (!isCompanionGenerated) {
                        initCompanionWriter()
                    }
                    val companionName = "$className\$-CC"

                    if (isStatic) {
                        val mvCc = companionWriter!!.visitMethod(access, name, desc, signature, exceptions)
                        return MethodDesugarVisitor(api, mvCc, companionName)
                    } else {
                        val args = Type.getArgumentTypes(desc)
                        val newArgs = arrayOf(Type.getObjectType(className), *args)
                        val companionDesc = Type.getMethodDescriptor(Type.getReturnType(desc), *newArgs)
                        val newAccess = (access and Opcodes.ACC_PUBLIC.inv()) or Opcodes.ACC_PUBLIC or Opcodes.ACC_STATIC

                        val mvCc = companionWriter!!.visitMethod(newAccess, name, companionDesc, signature, exceptions)
                        super.visitMethod(access or Opcodes.ACC_ABSTRACT, name, desc, signature, exceptions)?.visitEnd()
                        return MethodDesugarVisitor(api, mvCc, companionName)
                    }
                }
            }

            val mv = super.visitMethod(access, name, desc, signature, exceptions) ?: return null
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

    inner class MethodDesugarVisitor(api: Int, methodVisitor: MethodVisitor, private val className: String) : MethodVisitor(api, methodVisitor) {
        override fun visitInvokeDynamicInsn(name: String, descriptor: String, bootstrapMethodHandle: Handle, vararg bootstrapMethodArguments: Any) {
            if (bootstrapMethodHandle.owner == "java/lang/invoke/LambdaMetafactory") {
                val lambdaClassName = className + "\$\$Lambda\$" + (lambdaCounter++)

                val functionalInterface = Type.getReturnType(descriptor)
                val interfaceName = functionalInterface.internalName

                val samMethodType = bootstrapMethodArguments[0] as Type
                val implMethod = bootstrapMethodArguments[1] as Handle
                val instantiatedMethodType = bootstrapMethodArguments[2] as Type

                val capturedTypes = Type.getArgumentTypes(descriptor)

                val lambdaClassBytes = generateLambdaClass(
                    lambdaClassName, interfaceName, name, samMethodType, implMethod, instantiatedMethodType, capturedTypes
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
                    super.visitMethodInsn(opcode, "$owner\$-CC", name, descriptor, false)
                    return
                }
            }

            if (opcode == Opcodes.INVOKESPECIAL && isInterface) {
                val ci = getClassInfo(owner)
                if (ci != null && ci.defaultMethods.containsKey(name + descriptor)) {
                    val args = Type.getArgumentTypes(descriptor)
                    val newArgs = arrayOf(Type.getObjectType(owner), *args)
                    val newDesc = Type.getMethodDescriptor(Type.getReturnType(descriptor), *newArgs)
                    super.visitMethodInsn(opcode, "$owner\$-CC", name, newDesc, false)
                    return
                }
            }

            super.visitMethodInsn(opcode, owner, name, descriptor, isInterface)
        }
    }
}

class ClassPathResolver {
    private val files = ArrayList<File>()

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
                val zip = ZipFile(file)
                val entry = zip.getEntry(classResource)
                    ?: if (file.name.endsWith(".jmod")) zip.getEntry("classes/$classResource") else null
                if (entry != null) {
                    return object : FilterInputStream(zip.getInputStream(entry)) {
                        @Throws(IOException::class)
                        override fun close() {
                            super.close()
                            zip.close()
                        }
                    }
                }
                zip.close()
            }
        }
        return null
    }
}

fun main(args: Array<String>) {
    val expandedArgs = ArrayList<String>()
    for (arg in args) {
        if (arg.startsWith("@")) {
            val argFile = Paths.get(arg.substring(1))
            try {
                expandedArgs.addAll(Files.readAllLines(argFile))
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
    var minSdk = 19

    var i = 0
    while (i < expandedArgs.size) {
        val arg = expandedArgs[i]
        when (arg) {
            "--input" -> input = Paths.get(expandedArgs[++i])
            "--output" -> output = Paths.get(expandedArgs[++i])
            "--classpath_entry" -> cp.add(expandedArgs[++i])
            "--bootclasspath_entry" -> bcp.add(expandedArgs[++i])
            "--min_sdk_version" -> minSdk = expandedArgs[++i].toInt()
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
