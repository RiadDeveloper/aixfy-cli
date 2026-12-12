package commands

// stripDebugJava is the ASM pass that removes debug attributes
// (SourceFile, SourceDebugExtension, LineNumberTable,
// LocalVariableTable, LocalVariableTypeTable) from every class in
// a jar, in place. ClassReader.SKIP_DEBUG drops all five —
// SourceDebugExtension is the SMAP attribute (Kotlin inline
// functions carry one). The SMAP text itself survives inside the
// kotlin.jvm.internal.SourceDebugExtension runtime annotation,
// which the pass keeps, so the only loss is debugger stepping
// into inlined Kotlin code. It normally runs as the precompiled
// class (tools/strip-debug/StripDebug.class — see runStripTool in
// strip_debug.go); the single-file launch below is the desktop
// fallback for checkouts that predate the class. The tool is
// embedded here so it ships with the CLI and needs no separate
// build step.
//
// WHY THIS EXISTS — R8 cannot strip these attributes itself, and
// the obvious config cannot either (verified live against the
// bundled R8 9.5.33, 2026-11-26, see
// ~/workspace/aixfy-cli-go-analysis/r8-strip/):
//   - `-keepattributes !SourceFile,!LineNumberTable` parses but
//     does nothing: R8's pg-compat parser accepts `!` tokens and
//     ProguardKeepAttributes.update() only lets `!` *prevent* a
//     later wildcard from matching — with no wildcard present it
//     is a no-op (source: ProguardKeepAttributes.java,
//     fromPatterns() starts from all-false).
//   - An explicit -keepattributes allowlist that omits them does
//     not strip them either: the allowlist DOES control Signature,
//     InnerClasses, Exceptions and *Annotation* (verified: those
//     appear in the output only when listed), but LineNumberTable
//     stays in both --classfile and DEX output, in both
//     --pg-compat and full mode. InternalOptions has no accessor
//     for keepAttributes.lineNumberTable at all — R8 keeps line
//     numbers for retracing through its debug-info pipeline,
//     not through -keepattributes.
//   - The only thing -keepattributes changed was ADDING
//     Signature/InnerClasses/Exceptions (absent from R8's default
//     output), making the jar BIGGER — so no allowlist is added.
//
// The ASM pass is therefore the mechanism: ClassReader.SKIP_DEBUG
// drops exactly the five debug attributes and nothing else.
// Measured on AdMob's R8-shrunk AndroidRuntime.jar: 1,568,904 B
// -> 1,230,983 B (-337,921 B, -22%) with annotations untouched
// (javap -v verified). Note Signature/InnerClasses are not in
// real R8 output at all — the R8 rules keep only
// RuntimeVisibleAnnotations — so there was nothing of those to
// preserve there; the strip's guarantee is only that it does not
// remove them when present (unit test, synthetic input).
//
// TRADEOFF (documented, deliberate): stack traces from the shipped
// extension lose file names and line numbers — crashes still
// report the class and method. The names are recoverable: the
// build saves the shrink mapping next to the .aix
// (out/<name>.mapping.txt — see publishShrinkMapping in build.go),
// so `aixfy retrace` maps the obfuscated names back to the
// originals. This matches what the ProGuard path already ships
// (ProGuard strips these attributes by default, which is why
// ProGuard builds run ~500 KB smaller than R8 builds of the same
// classes).
//
// SAFETY: a class ASM cannot parse (a class-file version newer
// than the bundled ASM 9.11.1 supports — majors up to 71 were
// verified stripped live, 2026-11-23; 75 and 100 are copied
// through with a warning) is copied through unchanged
// with a warning, never failing the build — perfect working
// comes first, size second. Entry order, entry times and all
// non-class entries (.kotlin_module resources included) pass
// through untouched, so two builds of the same input are
// byte-identical.
//
// KOTLIN METADATA (NEW-13, 2026-11-27): the pass also drops the
// kotlin.Metadata annotation from every class — except a class
// annotated @Serializable, and not at all when kotlin-reflect is
// in the jar (see hasKotlinReflect) or in a dependency that ships
// whole (A4-L2: runStripTool passes those jars as extra arguments,
// so a shared_deps jar or a resource AAR shipped as-is counts
// too). WHY: A-P2-1 keeps
// @Metadata on every Kotlin class in the merged jars, and each
// @Metadata carries its full d1/d2 metadata strings in the
// constant pool — ~700 KB of it in OneSignal's shrunk jar
// (1,693 classes), which pushed the .aix over the 4 MB Designer
// limit on both shrinkers. Neither shrinker can drop it: the
// annotation is kept by -keepattributes RuntimeVisibleAnnotations
// and there is no per-annotation keep selector. Nothing at
// runtime reads it in a normal closure: kotlin-reflect is the
// only reflective reader, and it is absent (the pass skips the
// strip entirely when its implementation classes are in the
// jar); kotlinx-serialization looks its generated serializers
// up by class name, not by metadata — and a @Serializable class
// keeps its @Metadata anyway, so even a reflective serializer
// lookup still finds what it needs. Data/sealed-class machinery
// (copy, componentN, is-checks) is real code, not metadata, so
// it is untouched. The extension's own Java classes never carry
// @Metadata; a Kotlin extension's own classes lose it too unless
// @Serializable — member reflection on them needs
// kotlin-reflect, which the hatch above protects. Dropping the
// annotation also drops its now-unreferenced constant-pool
// strings (ClassWriter rebuilds the pool from what is visited),
// which is where the size actually is.
//
// The metadata strip runs TWICE in a shrinking build, in two
// modes (second argument "meta-only"): first on the merged jar
// before either shrinker (debug attributes untouched), because
// stripping only after shrinking recovers the strings but not
// the ~50 Kotlin runtime classes the shrinkers keep alive
// through the metadata; then, on the R8 path only, the full
// pass after shrinking (debug attributes + any metadata that
// survived — @Serializable classes keep theirs through both).
// The ProGuard path runs no post-shrink strip: the pre-shrink
// strip already removed the metadata, and ProGuard strips the
// debug attributes by default.
const stripDebugJava = `import org.objectweb.asm.*;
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
}`
