package commands

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// Xtend support (`xtend: true` in aixfy.yml).
//
// A `.xtend` file under `src/` (same layout as the Java sources)
// is compiled with the Xtend batch compiler
// (org.eclipse.xtend.core 2.38.0, from Maven Central) to generated
// Java, which then feeds the normal javac pipeline — pre-compile
// pass, annotation processor, D8 — exactly like a hand-written
// .java file. The generated Java keeps the source annotations
// (@DesignerComponent, @SimpleFunction, …), so the processor sees
// the component exactly as if it had been written in Java (verified
// live: an Xtend-written component builds a valid .aix with its
// methods in components.json).
//
// The compiler is a build tool, like kotlinc, and it is ours:
// AixfyXtend (`aixfy-xtend-compiler/`, package
// com.riaddeveloper.aixfy.xtendcompiler) drives Eclipse's Xtend
// 2.38.0 engine in-process from the bundled driver+engine jars
// (compilers/xtend-compiler/: signed driver, unsigned merged
// engine — see AixfyXtendClasspath), so `xtend:
// true` builds offline with no sync step — the same shape as
// AixfyC for Kotlin. The driver also fixes the failure signal:
// Eclipse's Main exits 0 while errors were reported in some cases,
// and the driver exits 1 whenever ERROR issues were reported. When
// the bundled jar is absent (a minimal install), the build falls
// back to the Eclipse batch compiler from the build-libs box, which
// `aixfy sync` fills when a project sets `xtend: true` (42
// artifacts, ~27 MB — Xtext, EMF, Guice, ECJ). The two small
// runtime libraries the generated code may need
// (org.eclipse.xtend.lib, org.eclipse.xtext.xbase.lib) resolve as
// ordinary compile-scope project dependencies instead, so they land
// on the compile classpath and merge into AndroidRuntime.jar —
// MIT's runtime does not provide them, unlike the Kotlin stdlib.
//
// Why 2.38.0: a deliberate pin, not a hard ceiling. 2.40.0 and
// later moved org.eclipse.xtend.core to groupId org.eclipse.xtext
// (Maven relocation), so a newer compiler jar exists under the new
// coordinates — 2.38.0 is simply the newest under the old
// coordinates, and the version aixfy is verified against. Pinning
// the version here means a newer Xtend needs a deliberate change,
// not a silent drift.
//
// The generated Java lives in `.AIXFY/build/gen/xtend/` (build
// intermediates only, never in `src/`), and the fingerprint already
// hashes the whole `src/` tree plus aixfy.yml, so editing a .xtend
// file or toggling the flag triggers a rebuild. The compiler also
// reads the AIDL-generated Java as an extra source root (see
// xtendSrcDirs), so an Xtend component can call an AIDL Stub —
// without it the Stub is unresolvable at Xtend-compile time even
// though the same code compiles fine from Java.
//
// Honest limits (also in README): the static analyzer only reads
// .java/.kt sources, so it never sees Xtend components (its
// pre-build diagnostics simply do not apply to them — the
// processor still generates the real metadata from the compiled
// classes); and `aixfy ide` writes no Xtend editor glue — VS
// Code/IntelliJ/Eclipse see the generated Java, not the .xtend
// sources.

// xtendBatchMain is the batch compiler's CLI entry point. (The
// XtendBatchCompiler class itself has no main method.)
const xtendBatchMain = "org.eclipse.xtend.core.compiler.batch.Main"

