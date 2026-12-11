package commands

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"aixfy/pkg/utils"
)

// jarHasKotlinReflect reports whether a jar carries kotlin-reflect's
// implementation: kotlin/reflect/jvm/internal (the reflection engine)
// or kotlin/reflect/full (member introspection). The stdlib's own
// kotlin/reflect interfaces (KClass, KCallable, ...) do not count —
// they cannot read @Metadata. It mirrors hasKotlinReflect in the
// strip tool (aixfy-strip-debug/StripDebug.java); an unreadable jar
// counts as no-reflect, the same way the tool treats one.
func jarHasKotlinReflect(jarPath string) bool {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return false
	}
	defer zr.Close()
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "kotlin/reflect/jvm/internal/") ||
			strings.HasPrefix(f.Name, "kotlin/reflect/full/") {
			return true
		}
	}
	return false
}

// refOnlyHasKotlinReflect reports whether any dependency that ships
// whole (shared_deps, resource AARs shipped as-is — bc.refOnlyJars,
// set during the merge) carries kotlin-reflect (A4-L2). The merged
// jar alone cannot answer that: the reflect implementation ships in
// the same .aix but never merges, so the strip tool and the
// ProGuard rules must both be told about it.
func (bc *BuildCommand) refOnlyHasKotlinReflect() bool {
	for _, jarPath := range bc.refOnlyJars {
		if jarHasKotlinReflect(jarPath) {
			return true
		}
	}
	return false
}

// stripKotlinMetadata runs the embedded ASM pass (stripDebugJava)
// in meta-only mode over a jar in place: the kotlin.Metadata
// annotation is dropped from every class except @Serializable
// ones, and not at all when kotlin-reflect is in the jar — debug
// attributes are left untouched. kotlin-reflect in a dependency
// that ships whole (shared_deps, resource AARs shipped as-is)
// counts too (A4-L2): runStripTool passes those jars to the tool
// as extra arguments, so the hatch sees them. Run calls it on the merged jar
// BEFORE either shrinker, when Kotlin metadata is kept
// (keepKotlin): with the annotations gone before shrinking, the
// shrinkers cannot keep extra code alive through them either
// (ProGuard/R8 keep the Kotlin runtime classes the metadata
// references — ~50 stdlib classes in OneSignal — even though
// nothing at runtime reads the metadata). The post-shrink strip
// below then only has the debug attributes left to do on the R8
// path, and nothing at all left to do on the ProGuard path.
func (bc *BuildCommand) stripKotlinMetadata(jarPath string) error {
	defer bc.profile("strip kotlin metadata", time.Now())
	// T3: the meta-only strip is a pure function of the merged
	// jar bytes + the ref-only jars + the strip tool itself, and
	// it costs a cold JVM spawn plus an ASM rewrite of every
	// Kotlin class (~500-800ms sandbox on KtBasic) on EVERY
	// Kotlin shrinker build — including unchanged rebuilds where
	// the R8 cache then hits and the strip was the only real
	// work left in that stretch. Cache the stripped jar in the
	// shared cache (strip_cache.go); a hit installs it and
	// replays the tool's log lines, a miss runs the tool exactly
	// as before and stores the result. Any cache failure is a
	// miss, never a build failure.
	if key, err := bc.computeStripCacheKey(jarPath, bc.r8CacheJDKString()); err == nil {
		if bc.tryStripCacheHit(key, jarPath) {
			return nil
		}
		var lines []string
		err := bc.runStripToolWithLog(jarPath, func(line string) {
			lines = append(lines, line)
			bc.logLine(line)
		}, "meta-only")
		if err == nil {
			bc.storeStripCacheResult(key, jarPath, lines)
		}
		return err
	}
	return bc.runStripTool(jarPath, "meta-only")
}

