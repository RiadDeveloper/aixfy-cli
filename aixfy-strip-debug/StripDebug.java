import org.objectweb.asm.*;
import java.io.*;
import java.nio.file.*;
import java.util.zip.*;

public class StripDebug {
    private static final String METADATA_DESC = "Lkotlin/Metadata;";
    private static final String SERIALIZABLE_DESC = "Lkotlinx/serialization/Serializable;";
    private static int metadataDropped = 0;

    public static void main(String[] args) throws Exception {
        // The warm R8 daemon runs this main in-process, repeatedly
        // in one JVM (see AixfyR8Daemon): the counter must not
        // accumulate across strips, or later log lines would claim
        // metadata drops from earlier jars.
        metadataDropped = 0;
        Path jarPath = Paths.get(args[0]);
        // "meta-only": drop kotlin.Metadata and nothing else — the
        // pre-shrink pass (see stripKotlinMetadata in strip_debug.go).
        // Without it, debug attributes are stripped as well.
        boolean metaOnly = args.length > 1 && "meta-only".equals(args[1]);
        long beforeBytes = Files.size(jarPath);
        // NEW-13: kotlin-reflect is the only runtime reader of
        // @Metadata. When its implementation is in the jar, some
        // code in the jar may reflect over Kotlin classes, so
        // leave every @Metadata alone (debug attributes are still
        // stripped). A4-L2: kotlin-reflect can also ship whole
        // without merging — a shared_deps jar or a resource AAR
        // shipped as-is — so the caller passes those jars as
        // extra arguments (after the mode token) and they are
        // scanned too; the merged jar alone no longer decides.
        java.util.List<Path> reflectJars = new java.util.ArrayList<>();
        reflectJars.add(jarPath);
        for (int i = metaOnly ? 2 : 1; i < args.length; i++) {
            reflectJars.add(Paths.get(args[i]));
        }
        boolean keepMetadata = hasKotlinReflect(reflectJars);
        Path tempJarPath = jarPath.resolveSibling(jarPath.getFileName().toString().replace(".jar", "_temp.jar"));
        int strippedClasses = 0;
        int skippedClasses = 0;
        try (ZipInputStream zis = new ZipInputStream(new BufferedInputStream(Files.newInputStream(jarPath)));
             ZipOutputStream zos = new ZipOutputStream(new BufferedOutputStream(Files.newOutputStream(tempJarPath)))) {
            ZipEntry entry;
            byte[] buffer = new byte[8192];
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
                    byte[] original = baos.toByteArray();
                    byte[] stripped = stripClass(name, original, keepMetadata, metaOnly);
                    if (stripped != null) {
                        zos.write(stripped);
                        strippedClasses++;
                    } else {
                        zos.write(original);
                        skippedClasses++;
                    }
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
        long afterBytes = Files.size(jarPath);
        if (metaOnly) {
            if (keepMetadata) {
                System.out.println("kotlin.Metadata kept (kotlin-reflect present): "
                        + beforeBytes + " -> " + afterBytes + " bytes");
            } else {
                System.out.println("Dropped kotlin.Metadata from " + metadataDropped + " classes: "
                        + beforeBytes + " -> " + afterBytes + " bytes");
            }
            return;
        }
        System.out.println("Stripped SourceFile/LineNumberTable attributes: " + beforeBytes + " -> " + afterBytes
                + " bytes (" + strippedClasses + " classes stripped"
                + (skippedClasses > 0 ? ", " + skippedClasses + " copied unchanged" : "") + ")"
                + (keepMetadata ? "; kotlin.Metadata kept (kotlin-reflect present)"
                    : (metadataDropped > 0 ? "; kotlin.Metadata dropped from " + metadataDropped + " classes" : "")));
    }

    // True when any of the jars carries kotlin-reflect's
    // implementation: kotlin/reflect/jvm/internal (the reflection
    // engine) or kotlin/reflect/full (member introspection). The
    // stdlib's own kotlin/reflect interfaces (KClass, KCallable,
    // ...) do not count — they cannot read @Metadata. A jar that
    // cannot be opened is reported as no-reflect here; the main
    // loop fails loudly on the merged jar moments later, so this
    // never hides a bad jar. An extra jar that cannot be opened
    // is skipped the same way: it only feeds this decision, never
    // the strip itself.
    private static boolean hasKotlinReflect(java.util.List<Path> jarPaths) {
        for (Path jarPath : jarPaths) {
            try (ZipFile zf = new ZipFile(jarPath.toFile())) {
                java.util.Enumeration<? extends ZipEntry> entries = zf.entries();
                while (entries.hasMoreElements()) {
                    String name = entries.nextElement().getName();
                    if (name.startsWith("kotlin/reflect/jvm/internal/")
                            || name.startsWith("kotlin/reflect/full/")) {
                        return true;
                    }
                }
            } catch (Exception e) {
                // Fall through: not determinable, treat as absent.
            }
        }
        return false;
    }

    // Returns the stripped bytes, or null when the class cannot be
    // parsed (copied through unchanged by the caller, with a
    // warning — stripping must never break a build).
    private static byte[] stripClass(String name, byte[] classBytes, boolean keepMetadata, boolean metaOnly) {
        try {
            ClassReader cr = new ClassReader(classBytes);
            ClassWriter cw = new ClassWriter(0);
            ClassVisitor cv = cw;
            // NEW-13: drop the kotlin.Metadata annotation — its
            // d1/d2 strings are dead weight in the constant pool
            // unless the class is @Serializable (kotlinx-
            // serialization's reflective lookup runs against it)
            // or kotlin-reflect is in the jar (see main). Other
            // runtime annotations (@Serializable itself included)
            // pass through untouched.
            if (!keepMetadata && !isSerializable(cr)) {
                cv = new ClassVisitor(Opcodes.ASM9, cw) {
                    @Override
                    public AnnotationVisitor visitAnnotation(String descriptor, boolean visible) {
                        if (METADATA_DESC.equals(descriptor)) {
                            metadataDropped++;
                            return null;
                        }
                        return super.visitAnnotation(descriptor, visible);
                    }
                };
            }
            // In meta-only mode the debug attributes pass through
            // untouched (flags 0); otherwise SKIP_DEBUG drops
            // SourceFile, SourceDebugExtension, LineNumberTable,
            // LocalVariableTable and LocalVariableTypeTable, and
            // nothing else. Flag 0 (no COMPUTE_MAXS/FRAMES): the
            // code is untouched, so max stack/locals and the
            // StackMapTable pass through exactly as written.
            cr.accept(cv, metaOnly ? 0 : ClassReader.SKIP_DEBUG);
            return cw.toByteArray();
        } catch (Exception e) {
            System.err.println("warning: could not strip debug attributes from "
                    + name + " (" + e.getMessage() + "); keeping original");
            return null;
        }
    }

    // True when the class carries the kotlinx.serialization
    // @Serializable annotation (runtime retention, so it is a
    // visible annotation). Only the descriptor is read: annotation
    // values are never visited.
    private static boolean isSerializable(ClassReader cr) {
        final boolean[] found = {false};
        ClassVisitor scanner = new ClassVisitor(Opcodes.ASM9) {
            @Override
            public AnnotationVisitor visitAnnotation(String descriptor, boolean visible) {
                if (SERIALIZABLE_DESC.equals(descriptor)) {
                    found[0] = true;
                }
                return null;
            }
        };
        cr.accept(scanner, ClassReader.SKIP_CODE | ClassReader.SKIP_DEBUG | ClassReader.SKIP_FRAMES);
        return found[0];
    }
}