// compilerTempDir resolves the temp directory a compiler JVM may
// write into — and CREATES it, proving it is writable, before the
// compiler ever runs.
//
// The JVM default is the trap: the bundled Termux OpenJDK has its
// default java.io.tmpdir compiled in as
// /data/data/com.termux/files/usr/tmp (the string is in the JDK's
// libjvm.so), used whenever TMPDIR is absent from the JVM's
// environment — and that path belongs to the real Termux app, so
// this app can neither create it nor write under it. The app does
// hand TMPDIR to the CLI (TermuxSetup.env), so the env chain SHOULD
// deliver it, but the observed Xtend failure proves it does not
// reliably reach the compiler JVM on the phone; this helper removes
// that dependency entirely by resolving + creating the dir in the
// CLI itself. Every compiler JVM the CLI spawns (Xtend, Kotlin
// daemon + cold AixfyC + KaptCli fallback, `aixfy test`'s Kotlin
// compile) must take its -Djava.io.tmpdir from here, never the JVM
// default.
//
// Resolution order: $TMPDIR when set (what the JVM would already
// use — kept, but created and probe-written first, so a set-but-
// unusable TMPDIR fails loudly here instead of inside the
// compiler); else <toolRoot>/temp/<subdir> (the install's own temp
// area — on the app this is <filesDir>/temp, the app's own private
// dir); else the OS temp dir under aixfy-<subdir> (a bare checkout
// with no tool tree).
func compilerTempDir(fs *services.FileService, subdir string) (string, error) {
	if tmp := strings.TrimSpace(os.Getenv("TMPDIR")); tmp != "" {
		if err := ensureWritableDir(tmp); err == nil {
			return tmp, nil
		} else if !isAppTermuxEnv() && runtime.GOOS != "android" {
			// Desktop: a set-but-unusable TMPDIR is the user's
			// own setting — fail loudly naming it. In the app
			// environment it is inherited garbage (the real
			// Termux app's tmp path, 2026-12-17): never pass it
			// through, fall back to the app-owned temp below.
			return "", fmt.Errorf("cannot use temp directory %s (from $TMPDIR): %w", tmp, err)
		}
	}
	if root, ok := fs.ResolveLibPath(); ok && root != "" {
		dir := filepath.Join(root, "temp", subdir)
		if err := ensureWritableDir(dir); err != nil {
			return "", fmt.Errorf("cannot create temp directory %s: %w", dir, err)
		}
		return dir, nil
	}
	dir := filepath.Join(os.TempDir(), "aixfy-"+subdir)
	if err := ensureWritableDir(dir); err != nil {
		return "", fmt.Errorf("cannot create temp directory %s: %w", dir, err)
	}
	return dir, nil
}

// xtendTempDir resolves the temp directory the Xtend compiler may
// write its temp classes dir into — and CREATES it, proving it is
// writable, before the compiler ever runs. The engine
// (XtendBatchCompiler) defaults its temp dir to
// System.getProperty("java.io.tmpdir") and creates
// <tmpdir>/classes<nanotime> under it with mkdirs(); when that
// fails the build dies with "Error creating temp directory".
// See compilerTempDir for why the JVM default cannot be trusted
// on the phone.
func xtendTempDir(fs *services.FileService) (string, error) {
	return compilerTempDir(fs, "xtend")
}

// kotlinTempDir resolves the temp directory the Kotlin compiler
// JVMs may write into (daemon, cold AixfyC, KaptCli fallback —
// see compilerTempDir). The Kotlin engine writes no temp files
// of its own (kapt's dirs are explicit under the build dir), but
// the JVM and the compiler's internals can still reach for
// java.io.tmpdir, and the Xtend failure proved the Termux default
// kills a phone compiler JVM that runs without TMPDIR — so the
// Kotlin JVMs take the same pinned dir instead of betting the
// env chain delivers it.
func kotlinTempDir(fs *services.FileService) (string, error) {
	return compilerTempDir(fs, "kotlin")
}

// javacTempDir resolves the temp directory the javac compiler
// JVMs may write into (daemon, warmup — see compilerTempDir).
// The javac daemon JVM needs the same pinned dir as every other
// compiler JVM: without -Djava.io.tmpdir a phone JVM falls back
// to the Termux JDK's compiled-in tmp, which this app cannot
// write.
func javacTempDir(fs *services.FileService) (string, error) {
	return compilerTempDir(fs, "javac")
}

// d8TempDir resolves the temp directory the D8 dexer JVMs may
// write into (daemon, warmup — see compilerTempDir), same rule
// as javacTempDir.
func d8TempDir(fs *services.FileService) (string, error) {
	return compilerTempDir(fs, "d8")
}