// stripDebugAttributes runs the embedded ASM pass (stripDebugJava)
// over a jar in place: SourceFile, SourceDebugExtension,
// LineNumberTable, LocalVariableTable and LocalVariableTypeTable
// are removed from every class, and so is the kotlin.Metadata
// annotation — except on @Serializable classes, and not at all
// when kotlin-reflect is in the jar (see strip_debug_java.go for
// the why). Nothing else is touched. It runs on the R8 path,
// after execR8 installs the shrunk jar (and after the
// .kotlin_module restore, so the jar that ships is exactly the
// jar that was stripped). The ProGuard path does not run it: the
// pre-shrink strip above already removed the metadata, and
// ProGuard strips the debug attributes by default. The
// single-file Java launch needs asm-9.11.1.jar on the classpath,
// like obfuscateStrings — but the precompiled class below is what
// runs whenever it exists (it is the only form the Android JVM
// bridge supports).
func (bc *BuildCommand) stripDebugAttributes(jarPath string) error {
	defer bc.profile("strip debug attributes", time.Now())
	return bc.runStripTool(jarPath)
}

func (bc *BuildCommand) runStripTool(jarPath string, extraArgs ...string) error {
	return bc.runStripToolWithLog(jarPath, bc.logLine, extraArgs...)
}

// runStripToolWithLog is runStripTool with the tool's output
// routed through logFn (the strip cache captures the lines on a
// miss so a hit can replay them verbatim).
func (bc *BuildCommand) runStripToolWithLog(jarPath string, logFn func(string), extraArgs ...string) error {
	asmJar, err := bc.fs.ResolveFilePath("tools", "asm-9.11.1.jar")
	if err != nil {
		return fmt.Errorf("failed to locate asm-9.11.1.jar (needed by shrunk-jar stripping): %w", err)
	}
	// D-P2-8: ASM runs on the JVM classpath here — hash-check it
	// against the signed manifest.
	if err := verifyOwnJarFile(bc.fs, bc.lgr, asmJar); err != nil {
		return err
	}

	// Precompiled StripDebug (tools/strip-debug/StripDebug.class,
	// built by scripts/build-strip-debug-class.sh from
	// aixfy-strip-debug/StripDebug.java): running the class is the
	// only form the Android JVM bridge supports — the old
	// `java StripDebug.java` single-file launch does not exist
	// under the bridge (or on ART). The class is also used on
	// desktop when present: same source, same ASM, same output
	// (verified by the byte-identical AdMob --r8 pin). Only when
	// the class is missing (a checkout that predates it) does
	// the build fall back to writing StripDebug.java and
	// launching it as a source file, exactly as before.
	if classDir, err := bc.fs.ResolveFilePath("tools", "strip-debug"); err == nil {
		if _, err := os.Stat(filepath.Join(classDir, "StripDebug.class")); err == nil {
			// R2-J1: the precompiled classes run as JVM code —
			// hash-check them against the signed tools manifest
			// before executing, like the ASM jar above.
			if err := bc.verifyStripDebugClasses(classDir); err != nil {
				return err
			}
			pr := &utils.ProcessRunner{LogCallback: logFn}
			cp := asmJar + string(filepath.ListSeparator) + classDir
			args := append(fastJVMArgs(),
				"-cp", cp,
				"StripDebug",
				jarPath,
			)
			args = append(args, extraArgs...)
			// A4-L2: kotlin-reflect can ship whole (shared_deps,
			// resource AARs shipped as-is) without merging — the
			// strip tool scans these jars too before deciding
			// whether @Metadata may be dropped. They travel as
			// plain extra arguments, after the mode token.
			args = append(args, bc.refOnlyJars...)
			return pr.RunExecutable(bc.javaExe(), args, nil)
		}
	}

	// Android: the source-file fallback below cannot run under
	// the JVM bridge (`java File.java` source launch does not
	// exist there) — fail loudly naming the missing precompiled
	// class instead of dying cryptically inside the runner.
	if runtime.GOOS == "android" {
		return fmt.Errorf("tools/strip-debug/StripDebug.class is missing — the Android bundle is incomplete (reinstall the app)")
	}

	javaFile := filepath.Join(bc.fs.BuildFilesDir(), "StripDebug.java")
	if err := os.WriteFile(javaFile, []byte(stripDebugJava), 0644); err != nil {
		return err
	}
	defer os.Remove(javaFile)

	pr := &utils.ProcessRunner{LogCallback: logFn}
	args := append(fastJVMArgs(),
		"-cp", asmJar,
		javaFile,
		jarPath,
	)
	args = append(args, extraArgs...)
	// A4-L2: see the precompiled branch above.
	args = append(args, bc.refOnlyJars...)

	return pr.RunExecutable(bc.javaExe(), args, nil)
}
