import org.objectweb.asm.*;
import java.io.*;
import java.nio.file.*;
import java.util.zip.*;
import java.util.*;

public class Deannotate {
    private static final Set<String> STRIP_ANNOTATIONS = new HashSet<>(Arrays.asList(
        "Lcom/google/appinventor/components/annotations/Asset;",
        "Lcom/google/appinventor/components/annotations/IsColor;",
        "Lcom/google/appinventor/components/annotations/Shadow;",
        "Lcom/google/appinventor/components/annotations/DefaultValue;",
        "Lcom/google/appinventor/components/annotations/Options;",
        "Lcom/google/appinventor/components/annotations/DesignerComponent;",
        "Lcom/google/appinventor/components/annotations/Component;",
        "Lcom/google/appinventor/components/annotations/SimpleObject;",
        "Lcom/google/appinventor/components/annotations/DesignerProperty;",
        "Lcom/google/appinventor/components/annotations/Designer;",
        "Lcom/google/appinventor/components/annotations/SimpleProperty;",
        "Lcom/google/appinventor/components/annotations/Property;",
        "Lcom/google/appinventor/components/annotations/SimplePropertyCopier;",
        "Lcom/google/appinventor/components/annotations/SimpleFunction;",
        "Lcom/google/appinventor/components/annotations/Function;",
        "Lcom/google/appinventor/components/annotations/SimpleEvent;",
        "Lcom/google/appinventor/components/annotations/Event;",
        "Lcom/google/appinventor/components/annotations/PropertyCategory;",
        "Lcom/google/appinventor/components/common/ComponentCategory;",
        "Lcom/google/appinventor/components/common/ShadowType;",
        "Lcom/google/appinventor/components/common/DefaultValueType;",
        "Lcom/google/appinventor/components/common/PropertyTypeConstants;"
    ));

    public static void main(String[] args) throws Exception {
        Path jarPath = Paths.get(args[0]);

        Path tempJarPath = jarPath.resolveSibling(jarPath.getFileName().toString().replace(".jar", "_temp.jar"));

        try (ZipInputStream zis = new ZipInputStream(new BufferedInputStream(Files.newInputStream(jarPath)));
             ZipOutputStream zos = new ZipOutputStream(new BufferedOutputStream(Files.newOutputStream(tempJarPath)))) {

            ZipEntry entry;
            byte[] buffer = new byte[4096];
            while ((entry = zis.getNextEntry()) != null) {
                String name = entry.getName();
                ZipEntry outEntry = new ZipEntry(name);
                outEntry.setTime(entry.getTime());
                zos.putNextEntry(outEntry);

                if (name.endsWith(".class")) {
                    ByteArrayOutputStream baos = new ByteArrayOutputStream();
                    int len;
                    while ((len = zis.read(buffer)) != -1) {
                        baos.write(buffer, 0, len);
                    }
                    byte[] classBytes = baos.toByteArray();
                    byte[] modifiedBytes = deannotateClass(classBytes);
                    zos.write(modifiedBytes);
                } else {
                    int len;
                    while ((len = zis.read(buffer)) != -1) {
                        zos.write(buffer, 0, len);
                    }
                }
                zos.closeEntry();
            }
        }

        Files.delete(jarPath);
        Files.move(tempJarPath, jarPath);
    }

    private static byte[] deannotateClass(byte[] classBytes) {
        ClassReader cr = new ClassReader(classBytes);
        ClassWriter cw = new ClassWriter(0);

        ClassVisitor cv = new ClassVisitor(Opcodes.ASM9, cw) {
            private boolean shouldStrip(String desc) {
                // The same full set for Java and Kotlin: the
                // annotation processor already consumed these at
                // compile time, so keeping them on Kotlin classes
                // (the old code stripped only @SimpleObject there,
                // for no documented reason) only leaked designer
                // metadata into the shipped jar.
                return STRIP_ANNOTATIONS.contains(desc);
            }

            @Override
            public AnnotationVisitor visitAnnotation(String desc, boolean visible) {
                if (shouldStrip(desc)) {
                    return null;
                }
                return super.visitAnnotation(desc, visible);
            }

            @Override
            public AnnotationVisitor visitTypeAnnotation(int typeRef, TypePath typePath, String desc, boolean visible) {
                // TYPE_USE annotations live here, not in
                // visitAnnotation: a @Options/@Asset on a return
                // type (or a type parameter, or a field's type)
                // used to survive deannotate and leak designer
                // metadata into the shipped jar.
                if (shouldStrip(desc)) {
                    return null;
                }
                return super.visitTypeAnnotation(typeRef, typePath, desc, visible);
            }

            @Override
            public FieldVisitor visitField(int access, String name, String desc, String signature, Object value) {
                FieldVisitor fv = super.visitField(access, name, desc, signature, value);
                return new FieldVisitor(Opcodes.ASM9, fv) {
                    @Override
                    public AnnotationVisitor visitAnnotation(String desc, boolean visible) {
                        if (shouldStrip(desc)) {
                            return null;
                        }
                        return super.visitAnnotation(desc, visible);
                    }

                    @Override
                    public AnnotationVisitor visitTypeAnnotation(int typeRef, TypePath typePath, String desc, boolean visible) {
                        if (shouldStrip(desc)) {
                            return null;
                        }
                        return super.visitTypeAnnotation(typeRef, typePath, desc, visible);
                    }
                };
            }

            @Override
            public MethodVisitor visitMethod(int access, String name, String desc, String signature, String[] exceptions) {
                MethodVisitor mv = super.visitMethod(access, name, desc, signature, exceptions);
                return new MethodVisitor(Opcodes.ASM9, mv) {
                    @Override
                    public AnnotationVisitor visitAnnotation(String desc, boolean visible) {
                        if (shouldStrip(desc)) {
                            return null;
                        }
                        return super.visitAnnotation(desc, visible);
                    }

                    @Override
                    public AnnotationVisitor visitParameterAnnotation(int parameter, String desc, boolean visible) {
                        // A @Options/@Asset on a parameter used to
                        // survive: parameter annotations are a
                        // separate visit from method annotations.
                        if (shouldStrip(desc)) {
                            return null;
                        }
                        return super.visitParameterAnnotation(parameter, desc, visible);
                    }

                    @Override
                    public AnnotationVisitor visitTypeAnnotation(int typeRef, TypePath typePath, String desc, boolean visible) {
                        if (shouldStrip(desc)) {
                            return null;
                        }
                        return super.visitTypeAnnotation(typeRef, typePath, desc, visible);
                    }
                };
            }
        };

        cr.accept(cv, 0);
        return cw.toByteArray();
    }
}