package commands

// obfuscateStringsJava is the ASM pass that hides the extension's
// string constants. It normally runs as the precompiled class
// (tools/obfuscate-strings/ObfuscateStrings.class — see
// obfuscateStrings in obfuscate_strings.go); the single-file
// launch below is the desktop fallback for checkouts that
// predate the class. The tool is embedded here so it ships with
// the CLI and needs no separate build step.
//
// What it does, per class in the jar (the sources jar holds only
// the extension's own classes, so dependencies are never touched):
// every non-empty LDC string constant in method code becomes
//
//	LDC <xor-encrypted chars>
//	LDC <key: the class name's hashCode>
//	INVOKESTATIC aixfy/internal/StringDecryptor.decrypt(String, int)
//
// and the decryptor helper class is injected into the jar when at
// least one class was rewritten. The key is deterministic (from the
// class name), so two builds of the same sources are byte-identical.
// The XOR is char-level on purpose: it needs no charset API, so the
// decryptor runs on every min_sdk, and every string round-trips
// exactly (XOR is its own inverse, surrogates included).
//
// Deliberately NOT touched: annotation values (they are not LDCs —
// they live in annotation attributes, and the processor already
// extracted them), and `static final String` field constants
// (ConstantValue attributes — the use sites are hidden, but the
// field declaration itself keeps its literal; see the config doc).
const obfuscateStringsJava = `import org.objectweb.asm.*;
import java.io.*;
import java.nio.file.*;
import java.util.*;
import java.util.zip.*;

public class ObfuscateStrings {
    private static final String DECRYPTOR_INTERNAL = "aixfy/internal/StringDecryptor";
    // 1980-01-01 00:00:00 UTC in ms — the zip epoch, the same fixed
    // timestamp the rest of the build uses (utils.ReproducibleTime).
    private static final long FIXED_TIME_MS = 315532800000L;

    public static void main(String[] args) throws Exception {
        Path jarPath = Paths.get(args[0]);
        Path tempJarPath = jarPath.resolveSibling(jarPath.getFileName().toString().replace(".jar", "_temp.jar"));
        boolean changed = false;
        try (ZipInputStream zis = new ZipInputStream(new BufferedInputStream(Files.newInputStream(jarPath)));
             ZipOutputStream zos = new ZipOutputStream(new BufferedOutputStream(Files.newOutputStream(tempJarPath)))) {
            ZipEntry entry;
            byte[] buffer = new byte[4096];
            while ((entry = zis.getNextEntry()) != null) {
                String name = entry.getName();
                ZipEntry outEntry = new ZipEntry(name);
                outEntry.setTime(entry.getTime());
                zos.putNextEntry(outEntry);
                if (name.endsWith(".class") && !name.equals(DECRYPTOR_INTERNAL + ".class")) {
                    ByteArrayOutputStream baos = new ByteArrayOutputStream();
                    int len;
                    while ((len = zis.read(buffer)) != -1) {
                        baos.write(buffer, 0, len);
                    }
                    byte[] rewritten = obfuscateClass(baos.toByteArray());
                    if (rewritten != null) {
                        zos.write(rewritten);
                        changed = true;
                    } else {
                        zos.write(baos.toByteArray());
                    }
                } else {
                    int len;
                    while ((len = zis.read(buffer)) != -1) {
                        zos.write(buffer, 0, len);
                    }
                }
                zos.closeEntry();
            }
            if (changed) {
                ZipEntry dec = new ZipEntry(DECRYPTOR_INTERNAL + ".class");
                dec.setTime(FIXED_TIME_MS);
                zos.putNextEntry(dec);
                zos.write(decryptorBytes());
                zos.closeEntry();
            }
        }
        Files.delete(jarPath);
        Files.move(tempJarPath, jarPath);
    }

    private static byte[] obfuscateClass(byte[] classBytes) {
        ClassReader cr = new ClassReader(classBytes);
        ClassWriter cw = new ClassWriter(ClassWriter.COMPUTE_MAXS);
        // Core ASM only (no tree API — the bundled asm-9.11.1.jar is the
        // core jar; asm-tree is not shipped). The visitor remembers
        // the class name (the per-class key) and swaps each LDC
        // string for a decryptor call. COMPUTE_MAXS recomputes the
        // max stack — the replacement pushes two constants and calls
        // decrypt, so the transient stack depth grows by one; the net
        // depth at the next instruction is unchanged, so existing
        // frames stay valid.
        ObfuscatingVisitor cv = new ObfuscatingVisitor(cw);
        cr.accept(cv, 0);
        if (!cv.changed) {
            return null;
        }
        return cw.toByteArray();
    }

    private static class ObfuscatingVisitor extends ClassVisitor {
        private int key;
        boolean changed;

        ObfuscatingVisitor(ClassVisitor cv) {
            super(Opcodes.ASM9, cv);
        }

        @Override
        public void visit(int version, int access, String name, String signature,
                          String superName, String[] interfaces) {
            key = name.hashCode();
            super.visit(version, access, name, signature, superName, interfaces);
        }

        @Override
        public MethodVisitor visitMethod(int access, String name, String desc,
                                         String signature, String[] exceptions) {
            MethodVisitor mv = super.visitMethod(access, name, desc, signature, exceptions);
            return new MethodVisitor(Opcodes.ASM9, mv) {
                @Override
                public void visitLdcInsn(Object value) {
                    if (value instanceof String && !((String) value).isEmpty()) {
                        super.visitLdcInsn(encrypt((String) value, key));
                        super.visitLdcInsn(key);
                        super.visitMethodInsn(Opcodes.INVOKESTATIC, DECRYPTOR_INTERNAL, "decrypt",
                                "(Ljava/lang/String;I)Ljava/lang/String;", false);
                        changed = true;
                    } else {
                        super.visitLdcInsn(value);
                    }
                }
            };
        }
    }

    private static char keyChar(int key, int half) {
        char k = (char) ((half == 0 ? key : (key >>> 16)) & 0xFFFF);
        // A zero half would leave every other char in the clear.
        return k == 0 ? (char) (half == 0 ? 0x5A5A : 0xA5A5) : k;
    }

    private static String encrypt(String s, int key) {
        char k0 = keyChar(key, 0);
        char k1 = keyChar(key, 1);
        char[] chars = new char[s.length()];
        for (int i = 0; i < s.length(); i++) {
            chars[i] = (char) (s.charAt(i) ^ ((i & 1) == 0 ? k0 : k1));
        }
        return new String(chars);
    }

    // The decryptor helper, generated with ASM so the tool needs no
    // second compilation step. It mirrors encrypt() exactly:
    //   public static String decrypt(String s, int key) {
    //       char k0 = keyChar(key, 0);
    //       char k1 = keyChar(key, 1);
    //       char[] c = new char[s.length()];
    //       for (int i = 0; i < s.length(); i++) {
    //           c[i] = (char) (s.charAt(i) ^ ((i & 1) == 0 ? k0 : k1));
    //       }
    //       return new String(c);
    //   }
    private static byte[] decryptorBytes() {
        // COMPUTE_FRAMES: this class is generated fresh and has
        // branches, so ASM must write the StackMapTable — a V1_8
        // class without frames fails verification at the first
        // branch target. (The obfuscated classes above use
        // COMPUTE_MAXS instead, to preserve their original frames.)
        ClassWriter cw = new ClassWriter(ClassWriter.COMPUTE_FRAMES);
        cw.visit(Opcodes.V1_8, Opcodes.ACC_PUBLIC | Opcodes.ACC_FINAL, DECRYPTOR_INTERNAL,
                null, "java/lang/Object", null);
        MethodVisitor ctor = cw.visitMethod(Opcodes.ACC_PRIVATE, "<init>", "()V", null, null);
        ctor.visitCode();
        ctor.visitVarInsn(Opcodes.ALOAD, 0);
        ctor.visitMethodInsn(Opcodes.INVOKESPECIAL, "java/lang/Object", "<init>", "()V", false);
        ctor.visitInsn(Opcodes.RETURN);
        ctor.visitMaxs(0, 0);
        ctor.visitEnd();

        MethodVisitor mv = cw.visitMethod(Opcodes.ACC_PUBLIC | Opcodes.ACC_STATIC, "decrypt",
                "(Ljava/lang/String;I)Ljava/lang/String;", null, null);
        mv.visitCode();
        // char k0 = keyChar(key, 0);
        mv.visitVarInsn(Opcodes.ILOAD, 1);
        mv.visitInsn(Opcodes.ICONST_0);
        mv.visitMethodInsn(Opcodes.INVOKESTATIC, DECRYPTOR_INTERNAL, "keyChar", "(II)C", false);
        mv.visitVarInsn(Opcodes.ISTORE, 2);
        // char k1 = keyChar(key, 1);
        mv.visitVarInsn(Opcodes.ILOAD, 1);
        mv.visitInsn(Opcodes.ICONST_1);
        mv.visitMethodInsn(Opcodes.INVOKESTATIC, DECRYPTOR_INTERNAL, "keyChar", "(II)C", false);
        mv.visitVarInsn(Opcodes.ISTORE, 3);
        // char[] c = new char[s.length()];
        mv.visitVarInsn(Opcodes.ALOAD, 0);
        mv.visitMethodInsn(Opcodes.INVOKEVIRTUAL, "java/lang/String", "length", "()I", false);
        mv.visitIntInsn(Opcodes.NEWARRAY, Opcodes.T_CHAR);
        mv.visitVarInsn(Opcodes.ASTORE, 4);
        // for (int i = 0; i < s.length(); i++)
        mv.visitInsn(Opcodes.ICONST_0);
        mv.visitVarInsn(Opcodes.ISTORE, 5);
        Label loopCond = new Label();
        Label loopBody = new Label();
        mv.visitJumpInsn(Opcodes.GOTO, loopCond);
        mv.visitLabel(loopBody);
        // c[i] = (char) (s.charAt(i) ^ ((i & 1) == 0 ? k0 : k1));
        mv.visitVarInsn(Opcodes.ALOAD, 4);
        mv.visitVarInsn(Opcodes.ILOAD, 5);
        mv.visitVarInsn(Opcodes.ALOAD, 0);
        mv.visitVarInsn(Opcodes.ILOAD, 5);
        mv.visitMethodInsn(Opcodes.INVOKEVIRTUAL, "java/lang/String", "charAt", "(I)C", false);
        mv.visitVarInsn(Opcodes.ILOAD, 5);
        mv.visitInsn(Opcodes.ICONST_1);
        mv.visitInsn(Opcodes.IAND);
        Label useK1 = new Label();
        Label afterKey = new Label();
        mv.visitJumpInsn(Opcodes.IFNE, useK1);
        mv.visitVarInsn(Opcodes.ILOAD, 2);
        mv.visitJumpInsn(Opcodes.GOTO, afterKey);
        mv.visitLabel(useK1);
        mv.visitVarInsn(Opcodes.ILOAD, 3);
        mv.visitLabel(afterKey);
        mv.visitInsn(Opcodes.IXOR);
        mv.visitInsn(Opcodes.I2C);
        mv.visitInsn(Opcodes.CASTORE);
        mv.visitIincInsn(5, 1);
        mv.visitLabel(loopCond);
        mv.visitVarInsn(Opcodes.ILOAD, 5);
        mv.visitVarInsn(Opcodes.ALOAD, 0);
        mv.visitMethodInsn(Opcodes.INVOKEVIRTUAL, "java/lang/String", "length", "()I", false);
        mv.visitJumpInsn(Opcodes.IF_ICMPLT, loopBody);
        // return new String(c);
        mv.visitTypeInsn(Opcodes.NEW, "java/lang/String");
        mv.visitInsn(Opcodes.DUP);
        mv.visitVarInsn(Opcodes.ALOAD, 4);
        mv.visitMethodInsn(Opcodes.INVOKESPECIAL, "java/lang/String", "<init>", "([C)V", false);
        mv.visitInsn(Opcodes.ARETURN);
        mv.visitMaxs(0, 0);
        mv.visitEnd();

        // private static char keyChar(int key, int half)
        MethodVisitor kv = cw.visitMethod(Opcodes.ACC_PRIVATE | Opcodes.ACC_STATIC, "keyChar",
                "(II)C", null, null);
        kv.visitCode();
        // char k = (char) ((half == 0 ? key : (key >>> 16)) & 0xFFFF);
        Label useHigh = new Label();
        Label afterShift = new Label();
        kv.visitVarInsn(Opcodes.ILOAD, 1);
        kv.visitJumpInsn(Opcodes.IFNE, useHigh);
        kv.visitVarInsn(Opcodes.ILOAD, 0);
        kv.visitJumpInsn(Opcodes.GOTO, afterShift);
        kv.visitLabel(useHigh);
        kv.visitVarInsn(Opcodes.ILOAD, 0);
        kv.visitIntInsn(Opcodes.BIPUSH, 16);
        kv.visitInsn(Opcodes.IUSHR);
        kv.visitLabel(afterShift);
        kv.visitLdcInsn(0xFFFF);
        kv.visitInsn(Opcodes.IAND);
        kv.visitInsn(Opcodes.I2C);
        kv.visitVarInsn(Opcodes.ISTORE, 2);
        // return k == 0 ? (half == 0 ? 0x5A5A : 0xA5A5) : k;
        Label notZero = new Label();
        kv.visitVarInsn(Opcodes.ILOAD, 2);
        kv.visitJumpInsn(Opcodes.IFNE, notZero);
        Label useA5 = new Label();
        kv.visitVarInsn(Opcodes.ILOAD, 1);
        kv.visitJumpInsn(Opcodes.IFNE, useA5);
        kv.visitLdcInsn(0x5A5A);
        kv.visitInsn(Opcodes.IRETURN);
        kv.visitLabel(useA5);
        kv.visitLdcInsn(0xA5A5);
        kv.visitInsn(Opcodes.IRETURN);
        kv.visitLabel(notZero);
        kv.visitVarInsn(Opcodes.ILOAD, 2);
        kv.visitInsn(Opcodes.IRETURN);
        kv.visitMaxs(0, 0);
        kv.visitEnd();
        cw.visitEnd();
        return cw.toByteArray();
    }
}`
