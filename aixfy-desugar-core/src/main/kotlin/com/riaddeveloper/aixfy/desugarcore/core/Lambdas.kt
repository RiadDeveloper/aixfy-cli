package com.riaddeveloper.aixfy.desugarcore.core

import org.objectweb.asm.ClassWriter
import org.objectweb.asm.Handle
import org.objectweb.asm.MethodVisitor
import org.objectweb.asm.Opcodes
import org.objectweb.asm.Type

/** Builds the generated `$$Lambda$N` classes and the SAM method bodies
 * inside them. [FIXED] names: class `<Owner>$$Lambda$<N>`, fields
 * `arg$N`, factory `get$Lambda`; the SAM method adapts erased <->
 * instantiated signatures (checkcast / boxing / unboxing). */
class Lb(private val cx: Cx) {
    fun mk(
        lc: String,
        inf: String,
        sam: String,
        samT: Type,
        impl: Handle,
        caps: Array<Type>,
        ser: Boolean = false
    ): ByteArray {
        val cw = cx.wr(ClassWriter.COMPUTE_MAXS or ClassWriter.COMPUTE_FRAMES)
        // A serializable lambda (see visitInvokeDynamicInsn) also
        // implements java.io.Serializable, or the lambda fails
        // instanceof/cast checks and serialization outright.
        val ifs = if (ser) arrayOf(inf, "java/io/Serializable") else arrayOf(inf)
        cw.visit(
            Opcodes.V1_7, Opcodes.ACC_PUBLIC or Opcodes.ACC_FINAL or Opcodes.ACC_SUPER,
            lc, null, "java/lang/Object", ifs
        )
        for (i in caps.indices) {
            cw.visitField(Opcodes.ACC_PRIVATE or Opcodes.ACC_FINAL, "arg$" + (i + 1), caps[i].descriptor, null, null).visitEnd()
        }
        val initD = Type.getMethodDescriptor(Type.VOID_TYPE, *caps)
        var mv = cw.visitMethod(Opcodes.ACC_PUBLIC, "<init>", initD, null, null)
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
        for (i in caps.indices) {
            mv.visitVarInsn(Opcodes.ALOAD, 0)
            mv.visitVarInsn(caps[i].getOpcode(Opcodes.ILOAD), slot)
            mv.visitFieldInsn(Opcodes.PUTFIELD, lc, "arg$" + (i + 1), caps[i].descriptor)
            slot += caps[i].size
        }
        mv.visitInsn(Opcodes.RETURN)
        mv.visitMaxs(0, 0)
        mv.visitEnd()
        val facD = Type.getMethodDescriptor(Type.getObjectType(inf), *caps)
        mv = cw.visitMethod(Opcodes.ACC_PUBLIC or Opcodes.ACC_STATIC, "get\$Lambda", facD, null, null)
        mv.visitCode()
        mv.visitTypeInsn(Opcodes.NEW, lc)
        mv.visitInsn(Opcodes.DUP)
        var vi = 0
        for (i in caps.indices) {
            mv.visitVarInsn(caps[i].getOpcode(Opcodes.ILOAD), vi)
            vi += caps[i].size
        }
        mv.visitMethodInsn(Opcodes.INVOKESPECIAL, lc, "<init>", initD, false)
        mv.visitInsn(Opcodes.ARETURN)
        mv.visitMaxs(0, 0)
        mv.visitEnd()
        mv = cw.visitMethod(Opcodes.ACC_PUBLIC, sam, samT.descriptor, null, null)
        mv.visitCode()
        val tag = impl.tag
        if (tag == Opcodes.H_GETFIELD || tag == Opcodes.H_PUTFIELD ||
            tag == Opcodes.H_GETSTATIC || tag == Opcodes.H_PUTSTATIC
        ) {
            // A field reference (obj::field, Class::staticField) carries a
            // field, not a method, in the bootstrap handle. Generate a SAM
            // method that reads or writes the field.
            fld(mv, lc, impl, caps, samT)
        } else {
            call(mv, lc, impl, caps, samT)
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
    private fun call(mv: MethodVisitor, lc: String, impl: Handle, caps: Array<Type>, samT: Type) {
        val tag = impl.tag
        val op = when (tag) {
            Opcodes.H_INVOKESTATIC -> Opcodes.INVOKESTATIC
            Opcodes.H_INVOKEVIRTUAL -> Opcodes.INVOKEVIRTUAL
            Opcodes.H_INVOKEINTERFACE -> Opcodes.INVOKEINTERFACE
            Opcodes.H_NEWINVOKESPECIAL -> Opcodes.INVOKESPECIAL
            Opcodes.H_INVOKESPECIAL -> {
                // A private instance implementation (javac: REF_invokeSpecial
                // to `lambda$...` in the enclosing class, or to a private
                // method named by `this::` / wrapped `super::`) had its
                // ACC_PRIVATE stripped by Cv.visitMethod so the generated
                // $$Lambda$ class can call it — but an invokespecial to a
                // non-private, non-<init>, non-super method is only legal
                // when the current class is a subclass of the reference
                // class, and $$Lambda$N extends Object, so the verifier
                // rejects it ("Bad invokespecial instruction: current
                // class isn't assignable to reference class"). The method
                // is now a package-private virtual method in the same
                // package as the lambda class, so call it with
                // INVOKEVIRTUAL — exactly what D8 does for the same input
                // (it also drops PRIVATE and calls invoke-virtual).
                // Only when the implementation lives in the enclosing
                // class itself (impl.owner == the class the lambda class
                // was generated for): any other owner keeps INVOKESPECIAL
                // and its previous behaviour.
                if (impl.owner == lc.substringBeforeLast("\$\$Lambda\$")) Opcodes.INVOKEVIRTUAL
                else Opcodes.INVOKESPECIAL
            }
            else -> throw IllegalArgumentException("Unsupported lambda method tag: $tag")
        }
        val isCtor = (tag == Opcodes.H_NEWINVOKESPECIAL)
        val isSt = (tag == Opcodes.H_INVOKESTATIC)
        // An unbound instance reference (String::trim) has no captured
        // receiver: the first SAM argument IS the receiver.
        val rcvSam = !isSt && !isCtor && caps.isEmpty()
        if (isCtor) {
            mv.visitTypeInsn(Opcodes.NEW, impl.owner)
            mv.visitInsn(Opcodes.DUP)
        }
        // Captured values first: for a bound reference captured[0] is the
        // receiver, for a static implementation they are the leading
        // parameters, in order.
        for (i in caps.indices) {
            mv.visitVarInsn(Opcodes.ALOAD, 0)
            mv.visitFieldInsn(Opcodes.GETFIELD, lc, "arg$" + (i + 1), caps[i].descriptor)
        }
        val samArgs = Type.getArgumentTypes(samT.descriptor)
        val implParams = Type.getArgumentTypes(impl.desc)
        // SAM argument i maps to implementation parameter
        // (implParamOffset + i - samArgOffset).
        val samOff = if (rcvSam) 1 else 0
        val implOff = if (isSt || isCtor) caps.size else 0
        var li = 1
        for (i in samArgs.indices) {
            mv.visitVarInsn(samArgs[i].getOpcode(Opcodes.ILOAD), li)
            li += samArgs[i].size
            if (i == 0 && rcvSam) {
                // Narrow the receiver to the class that declares the method.
                mv.visitTypeInsn(Opcodes.CHECKCAST, impl.owner)
            } else {
                val pi = implOff + i - samOff
                if (pi in implParams.indices) {
                    ad(mv, samArgs[i], implParams[pi])
                }
            }
        }
        if (isCtor) {
            mv.visitMethodInsn(Opcodes.INVOKESPECIAL, impl.owner, "<init>", impl.desc, false)
        } else {
            mv.visitMethodInsn(op, impl.owner, impl.name, impl.desc, tag == Opcodes.H_INVOKEINTERFACE)
        }
        // Adapt the implementation's return value to the SAM's return type
        // (boxing a primitive result, narrowing a reference one). For a
        // constructor the new object is already on the stack.
        val samRet = Type.getReturnType(samT.descriptor)
        if (!isCtor) {
            ad(mv, Type.getReturnType(impl.desc), samRet)
        }
        mv.visitInsn(samRet.getOpcode(Opcodes.IRETURN))
    }

    /**
     * Emits the SAM method body for a field reference: a getter reads the
     * field, a setter writes it. The receiver is a captured value for a
     * bound reference (obj::field) or the first SAM argument for an
     * unbound one (Foo::field).
     */
    private fun fld(mv: MethodVisitor, lc: String, impl: Handle, caps: Array<Type>, samT: Type) {
        val tag = impl.tag
        val isSt = tag == Opcodes.H_GETSTATIC || tag == Opcodes.H_PUTSTATIC
        val isGet = tag == Opcodes.H_GETFIELD || tag == Opcodes.H_GETSTATIC
        val ft = Type.getType(impl.desc)
        val samArgs = Type.getArgumentTypes(samT.descriptor)
        val rcvSam = !isSt && caps.isEmpty()
        if (!isSt) {
            if (rcvSam) {
                mv.visitVarInsn(Opcodes.ALOAD, 1)
                mv.visitTypeInsn(Opcodes.CHECKCAST, impl.owner)
            } else {
                mv.visitVarInsn(Opcodes.ALOAD, 0)
                mv.visitFieldInsn(Opcodes.GETFIELD, lc, "arg$1", caps[0].descriptor)
            }
        }
        if (isGet) {
            if (isSt) {
                mv.visitFieldInsn(Opcodes.GETSTATIC, impl.owner, impl.name, impl.desc)
            } else {
                mv.visitFieldInsn(Opcodes.GETFIELD, impl.owner, impl.name, impl.desc)
            }
            // The field's type is the instantiated return type; adapt it to
            // the SAM's erased return type (boxing a primitive field).
            val samRet = Type.getReturnType(samT.descriptor)
            ad(mv, ft, samRet)
            mv.visitInsn(samRet.getOpcode(Opcodes.IRETURN))
        } else {
            // Setter: the value is the last SAM argument (after the
            // receiver, when the receiver comes from a SAM argument).
            val vi = if (rcvSam) 1 else 0
            require(vi < samArgs.size) {
                "Field setter reference ${impl.owner}.${impl.name} has no value argument"
            }
            var li = 1
            for (i in 0 until vi) li += samArgs[i].size
            mv.visitVarInsn(samArgs[vi].getOpcode(Opcodes.ILOAD), li)
            ad(mv, samArgs[vi], ft)
            if (isSt) {
                mv.visitFieldInsn(Opcodes.PUTSTATIC, impl.owner, impl.name, impl.desc)
            } else {
                mv.visitFieldInsn(Opcodes.PUTFIELD, impl.owner, impl.name, impl.desc)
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
    private fun ad(mv: MethodVisitor, from: Type, to: Type) {
        if (from == to || from.sort == Type.VOID || to.sort == Type.VOID) return
        if (to.sort == Type.OBJECT || to.sort == Type.ARRAY) {
            if (from.sort != Type.OBJECT && from.sort != Type.ARRAY) {
                bx(mv, from)
                // A boxed primitive only needs a checkcast when the target
                // is not the wrapper itself (and never to java/lang/Object).
                val w = bt(from)
                if (w.internalName != to.internalName && to.internalName != "java/lang/Object") {
                    mv.visitTypeInsn(Opcodes.CHECKCAST, to.internalName)
                }
            } else if (to.internalName != "java/lang/Object") {
                mv.visitTypeInsn(Opcodes.CHECKCAST, to.internalName)
            }
            return
        }
        // Primitive target: unbox a reference source.
        if (from.sort == Type.OBJECT || from.sort == Type.ARRAY) {
            val w = bt(to)
            mv.visitTypeInsn(Opcodes.CHECKCAST, w.internalName)
            ub(mv, to)
        }
        // Primitive -> different primitive never occurs for a lambda
        // (javac's instantiated types already match); leave it as-is.
    }

    private fun bx(mv: MethodVisitor, t: Type) {
        when (t.sort) {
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

    private fun bt(t: Type): Type = when (t.sort) {
        Type.INT -> Type.getObjectType("java/lang/Integer")
        Type.LONG -> Type.getObjectType("java/lang/Long")
        Type.FLOAT -> Type.getObjectType("java/lang/Float")
        Type.DOUBLE -> Type.getObjectType("java/lang/Double")
        Type.BOOLEAN -> Type.getObjectType("java/lang/Boolean")
        Type.BYTE -> Type.getObjectType("java/lang/Byte")
        Type.CHAR -> Type.getObjectType("java/lang/Character")
        Type.SHORT -> Type.getObjectType("java/lang/Short")
        else -> t
    }

    private fun ub(mv: MethodVisitor, t: Type) {
        when (t.sort) {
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
}