// r8TempDir resolves the temp directory the R8 shrinker JVMs
// may write into (daemon, warmup — see compilerTempDir), same
// rule as javacTempDir.
func r8TempDir(fs *services.FileService) (string, error) {
	return compilerTempDir(fs, "r8")
}

// gradleTempDir resolves the temp directory the Gradle launcher
// JVM (and, embedded, Gradle itself) may write into, same rule
// as compilerTempDir. The launcher took no -Djava.io.tmpdir at
// all until the phone AdMob build died in embedded resolution
// on the Termux JDK's compiled-in tmp path (2026-12-17).
func gradleTempDir(fs *services.FileService) (string, error) {
	return compilerTempDir(fs, "gradle")
}

// ensureWritableDir creates dir (with parents) and proves it is
// writable with a probe file, which is removed again. MkdirAll
// alone only proves the path exists: a dir owned by another app
// (the real Termux's /data/data/com.termux/files/usr/tmp on a
// phone with Termux installed) passes MkdirAll yet rejects every
// write — the compiler would then die inside createTempDir with
// the same confusing error this check exists to prevent.
func ensureWritableDir(dir string) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	probe, err := os.CreateTemp(dir, ".aixfy-write-test-*")
	if err != nil {
		return err
	}
	name := probe.Name()
	_ = probe.Close()
	return os.Remove(name)
}

// runXtendCompiler runs the Xtend batch compiler over a project's
// src/ directory: compilerJars is the compiler classpath
// (XtendCompilerJars), projectCp the classpath the generated code
// compiles against (the extension's normal compile classpath —
// android.jar, runtime jars, dependencies, plus the two Xtend
// runtime libraries), srcDirs the source roots holding the .xtend
// files (the project src/ plus generated-source roots — see
// compileXtendFiles), genDir where the generated Java goes, tempDir
// a writable temp directory for the compiler's temp classes dir
// (see xtendTempDir — never the JVM default), javaExe the java
// launcher. logFn receives the compiler's output lines for the
// build log.
//
// The compiler's exit code alone cannot be trusted: a missing
// xtext.xbase.lib on the project classpath logs errors yet exits
// 0 with no output. So the caller also passes the expected
// outputs, and a missing one fails loudly with the compiler log
// attached — a half-generated tree must never reach javac, where
// it would die as a confusing "cannot find symbol".
func runXtendCompiler(compilerJars, projectCp []string, srcDirs []string, genDir string, tempDir string, javaExe string, logFn func(string)) ([]string, error) {
	args := append(fastJVMArgs(),
		// The engine reads java.io.tmpdir for its temp classes
		// dir; -D here pins it to the dir the caller created,
		// and -tempdir below tells Main to use the same dir
		// explicitly. Without both, a phone JVM falls back to
		// the Termux JDK's compiled-in
		// /data/data/com.termux/files/usr/tmp and the build dies
		// creating the temp dir (see xtendTempDir).
		"-Djava.io.tmpdir="+getShortPath(tempDir),
		"-cp", strings.Join(compilerJars, getCpSeparator()),
		xtendBatchMain,
		"-cp", strings.Join(projectCp, getCpSeparator()),
		// UTF-8, always: string templates use « » for interpolation,
		// and the platform default encoding reads them as invalid
		// bytes (U+FFFD) — the template then compiles to a literal
		// string with the interpolation silently lost.
		"-encoding", "UTF-8",
		"-d", getShortPath(genDir),
		"-tempdir", getShortPath(tempDir),
	)
	for _, srcDir := range srcDirs {
		args = append(args, getShortPath(srcDir))
	}
	output := &lineCollector{}
	collecting := func(line string) {
		output.add(line)
		if logFn != nil {
			logFn(line)
		}
	}
	pr := &utils.ProcessRunner{LogCallback: collecting, SlowNote: "Compiling Xtend sources"}
	// No token here: this is the Eclipse-engine fallback, which
	// runs third-party engine jars from the sync box, not our
	// AixfyXtend driver.
	if err := pr.RunExecutable(javaExe, args, nil); err != nil {
		return nil, fmt.Errorf("Xtend compiler failed: %w%s", err, failureTail("compiler output", output.joined()))
	}
	return output.snapshot(), nil
}

