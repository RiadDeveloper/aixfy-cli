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
		// M4: the whole jar changed (a new edit), but almost
		// every class in it did not. The per-entry cache
		// reuses those classes' stripped bytes and runs the
		// tool only over the changed subset (strip_entry_
		// cache.go); any failure falls through to the
		// whole-jar tool run below on the untouched jar.
		if lines, ok := bc.tryStripEntryCache(jarPath); ok {
			for _, line := range lines {
				bc.logLine(line)
			}
			bc.storeStripCacheResult(key, jarPath, lines)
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
	// No whole-jar key (a tool jar could not be hashed): the
	// per-entry cache needs the same tool identity, so it
	// would fail the same way — run the tool directly, which
	// fails loudly if the install is really broken.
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

// stripDaemonMarker is the first line of a strip args file sent
// to the R8 daemon: it distinguishes a strip request from a
// shrink (whose args always start with --classfile). It must stay
// identical to STRIP_MARKER in AixfyR8Daemon.java.
const stripDaemonMarker = "AIXFY-STRIP-1"

// stripDaemonTimeout bounds one warm-daemon strip. The strip
// itself is a sub-second-to-~2s ASM pass even on a big merged
// jar; the bound exists for the queue, not the work — the
// daemon's accept loop is single-threaded, so a strip sent while
// another build's shrink runs in it waits for that shrink. 30s
// covers a wedged daemon detection without letting a strip queue
// for the 3-minute compile budget and lose to the cold spawn it
// replaces; on timeout the client kills the daemon (so the
// queued strip can never execute later against the cold-stripped
// jar) and the cold spawn runs. A var so tests can lower it.
var stripDaemonTimeout = 30 * time.Second

// tryStripDaemon attempts one strip pass through the warm R8
// daemon (see runStripToolWithLog). served=false means "run the
// cold spawn": daemon disabled (desktop without opt-in,
// --no-daemon), not warm, unresolvable jars, or the daemon failed
// to answer — a strip failure inside the daemon is reported by
// it as a transport error, so the cold spawn reproduces a real
// failure loudly instead of the daemon masking it. The daemon
// runs the same StripDebug.main with the same arguments (jar,
// optional "meta-only", ref-only jars — absolutized, because the
// daemon JVM's working directory is wherever it was started), so
// output bytes and log lines are identical to the cold spawn;
// the caller has already hash-verified the ASM jar and the
// StripDebug classes, and the daemon fingerprint covers both, so
// a warm daemon can only be running the verified bytecode.
func (bc *BuildCommand) tryStripDaemon(jarPath string, logFn func(string), extraArgs []string) (bool, error) {
	if !r8DaemonEnabled(bc.noDaemon) {
		return false, nil
	}
	toolsJar, err := bc.lib.DaemonToolsJar()
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("strip daemon unavailable: %v — stripping cold", err))
		return false, nil
	}
	r8Jar, err := bc.lib.R8Jar()
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("strip daemon unavailable: %v — stripping cold", err))
		return false, nil
	}
	javaMajor, err := bc.getJavaMajorVersionE()
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("strip daemon unavailable: cannot determine Java version (%v) — stripping cold", err))
		return false, nil
	}
	abs := func(p string) (string, error) {
		if filepath.IsAbs(p) {
			return p, nil
		}
		return filepath.Abs(p)
	}
	jarAbs, err := abs(jarPath)
	if err != nil {
		return false, nil
	}
	args := []string{stripDaemonMarker, jarAbs}
	args = append(args, extraArgs...)
	for _, ref := range bc.refOnlyJars {
		refAbs, err := abs(ref)
		if err != nil {
			return false, nil
		}
		args = append(args, refAbs)
	}
	argsFile := filepath.Join(bc.fs.BuildFilesDir(), "strip.args")
	if err := writeArgsFile(argsFile, args); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("strip daemon unavailable: cannot write the strip args file (%v) — stripping cold", err))
		return false, nil
	}
	client := newR8DaemonClient(bc.fs, nil, bc.lgr.Dbg, bc.lgr.Debug, bc.javaExe(), javaMajor, toolsJar, r8Jar)
	served, err := client.compileWarmOnly(argsFile, stripDaemonTimeout, logFn)
	if !served && err != nil {
		// Timeout: the daemon was wedged or busy past the strip
		// budget and has been killed; the cold spawn below still
		// runs, so this is a warning, not a failure — but loud,
		// like the R8 daemon timeout in tryR8DaemonCompile.
		bc.lgr.Warn(fmt.Sprintf("%v — falling back to a direct strip run", err))
	}
	if served {
		bc.lgr.Dbg("strip served by the warm R8 daemon")
	}
	return served, err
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
			// Warm strip service: when the R8 daemon is already
			// warm (the common edit-loop case — it shrinks this
			// same jar moments later/earlier), run the strip
			// inside it instead of cold-spawning a JVM for a
			// sub-second ASM pass (sandbox KtBasic edit loop:
			// strip-metadata 0.82s + strip-debug 0.13s cold).
			// Cold-if-not-warm exactly like the compiles: a cold
			// or busy-warming daemon is never queued on and never
			// started just to strip — the spawn below runs, byte-
			// identical. See tryStripDaemon.
			if served, err := bc.tryStripDaemon(jarPath, logFn, extraArgs); served {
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
