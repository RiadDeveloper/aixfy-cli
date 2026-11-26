package commands

// stripDebugJava is the ASM pass that removes debug attributes
// (SourceFile, SourceDebugExtension, LineNumberTable,
// LocalVariableTable, LocalVariableTypeTable) from every class in
// a jar, in place. ClassReader.SKIP_DEBUG drops all five —
// SourceDebugExtension is the SMAP attribute (Kotlin inline
// functions carry one). The SMAP text itself survives inside the
// kotlin.jvm.internal.SourceDebugExtension runtime annotation,
// which the pass keeps, so the only loss is debugger stepping
// into inlined Kotlin code. It
// runs as a single-file Java program
// (java -cp asm-9.11.1.jar StripDebug.java <jar>), the same shape
// as obfuscateStringsJava: the tool is embedded here so it ships
// with the CLI and needs no separate build step.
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
// Measured on AdMob's R8-shrunk AndroidRuntime.jar: 1,503,440 B
// -> 1,256,286 B (-247,154 B, -16%) with annotations untouched
// (javap -v verified). Note Signature/InnerClasses are not in
// real R8 output at all — the R8 rules keep only
// RuntimeVisibleAnnotations — so there was nothing of those to
// preserve there; the strip's guarantee is only that it does not
// remove them when present (unit test, synthetic input).
//
// TRADEOFF (documented, deliberate): stack traces from the shipped
// extension lose file names and line numbers — crashes still
// report the class and method. No mapping file is retained (the
// build passes no --pg-map-output), so there is nothing to
// retrace with afterwards. This matches what the ProGuard
// path already ships (ProGuard strips these attributes by
// default, which is why ProGuard builds run ~500 KB smaller than
// R8 builds of the same classes).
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
const stripDebugJava = `import org.objectweb.asm.*;
import java.io.*;
import java.nio.file.*;
import java.util.zip.*;

public class StripDebug {
    public static void main(String[] args) throws Exception {
        Path jarPath = Paths.get(args[0]);
        long beforeBytes = Files.size(jarPath);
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
                    byte[] stripped = stripClass(name, original);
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
        System.out.println("Stripped SourceFile/LineNumberTable attributes: " + beforeBytes + " -> " + afterBytes
                + " bytes (" + strippedClasses + " classes stripped"
                + (skippedClasses > 0 ? ", " + skippedClasses + " copied unchanged" : "") + ")");
    }

    // Returns the stripped bytes, or null when the class cannot be
    // parsed (copied through unchanged by the caller, with a
    // warning — stripping must never break a build).
    private static byte[] stripClass(String name, byte[] classBytes) {
        try {
            ClassReader cr = new ClassReader(classBytes);
            ClassWriter cw = new ClassWriter(0);
            // SKIP_DEBUG drops SourceFile, SourceDebugExtension,
            // LineNumberTable, LocalVariableTable and
            // LocalVariableTypeTable, and nothing else. Flag 0 (no COMPUTE_MAXS/FRAMES):
            // the code is untouched, so max stack/locals and the
            // StackMapTable pass through exactly as written.
            cr.accept(cw, ClassReader.SKIP_DEBUG);
            return cw.toByteArray();
        } catch (Exception e) {
            System.err.println("warning: could not strip debug attributes from "
                    + name + " (" + e.getMessage() + "); keeping original");
            return null;
        }
    }
}`