// aixfyXtendDriverArgs builds the AixfyXtend driver arguments
// (the content of the xtendc.args file) from the project
// classpath, source roots, output dir and temp dir. One builder,
// shared by the cold spawn (runAixfyXtendCompiler) and the
// daemon attempt (tryXtendDaemonCompile writes the same file
// before trying the daemon), so both paths compile from
// byte-identical inputs.
func aixfyXtendDriverArgs(projectCp []string, srcDirs []string, genDir string, tempDir string) []string {
	driverArgs := []string{
		"--cp", strings.Join(projectCp, getCpSeparator()),
		// UTF-8, always: string templates use « » for interpolation,
		// and the platform default encoding reads them as invalid
		// bytes (U+FFFD) — the template then compiles to a literal
		// string with the interpolation silently lost.
		"--encoding", "UTF-8",
		"--out", getShortPath(genDir),
		// The engine reads java.io.tmpdir for its temp classes
		// dir; --tempdir here pins it to the dir the caller
		// created, and -Djava.io.tmpdir below covers any other
		// java.io.tmpdir use in this JVM. Without both, a phone
		// JVM falls back to the Termux JDK's compiled-in
		// /data/data/com.termux/files/usr/tmp and the build dies
		// creating the temp dir (see xtendTempDir).
		"--tempdir", getShortPath(tempDir),
	}
	for _, srcDir := range srcDirs {
		driverArgs = append(driverArgs, getShortPath(srcDir))
	}
	return driverArgs
}

// tryXtendDaemonCompile attempts one Xtend compile through the
// daemon (see xtend_daemon.go), under the
// serve-through-daemon policy (see tryKotlinDaemonCompile
// for the return contract, which is the same here).
func (bc *BuildCommand) tryXtendDaemonCompile(driverCp []string, argsFile string) (bool, error) {
	if !xtendDaemonEnabled(bc.noDaemon) {
		return false, nil
	}
	javaMajor, err := bc.getJavaMajorVersionE()
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Xtend daemon unavailable: could not determine Java version: %v", err))
		return false, nil
	}
	client := newXtendDaemonClient(bc.fs, bc.logLine, bc.lgr.Dbg, bc.lgr.Debug, bc.javaExe(), javaMajor, driverCp)
	client.notice = bc.lgr.Info
	served, err := client.compile(argsFile, bc.detachedDaemonStarter(daemonToolXtend))
	if !served {
		if err != nil {
			// The daemon timed out (wedged — its handler
			// never answered) and was killed; the cold
			// compile below still runs, so this is a
			// warning, not a failure — but it must be loud:
			// before this fix the same stall showed only
			// the 15s "Still working" heartbeat, forever.
			bc.lgr.Warn(fmt.Sprintf("%v — falling back to a direct compile", err))
		}
		return false, nil
	}
	bc.xtendDaemonServed = true
	return true, err
}

// runAixfyXtendCompiler runs OUR Xtend compiler driver (AixfyXtend,
// compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar) over a project's
// src/ directory: driverCp is the driver+engine classpath
// (AixfyXtendClasspath: signed driver, unsigned engine jar),
// projectCp the classpath the generated code compiles against, srcDirs
// the source roots, genDir where the generated Java goes, tempDir a
// writable temp directory for the compiler's temp classes dir (see
// xtendTempDir — never the JVM default). The driver is invoked by
// main class + args file, like AixfyC, and exits 1 whenever ERROR
// issues were reported — even when the engine's compile() returns
// true. The fallback path (runXtendCompiler over the sync-box jars)
// stays for installs without the bundled jar.
func runAixfyXtendCompiler(driverCp []string, projectCp []string, srcDirs []string, genDir string, tempDir string, javaExe string, argsFile string, logFn func(string)) ([]string, error) {
	driverArgs := aixfyXtendDriverArgs(projectCp, srcDirs, genDir, tempDir)
	if err := writeArgsFile(argsFile, driverArgs); err != nil {
		return nil, fmt.Errorf("failed to write Xtend driver args file %s: %w", argsFile, err)
	}
	// -Djava.io.tmpdir MUST be a real argv entry (not in the args
	// file): it is a JVM option, and JVM options are read from
	// argv only — anything in the args file is a program argument
	// to the driver.
	args := append(fastJVMArgs(),
		"-Djava.io.tmpdir="+getShortPath(tempDir),
		"-cp", strings.Join(shortPaths(driverCp), getCpSeparator()),
		services.AixfyXtendMainClass,
		"@"+getShortPath(argsFile),
	)
	output := &lineCollector{}
	collecting := func(line string) {
		output.add(line)
		if logFn != nil {
			logFn(line)
		}
	}
	pr := &utils.ProcessRunner{LogCallback: collecting, SlowNote: "Compiling Xtend sources"}
	// Token "xtend-driver": the AixfyXtend driver validates it on
	// startup.
	if err := pr.RunExecutableWithToken(javaExe, args, nil, jarsecurity.JarIDXtendDriver); err != nil {
		return nil, fmt.Errorf("Xtend compiler failed: %w%s", err, failureTail("compiler output", output.joined()))
	}
	return output.snapshot(), nil
}

// xtendSrcDirs is the list of source roots the Xtend batch
// compiler reads: the project src/ first, then every generated
// source root that already holds .java files at this point in the
// build. AIDL runs before Xtend (build.go compile), so the
// AIDL-generated Java lives in the gen/aidl dir by now — without
// it on the source path an Xtend component calling the
// AIDL-generated Stub fails with "cannot be resolved to a type",
// even though the same stub compiles fine from Java (X05).
// Generated Java is never copied into the Xtend output dir: the
// compiler only emits Java for .xtend files, so the gen/aidl files
// cannot collide with the generated list below.
func (bc *BuildCommand) xtendSrcDirs() []string {
	srcDirs := []string{bc.fs.SrcDir()}
	if aidlDir := bc.fs.BuildGenAidlDir(); dirHasJavaFiles(aidlDir) {
		srcDirs = append(srcDirs, aidlDir)
	}
	return srcDirs
}

// dirHasJavaFiles reports whether dir holds at least one .java
// file (any depth). A missing dir reports false.
func dirHasJavaFiles(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(path), ".java") {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// compileXtendFiles runs the Xtend compiler over every .xtend file
// and returns the generated .java files, which the caller feeds into
// the normal javac pipeline. Our own driver (AixfyXtend, bundled fat
// jar) runs first; the Eclipse batch compiler from the sync box is
// the fallback when the bundled jar is absent. A missing compiler
// fails loudly with the sync hint; a .xtend file that produces no
// Java fails loudly with the file named and the compiler log
// attached.
func (bc *BuildCommand) compileXtendFiles(cfg *config.Config, xtendFiles []string, compileClasspath []string) ([]string, error) {
	genDir := bc.fs.BuildGenXtendDir()
	if err := os.RemoveAll(genDir); err != nil {
		return nil, fmt.Errorf("failed to clean Xtend output dir %s: %w", genDir, err)
	}
	if err := os.MkdirAll(genDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create Xtend output dir %s: %w", genDir, err)
	}

	// The compiler needs a writable temp dir for its temp classes
	// dir — resolved and created here, before either compiler
	// path runs, never the JVM default (see xtendTempDir: the
	// Termux JDK's compiled-in /data/data/com.termux/files/usr/
	// tmp kills a phone build when TMPDIR never reaches the
	// compiler JVM).
	tmpDir, err := xtendTempDir(bc.fs)
	if err != nil {
		return nil, err
	}

	// Expected outputs, computed from the sources before running:
	// src/com/example/Foo.xtend -> gen/com/example/Foo.java.
	// The compiler is expected to produce exactly these; a missing
	// one means the file failed to compile, even when the process
	// exits 0 (see runXtendCompiler).
	expected := make([]string, 0, len(xtendFiles))
	for _, f := range xtendFiles {
		rel, err := filepath.Rel(bc.fs.SrcDir(), f)
		if err != nil {
			return nil, fmt.Errorf("Xtend source %s is not under src/ (%s): %w", f, bc.fs.SrcDir(), err)
		}
		// R2-B3: a source outside src/ (e.g. a symlinked subdir
		// whose target path leaked through) would make rel
		// escape with ../… and the expected output would land
		// outside the gen dir — the old code then failed with
		// the misleading "produced no Java" although the Java
		// was generated. listSourceFiles reports logical
		// (through-symlink) paths, so this should not happen
		// for walked sources; fail loudly and name the file
		// instead of misreporting a compiler failure.
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("Xtend source %s is outside src/ (%s) — move it (or its symlinked directory) under src/ so the compiler can see it", f, bc.fs.SrcDir())
		}
		expected = append(expected, filepath.Join(genDir, strings.TrimSuffix(rel, filepath.Ext(rel))+".java"))
	}

	var output []string
	if driverCp, err := bc.lib.AixfyXtendClasspath(); err == nil && len(driverCp) > 0 {
		// Warm daemon first: a running daemon compiles in-process
		// in ~1s; when it is unavailable this falls through to
		// the cold spawn below, so a daemon failure never breaks a
		// build. A daemon compile failure (served=true) returns
		// here and is never retried cold. The args file is written
		// once here and shared by both paths, so the daemon and
		// the cold spawn compile from byte-identical inputs.
		argsFile := filepath.Join(bc.fs.BuildFilesDir(), "xtendc.args")
		if err := writeArgsFile(argsFile, aixfyXtendDriverArgs(compileClasspath, bc.xtendSrcDirs(), genDir, tmpDir)); err != nil {
			return nil, fmt.Errorf("failed to write Xtend driver args file %s: %w", argsFile, err)
		}
		if served, err := bc.tryXtendDaemonCompile(driverCp, argsFile); served {
			if err != nil {
				return nil, err
			}
		} else {
			output, err = runAixfyXtendCompiler(driverCp, compileClasspath, bc.xtendSrcDirs(), genDir, tmpDir, bc.javaExe(), argsFile, bc.logLine)
			if err != nil {
				return nil, err
			}
		}
	} else if err != nil && !errors.Is(err, services.ErrAixfyXtendAbsent) {
		// The driver is present but the engine jar is missing or
		// failed verification: a broken/tampered install. Fail
		// loudly before any JVM runs — never silently fall back
		// to the sync-box jars (docs/jar-security.md).
		return nil, err
	} else {
		compilerJars, err := bc.lib.XtendCompilerJars()
		if err != nil {
			return nil, fmt.Errorf("Xtend compiler not found (no bundled compilers/xtend-compiler/aixfy-xtend-compiler-%s.jar, and %v) — the Aixfy install is incomplete: reinstall Aixfy, or run `aixfy sync --self` to fetch %s explicitly", services.XtendVersion, err, services.XtendCoreCoord)
		}
		output, err = runXtendCompiler(compilerJars, compileClasspath, bc.xtendSrcDirs(), genDir, tmpDir, bc.javaExe(), bc.logLine)
		if err != nil {
			return nil, err
		}
	}

	var missing []string
	for _, want := range expected {
		if _, err := os.Stat(want); err != nil {
			missing = append(missing, want)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("Xtend compiler produced no Java for %d .xtend file(s) (missing: %s) — the .xtend sources have errors%s", len(missing), strings.Join(missing, ", "), failureTail("compiler output", strings.Join(output, "\n")))
	}

	var generated []string
	walkErr := filepath.WalkDir(genDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(path), ".java") {
			generated = append(generated, path)
		}
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("failed to list generated Xtend sources in %s: %w", genDir, walkErr)
	}
	sort.Strings(generated)
	bc.lgr.Info(fmt.Sprintf("Compiled %d Xtend file(s) -> %d generated Java file(s)", len(xtendFiles), len(generated)))
	return generated, nil
}
