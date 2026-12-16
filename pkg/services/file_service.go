package services

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/paths"
)

// jvmRunnerWarnMu/jvmRunnerWarned keep the no-manifest warning in
// VerifyJvmRunner to once per process: JavaExe is called for every
// JVM spawn, and repeating the warning would spam the log.
var (
	jvmRunnerWarnMu sync.Mutex
	jvmRunnerWarned bool
)

type FileService struct {
	Cwd          string
	AIXFYHomeDir string
	lgr          *Logger
	// javaHomeOverride pins the JDK for compilation tools when a project
	// sets `java_home` in aixfy.yml. Empty means "use JAVA_HOME / PATH".
	javaHomeOverride string
	// configWarnedOnce keeps ConfigFile's multiple-candidates warning
	// to one per process: ConfigFile is called on nearly every command.
	configWarnedOnce bool
	// scratchPruneOnce bounds the orphaned build-scratch prune
	// (see buildScratchDir) to once per process.
	scratchPruneOnce sync.Once
	// configFileOverride is the --yml value (build/sync/sync build):
	// when set, ConfigFile returns it instead of searching for
	// aixfy.yml / aixfy.yaml / AIXFY.yml / AIXFY.yaml. Empty means
	// the default search. Stored absolute (resolved against Cwd).
	configFileOverride string
}

// SetJavaHome pins the JDK used by JavaExe/JavacExe/JavaHomeDir for this
// project. Pass "" to clear it (system JDK again). The path may be
// absolute or relative to the project directory, and a leading "~" is
// expanded to the user's home directory.
// Warn logs a warning through the service's logger, if it has one.
func (fs *FileService) Warn(msg string) {
	if fs.lgr != nil {
		fs.lgr.Warn(msg)
	}
}

func (fs *FileService) SetJavaHome(path string) {
	fs.javaHomeOverride = strings.TrimSpace(ExpandHome(path))
}

// SetConfigFile pins the config file ConfigFile returns, for the
// --yml flag on build/sync/sync build. A relative path is resolved
// against the project directory; an absolute path is used as-is.
// Pass "" to clear the override and go back to the default search
// (aixfy.yml, aixfy.yaml, AIXFY.yml, AIXFY.yaml, in that order).
// It does not check the file exists — callers fail loudly on a
// missing file before running, and LoadConfig errors on it anyway.
func (fs *FileService) SetConfigFile(path string) {
	path = strings.TrimSpace(ExpandHome(path))
	if path == "" {
		fs.configFileOverride = ""
		return
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(fs.Cwd, path)
	}
	fs.configFileOverride = filepath.Clean(path)
}

func NewFileService(cwd string, lgr *Logger) (*FileService, error) {
	// A nil logger is legal: the constructor warns on its own
	// paths (AIXFY_ANDROID_HOME / AIXFY_DATA_DIR), so default to
	// a discarding logger instead of panicking on the first
	// warning (D-P2-2). Same default in NewLibService.
	if lgr == nil {
		lgr = NewDiscardingLogger()
	}
	var homeDir string
	var exeDir string
	exePath, errExe := os.Executable()
	if errExe == nil {
		exeDir = filepath.Dir(exePath)
	}

	// First, check if a tool tree exists next to the executable or
	// in cwd. If it does, we are in portable mode and prioritize
	// the local installation directory.
	isPortable := false
	if exeDir != "" && paths.IsToolTreeDir(exeDir) {
		homeDir = exeDir
		isPortable = true
	}
	if !isPortable && paths.IsToolTreeDir(cwd) {
		// The tool tree was found in the cwd, so the cwd IS the
		// home dir — not the executable dir, which may live
		// elsewhere entirely.
		homeDir = cwd
		isPortable = true
	}

	if !isPortable {
		// Android (Flutter app / Termux): AIXFY_ANDROID_HOME is
		// the app-private tool-tree dir the app extracts the
		// bundle into. It wins over AIXFY_HOME on Android only —
		// desktop never reads it — so the app can point the CLI
		// at its private tree without disturbing a desktop
		// AIXFY_HOME the user may also have set.
		if runtime.GOOS == "android" {
			if val := os.Getenv("AIXFY_ANDROID_HOME"); val != "" {
				homeDir = ExpandHome(val)
				// Say so loudly when the app points at a directory
				// that holds no tool tree: without this, a wrong
				// value fails much later with a confusing error
				// (missing android.jar, missing JDK) that never
				// names the env var as the cause. A directory that
				// does not exist yet stays silent — extraction
				// simply has not run on first launch.
				if fi, err := os.Stat(homeDir); err == nil && fi.IsDir() && !paths.IsToolTreeDir(homeDir) {
					lgr.Warn("AIXFY_ANDROID_HOME points at " + homeDir + ", which holds no Aixfy tool tree (no platform/, runtime/, compilers/, optimizers/ or tools/aixfy-processor.jar) — the app may have extracted the bundle elsewhere, or extraction failed.")
				}
			}
		}
		if homeDir == "" {
			if val := os.Getenv("AIXFY_HOME"); val != "" {
				homeDir = ExpandHome(val)
				// C1-L5: a value ExpandHome could not resolve to
				// an absolute path — a plain relative path, or
				// ~user/ for an unknown user — must fail loudly
				// here instead of being used as the data dir
				// relative to the cwd (dependency store, caches
				// and upgrade temp landing inside a project
				// tree, and uninstall then refusing it as
				// non-absolute, so the stray data is never
				// cleaned up either).
				if !filepath.IsAbs(homeDir) {
					return nil, fmt.Errorf("AIXFY_HOME %q does not resolve to an absolute path — use an absolute path, or ~ or ~/... for your home directory", val)
				}
			} else if val := os.Getenv("AIXFY_DATA_DIR"); val != "" {
				lgr.Warn("AIXFY_DATA_DIR env var is deprecated. Use AIXFY_HOME instead.")
				homeDir = ExpandHome(val)
				if !filepath.IsAbs(homeDir) {
					return nil, fmt.Errorf("AIXFY_DATA_DIR %q does not resolve to an absolute path — use an absolute path, or ~ or ~/... for your home directory", val)
				}
			} else {
				// Per-user data directory, always user-writable. The old
				// fallback (the executable's directory) breaks every
				// command on a system-wide install — C:\Program Files,
				// /usr/local/bin and friends are not writable by a
				// normal user — so it is only the last resort when no
				// user config dir can be determined at all.
				homeDir = DefaultAixfyHomeDir()
				if homeDir == "" {
					if exeDir != "" {
						homeDir = exeDir
					} else {
						homeDir = cwd
					}
				}
			}
		}
	}

	// NOTE: the home dir is NOT created here. Every invocation —
	// including `aixfy --help` — used to MkdirAll it. It is created
	// on demand by the code that actually writes into it (cache boxes
	// via OpenCacheBox, upgrade's temp dir, ...).

	return &FileService{
		Cwd:          cwd,
		AIXFYHomeDir: homeDir,
		lgr:          lgr,
	}, nil
}

func (fs *FileService) SrcDir() string {
	return filepath.Join(fs.Cwd, "src")
}

func (fs *FileService) LocalDepsDir() string {
	return filepath.Join(fs.Cwd, "deps")
}

func (fs *FileService) DotAIXFYDir() string {
	return filepath.Join(fs.Cwd, ".AIXFY")
}

// ensureDir creates p (and parents) and returns it. A failure used
// to be silently ignored by every caller, so a build directory that
// could not be created only failed later with a confusing write
// error far from the cause. Warn loudly at the failure point
// instead — the path is still returned, so the caller's write
// fails with the real error if it proceeds.
func (fs *FileService) ensureDir(p string) string {
	if err := os.MkdirAll(p, 0755); err != nil {
		fs.Warn(fmt.Sprintf("could not create directory %s: %v", p, err))
	}
	return p
}

// buildScratchDir returns the redirected build-intermediates
// dir for a project on Android shared storage, or "" when the
// project keeps its intermediates in .AIXFY/build as always.
//
// Why: a project under /storage/emulated/0 (the app's projects
// folder) sits on the FUSE emulated-storage layer, where every
// create/write/rename of the thousands of intermediate files a
// build makes (classes, merged jars, R8/D8 scratch, args
// files) pays the FUSE tax — the 2026-12-15 phone report's
// 1.34s merge and 800ms R8 trim are sandbox 0.2s/0.05s work.
// The intermediates are pure scratch (nothing in the .aix
// carries their paths; the build lock, last_sync.json and the
// debug keystore stay in the project's .AIXFY), so they move
// to the app-private internal storage (AIXFYHomeDir is the
// app filesDir, /data/...) keyed by a hash of the project
// path. Bundle re-extraction never touches it (only the tool
// entries are replaced, like cache/), `aixfy clean` removes
// it, and orphaned scratch from moved/deleted projects is
// pruned by age (pruneBuildScratch).
//
// AIXFY_BUILD_SCRATCH=0 disables the redirect;
// AIXFY_BUILD_SCRATCH=1 forces it for any project (desktop
// testing, or a slow network mount).
func (fs *FileService) buildScratchDir() string {
	switch strings.TrimSpace(os.Getenv("AIXFY_BUILD_SCRATCH")) {
	case "0":
		return ""
	case "1":
		// forced below
	default:
		if strings.TrimSpace(os.Getenv("AIXFY_TERMUX_ENV")) != "1" {
			return ""
		}
		cwd := filepath.ToSlash(fs.Cwd)
		if !strings.HasPrefix(cwd, "/storage/emulated/") &&
			!strings.HasPrefix(cwd, "/storage/self/primary/") &&
			!strings.HasPrefix(cwd, "/sdcard/") {
			return ""
		}
		if !strings.HasPrefix(filepath.ToSlash(fs.AIXFYHomeDir), "/data/") {
			return ""
		}
	}
	if fs.AIXFYHomeDir == "" || !filepath.IsAbs(fs.AIXFYHomeDir) {
		return ""
	}
	sum := sha256.Sum256([]byte(filepath.Clean(fs.Cwd)))
	return filepath.Join(fs.AIXFYHomeDir, "build-scratch",
		hex.EncodeToString(sum[:8]), "build")
}

// BuildScratchDir is buildScratchDir for `aixfy clean`: the
// redirected intermediates dir, or "" when not redirected.
func (fs *FileService) BuildScratchDir() string {
	return fs.buildScratchDir()
}

// pruneBuildScratch removes sibling scratch dirs untouched for
// 30+ days (projects moved or deleted from shared storage).
// Best-effort and once per process: a failure only leaves
// scratch behind, never fails a build.
func (fs *FileService) pruneBuildScratch(current string) {
	fs.scratchPruneOnce.Do(func() {
		root := filepath.Dir(filepath.Dir(current))
		entries, err := os.ReadDir(root)
		if err != nil {
			return
		}
		cutoff := time.Now().Add(-30 * 24 * time.Hour)
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			dir := filepath.Join(root, e.Name())
			if dir == filepath.Dir(current) {
				continue
			}
			if fi, err := e.Info(); err == nil && fi.ModTime().Before(cutoff) {
				os.RemoveAll(dir)
			}
		}
	})
}

func (fs *FileService) BuildDir() string {
	if scratch := fs.buildScratchDir(); scratch != "" {
		fs.pruneBuildScratch(scratch)
		return fs.ensureDir(scratch)
	}
	return fs.ensureDir(filepath.Join(fs.DotAIXFYDir(), "build"))
}

func (fs *FileService) BuildClassesDir() string {
	return fs.ensureDir(filepath.Join(fs.BuildDir(), "classes"))
}

func (fs *FileService) BuildRawDir() string {
	return fs.ensureDir(filepath.Join(fs.BuildDir(), "raw"))
}

func (fs *FileService) BuildFilesDir() string {
	return fs.ensureDir(filepath.Join(fs.BuildDir(), "files"))
}

func (fs *FileService) BuildKaptDir() string {
	return fs.ensureDir(filepath.Join(fs.BuildDir(), "kapt"))
}

// BuildGenAidlDir is where the `aidl` tool writes the Java it
// generates from a project's .aidl files (one .java per interface,
// under its package path). Generated files are build intermediates
// only: they are compiled by javac from here and never copied into
// src/, so editing a .aidl file is the only way to change them.
func (fs *FileService) BuildGenAidlDir() string {
	return fs.ensureDir(filepath.Join(fs.BuildDir(), "gen", "aidl"))
}

// BuildGenXtendDir is where the Xtend batch compiler writes the
// Java it generates from a project's .xtend files (one .java per
// class, under its package path, plus a .trace file per class).
// Same deal as BuildGenAidlDir: build intermediates only, compiled
// by javac from here, never copied into src/.
//
// Deliberately NOT redirected to build scratch: XtendBatchCompiler
// requires every source folder and the output folder to share a
// common non-top-level parent (the project folder). With the
// project on Android shared storage and intermediates in internal
// scratch, that contract breaks and every Xtend build fails
// outright (2026-12-16 phone report). The generated Java is a
// handful of small files; the FUSE cost of keeping them
// project-local is negligible next to a failed build.
func (fs *FileService) BuildGenXtendDir() string {
	return fs.ensureDir(filepath.Join(fs.DotAIXFYDir(), "build", "gen", "xtend"))
}

func (fs *FileService) BuildAarsDir() string {
	return fs.ensureDir(filepath.Join(fs.BuildDir(), "extracted-aars"))
}

// TestDir is where `aixfy test` looks for test sources (<cwd>/test).
func (fs *FileService) TestDir() string {
	return filepath.Join(fs.Cwd, "test")
}

// TestClassesDir is where `aixfy test` compiles test sources to.
func (fs *FileService) TestClassesDir() string {
	return fs.ensureDir(filepath.Join(fs.BuildDir(), "test-classes"))
}

// legacyToolSubpath maps a new-layout tool sub-path to the path it
// had in the old lib/ layout, or nil when there is no old
// equivalent. The new layout (2026-11-23) renamed the tool dirs by
// role — platform (was android), runtime (was appinventor),
// compilers/kotlin-compiler (was kotlin-compiler),
// compilers/xtend-compiler (was xtend-compiler),
// optimizers/proguard (was proguard) — and moved d8.jar/r8.jar
// from tools/ to optimizers/r8/. tools/, dependencies/, cache/,
// temp/, libs/ and build-tools/ kept their names; compilers/kotlinc
// (a stock kotlinc distribution dir) never existed in the old
// layout, so it has no translation.
func legacyToolSubpath(subPaths []string) []string {
	if len(subPaths) == 0 {
		return nil
	}
	rest := func(first ...string) []string {
		return append(append([]string{}, first...), subPaths[1:]...)
	}
	switch subPaths[0] {
	case "platform":
		return rest("android")
	case "runtime":
		return rest("appinventor")
	case "compilers":
		if len(subPaths) >= 2 {
			switch subPaths[1] {
			case "kotlin-compiler":
				return append([]string{"kotlin-compiler"}, subPaths[2:]...)
			case "xtend-compiler":
				return append([]string{"xtend-compiler"}, subPaths[2:]...)
			}
			// Anything else under compilers/ — the stock kotlinc
			// distribution (compilers/kotlinc) — was already
			// nested under compilers/ inside lib/, so the name
			// is unchanged; the lib/ loop below finds it.
			return subPaths
		}
		return nil
	case "optimizers":
		if len(subPaths) >= 2 {
			switch subPaths[1] {
			case "proguard":
				return append([]string{"proguard"}, subPaths[2:]...)
			case "r8":
				return append([]string{"tools"}, subPaths[2:]...)
			}
		}
		return nil
	}
	// tools, dependencies, cache, temp, libs, build-tools: same name.
	return subPaths
}

// toolRoot returns the directory that holds the tool dirs: the
// install root itself in the new layout, or its lib/ subdirectory
// in the old layout. exeDir wins over cwd, cwd over the data dir —
// the same priority NewFileService uses for the home dir.
func (fs *FileService) toolRoot() (string, bool) {
	exeDir := ""
	if exePath, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exePath)
	}
	for _, base := range []string{exeDir, fs.Cwd, fs.AIXFYHomeDir} {
		if base == "" {
			continue
		}
		if paths.IsToolTreeDir(base) {
			if fi, err := os.Stat(filepath.Join(base, "lib")); err == nil && fi.IsDir() {
				// Old layout — but only when the new-layout
				// markers are absent: an install mid-migration
				// (or a checkout) may carry both, and the new
				// layout always wins.
				if _, err := os.Stat(filepath.Join(base, "platform")); err != nil {
					if _, err := os.Stat(filepath.Join(base, "tools", "aixfy-processor.jar")); err != nil {
						return filepath.Join(base, "lib"), true
					}
				}
			}
			return base, true
		}
	}
	return "", false
}

// ResolveLibPath resolves a path under the tool tree: the new
// layout first (tool dirs at the install root), the old lib/
// layout as a fallback, so a new binary still builds against an
// unmigrated old install. With no sub-paths it returns the tool
// root itself (install root, or its lib/ in the old layout) —
// that is what installLibRoot and the local-lib-mode check use.
// The name is historical (the tree used to live under lib/);
// the tree it resolves is the tool tree, whatever its shape.
func (fs *FileService) ResolveLibPath(subPaths ...string) (string, bool) {
	if len(subPaths) == 0 {
		return fs.toolRoot()
	}
	exeDir := ""
	if exePath, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exePath)
	}
	// Flatten: callers sometimes pass one slash-joined string
	// ("platform/android-36/android.jar") instead of segments —
	// the layout translation below switches on the first segment,
	// so it must see the segments, not the joined string.
	segments := []string{}
	for _, sp := range subPaths {
		for _, seg := range strings.Split(filepath.ToSlash(sp), "/") {
			if seg != "" {
				segments = append(segments, seg)
			}
		}
	}
	if len(segments) == 0 {
		return fs.toolRoot()
	}
	// Only a directory that actually holds a tool tree can be a
	// root: without this gate a user-data dir under the data dir
	// (cache/, dependencies/) would shadow the project's own tool
	// tree for those same names — e.g. ~/.aixfy/cache winning over
	// <project>/lib/cache.
	roots := []string{}
	for _, base := range []string{exeDir, fs.Cwd, fs.AIXFYHomeDir} {
		if base != "" && paths.IsToolTreeDir(base) {
			roots = append(roots, base)
		}
	}
	stat := func(parts ...string) (string, bool) {
		p := filepath.Join(parts...)
		if _, err := os.Stat(p); err == nil {
			return p, true
		}
		return "", false
	}
	// 1. New layout: tool dirs at the top level of the install root.
	for _, base := range roots {
		if p, ok := stat(append([]string{base}, segments...)...); ok {
			return p, true
		}
	}
	// 2. Old layout fallback: the same dirs with their old names at
	// the top level (legacy non-portable install), or under lib/
	// (portable install or checkout).
	if legacy := legacyToolSubpath(segments); legacy != nil {
		for _, base := range roots {
			if p, ok := stat(append([]string{base}, legacy...)...); ok {
				return p, true
			}
		}
		for _, base := range roots {
			if p, ok := stat(append([]string{base, "lib"}, legacy...)...); ok {
				return p, true
			}
		}
	}
	return "", false
}

// SharedCacheDir returns the shared dependency-cache directory:
// cache/ next to the binary (portable install) or <home>/cache.
// The fingerprint cache, jar-scan cache and classpath caches
// live there, shared by every project on the install.
func (fs *FileService) SharedCacheDir() string {
	if p, ok := fs.ResolveLibPath("cache"); ok {
		return p
	}
	return filepath.Join(fs.AIXFYHomeDir, "cache")
}

func (fs *FileService) LibsDir() string {
	if localPath, ok := fs.ResolveLibPath("libs"); ok {
		return localPath
	}
	return filepath.Join(fs.AIXFYHomeDir, "libs")
}

func (fs *FileService) ConfigFile() string {
	// --yml wins over the default search entirely: the caller asked
	// for exactly this file, so no other candidate is considered.
	if fs.configFileOverride != "" {
		return fs.configFileOverride
	}
	candidates := []string{
		"aixfy.yml",
		"aixfy.yaml",
		"AIXFY.yml",
		"AIXFY.yaml",
	}

	var found string
	// On a case-insensitive filesystem (Windows, macOS) os.Stat
	// answers for ANY case variant — stat("aixfy.yml") succeeds
	// when only "AIXFY.yml" exists on disk — so a stat loop would
	// return the wrong on-disk name and report two config files
	// when there is only one. Match against the real directory
	// listing instead: the returned path is the name that actually
	// exists, and two case variants of one file count as one.
	// An exact-name match wins first, so on a case-sensitive
	// filesystem the candidate order is preserved (aixfy.yml
	// beats AIXFY.yml); a case-fold match only fills in when no
	// exact file exists.
	if entries, err := os.ReadDir(fs.Cwd); err == nil {
		exact := map[string]bool{}
		folded := map[string]string{}
		for _, e := range entries {
			exact[e.Name()] = true
			if _, ok := folded[strings.ToLower(e.Name())]; !ok {
				folded[strings.ToLower(e.Name())] = e.Name()
			}
		}
		for _, c := range candidates {
			real := ""
			if exact[c] {
				real = c
			} else if name, ok := folded[strings.ToLower(c)]; ok {
				real = name
			} else {
				continue
			}
			path := filepath.Join(fs.Cwd, real)
			if found == "" {
				found = path
			} else if found != path && !fs.configWarnedOnce {
				// Several config files exist: the first wins
				// silently, which is surprising — say so once.
				fs.configWarnedOnce = true
				fs.Warn(fmt.Sprintf("Multiple config files found (%s and %s) — using %s.", found, path, found))
			}
		}
		if found != "" {
			return found
		}
		return filepath.Join(fs.Cwd, "aixfy.yml")
	}
	for _, c := range candidates {
		path := filepath.Join(fs.Cwd, c)
		if _, err := os.Stat(path); err == nil {
			if found == "" {
				found = path
			} else if !fs.configWarnedOnce {
				// Several config files exist: the first wins
				// silently, which is surprising — say so once.
				fs.configWarnedOnce = true
				fs.Warn(fmt.Sprintf("Multiple config files found (%s and %s) — using %s.", found, path, found))
			}
		}
	}
	if found != "" {
		return found
	}
	return filepath.Join(fs.Cwd, "aixfy.yml")
}

func (fs *FileService) JavacArgsFile() string {
	return filepath.Join(fs.BuildFilesDir(), "javac.args")
}

func (fs *FileService) KotlincArgsFile() string {
	return filepath.Join(fs.BuildFilesDir(), "kotlinc.args")
}

func (fs *FileService) JavaHomeDir() (string, error) {
	return fs.javaHomeDirWithOverride(fs.javaHomeOverride)
}

// javaHomeDirWithOverride is JavaHomeDir with the project JDK
// override passed as a parameter instead of read from the shared
// field: SystemJavaExe needs the no-override behaviour, and reading
// the field through a temporary mutation (clear + defer-restore)
// was a data race — a concurrent JavaExe call could see the cleared
// override, and interleaved restores could even lose the override
// permanently.
func (fs *FileService) javaHomeDirWithOverride(override string) (string, error) {
	// Android: no system JDK exists, so the bundled OpenJDK is
	// the JDK — JavaHomeDir must succeed when it is present, or
	// `aixfy sync`/`build` fail up front on a missing JDK that
	// was never missing (they call JavaHomeDir to validate
	// java_home/JAVA_HOME). The check is existence of the JDK
	// tree plus its libjvm.so, not bin/javac: the JDK is never
	// executed directly on a phone (the jvm-runner dlopens
	// libjvm.so), and bin/javac is only a launcher the runner
	// replaces with com.sun.tools.javac.Main.
	//
	// This branch runs BEFORE the java_home override check below:
	// a project `java_home` cannot point at a runnable JDK on a
	// phone — JavaExe()/JavacExe() ignore it entirely (the runner
	// is the only path) — so validating it here would fail every
	// sync/build of a project that sets java_home for its desktop
	// builds. On Android the bundled JDK is the JDK, full stop:
	// there is no fallthrough to JAVA_HOME/PATH probing below,
	// which could only produce a misleading "java binary not
	// found in PATH" on a phone where PATH java can never exist.
	if runtime.GOOS == "android" {
		if jdk := fs.BundledJDKHome(); jdk != "" {
			if _, err := os.Stat(filepath.Join(jdk, "lib", "server", "libjvm.so")); err == nil {
				return jdk, nil
			}
			return "", fmt.Errorf("bundled OpenJDK at %q has no lib/server/libjvm.so — the app bundle is only partly extracted; wait for setup to finish and try again (if it keeps failing, free some storage and reopen the app so setup re-extracts it)", jdk)
		}
		if v := strings.TrimSpace(os.Getenv("AIXFY_JDK_HOME")); v != "" {
			return "", fmt.Errorf("AIXFY_JDK_HOME %q is not a directory — the app bundle's OpenJDK is missing; wait for setup to finish and try again", v)
		}
		return "", fmt.Errorf("no bundled OpenJDK found — the app setup has not finished extracting the CLI bundle yet (or extraction failed); wait for setup to finish and try again; if it keeps failing, free some storage and reopen the app")
	}

	// A project-level `java_home` wins over everything: it pins the JDK
	// that compiles this project.
	if override != "" {
		home := ExpandHome(override)
		if !filepath.IsAbs(home) {
			home = filepath.Join(fs.Cwd, home)
		}
		home = filepath.Clean(home)
		if fi, err := os.Stat(home); err != nil || !fi.IsDir() {
			return "", fmt.Errorf("java_home %q is not a directory", override)
		}
		javaExe := filepath.Join(home, "bin", "java")
		if runtime.GOOS == "windows" {
			javaExe += ".exe"
		}
		if _, err := os.Stat(javaExe); err != nil {
			return "", fmt.Errorf("java_home %q has no bin/java — not a JDK", override)
		}
		if err := checkJavac(home); err != nil {
			return "", fmt.Errorf("java_home %q: %v", override, err)
		}
		return home, nil
	}

	// JAVA_HOME is validated the same way as java_home: a stale path, a
	// JRE, or a typo used to fail late as a bare exec error. An invalid
	// JAVA_HOME now errors here, so JavaExe()/JavacExe() fall back to
	// the JDK on PATH instead.
	javaHome := ExpandHome(os.Getenv("JAVA_HOME"))
	if javaHome != "" {
		if fi, err := os.Stat(javaHome); err != nil || !fi.IsDir() {
			return "", fmt.Errorf("JAVA_HOME %q is not a directory", javaHome)
		}
		javaExe := filepath.Join(javaHome, "bin", "java")
		if runtime.GOOS == "windows" {
			javaExe += ".exe"
		}
		if _, err := os.Stat(javaExe); err != nil {
			return "", fmt.Errorf("JAVA_HOME %q has no bin/java — not a JDK", javaHome)
		}
		if err := checkJavac(javaHome); err != nil {
			return "", fmt.Errorf("JAVA_HOME %q: %v", javaHome, err)
		}
		return javaHome, nil
	}

	return fs.jdkHomeFromPATH()
}

// JavaHomeErrorText renders a JavaHomeDir failure the way the user
// can act on it. On Android java_home is ignored entirely (the
// bundled JDK is the JDK), so a failure there is never about
// aixfy.yml -- return the error as-is instead of blaming the
// config. On desktop the failure is about the configured
// java_home, so keep the prefix.
func (fs *FileService) JavaHomeErrorText(err error) string {
	if runtime.GOOS == "android" {
		return err.Error()
	}
	return "Invalid java_home in aixfy.yml: " + err.Error()
}

// jdkHomeFromPATH resolves the JDK from the `java` on PATH: the JDK
// home is the parent of the parent of the resolved java binary, and
// it must carry bin/javac (a JRE on PATH is not a JDK).
func (fs *FileService) jdkHomeFromPATH() (string, error) {
	exe, err := exec.LookPath("java")
	if err != nil {
		return "", fmt.Errorf("java binary not found in PATH: %v", err)
	}

	// Resolve symlinks
	realExe, err := filepath.EvalSymlinks(exe)
	if err == nil {
		exe = realExe
	}

	absExe, err := filepath.Abs(exe)
	if err == nil {
		exe = absExe
	}

	// exe is usually jdk/bin/java, parent of parent is JDK home
	home := filepath.Dir(filepath.Dir(exe))
	if err := checkJavac(home); err != nil {
		return "", fmt.Errorf("java on PATH (%s) is not a JDK: %v", exe, err)
	}
	return home, nil
}

// JavaHomeDirWithPATHFallback resolves the JDK the way JavaHomeDir
// does, except an invalid JAVA_HOME falls back to the JDK on PATH
// instead of erroring: a JAVA_HOME that points at a JRE (bin/java
// but no bin/javac), a stale path, or a typo is not a JDK, but for
// editor files (create's workspace.json) there is no build at
// stake, and the PATH JDK is exactly what the JAVA_HOME-unset case
// already resolves to. The fallback never applies to an explicit
// project java_home: a pin must stay loud (build.go and doctor
// fail on it), so a bad pin still errors here. On Android there
// is no PATH JDK by design (the bundled JDK is the JDK), so the
// fallback never runs there either.
//
// When no JDK is found anywhere, the error names both causes —
// what JAVA_HOME pointed at and what was missing, and what the
// PATH lookup found — instead of the bare "no JDK found" the
// workspace writer used to report on its own.
func (fs *FileService) JavaHomeDirWithPATHFallback() (string, error) {
	home, err := fs.JavaHomeDir()
	if err == nil {
		return home, nil
	}
	// A project java_home is a pin, not a hint: never silently
	// resolve it to a different JDK.
	if strings.TrimSpace(fs.javaHomeOverride) != "" {
		return "", err
	}
	// Android: the bundled JDK is the JDK, full stop — there is
	// no PATH fallback to try.
	if runtime.GOOS == "android" {
		return "", err
	}
	// JAVA_HOME unset: JavaHomeDir already did the PATH lookup,
	// so there is nothing left to fall back to — the error
	// already names the PATH cause.
	if strings.TrimSpace(os.Getenv("JAVA_HOME")) == "" {
		return "", err
	}
	pathHome, pathErr := fs.jdkHomeFromPATH()
	if pathErr == nil {
		return pathHome, nil
	}
	return "", fmt.Errorf("%v; no JDK on PATH either (%v)", err, pathErr)
}

// checkJavac reports whether dir looks like a JDK (bin/javac present),
// not just a JRE (bin/java only).
func checkJavac(home string) error {
	javac := filepath.Join(home, "bin", "javac")
	if runtime.GOOS == "windows" {
		javac += ".exe"
	}
	if _, err := os.Stat(javac); err != nil {
		return fmt.Errorf("has no bin/javac — a JRE, not a JDK")
	}
	return nil
}

func (fs *FileService) JavaExe() string {
	// Android: there is no JDK on disk and no `java` binary the
	// app may exec — Java runs through the bundled OpenJDK via
	// the native jvm-runner (aixfy-jvm-runner/). The runner takes
	// argv shaped like the `java` launcher, so every caller keeps
	// passing `java` argv unchanged. A project `java_home` cannot
	// point at a runnable JDK on a phone, so it is ignored here
	// (the runner is the only path); the same applies to
	// JAVA_HOME. Desktop behaviour is untouched.
	if runtime.GOOS == "android" {
		// R2-J2: the bundled runner is executed on every JVM
		// spawn, so it is hash-checked against the signed tools
		// manifest first — a tampered runner must never run.
		// JavaExe cannot return an error, so a hard verification
		// failure warns (naming the tamper) and yields "" — every
		// caller then fails its spawn loudly instead of running
		// the tampered binary.
		if err := fs.VerifyJvmRunner(); err != nil {
			fs.Warn(fmt.Sprintf("jar security: refusing to run a tampered JVM runner: %v", err))
			return ""
		}
		return fs.jvmRunnerExe()
	}
	return fs.javaExeWithOverride(fs.javaHomeOverride)
}

// VerifyJvmRunner hash-checks the bundled tools/aixfy-jvm-runner
// against the signed tools manifest (pkg/jarsecurity.VerifyJar).
// Same policy as the jars: a hash mismatch or a bad manifest
// signature is a hard error; the no-manifest cases (no manifest
// file, unsigned manifest, runner not listed) only warn once per
// process and proceed — a developer checkout or legacy install has
// no signed manifest yet. Two cases are unverifiable by design
// and return nil: an explicit AIXFY_JVM_RUNNER override (the
// Flutter app points it at the runner in nativeLibraryDir, outside
// the tool tree — the app's own APK install is the trust root
// there), and no bundled runner at all (the bare name on PATH).
func (fs *FileService) VerifyJvmRunner() error {
	if v := strings.TrimSpace(os.Getenv("AIXFY_JVM_RUNNER")); v != "" {
		return nil
	}
	runner, ok := fs.ResolveLibPath("tools", "aixfy-jvm-runner")
	if !ok {
		return nil
	}
	root, ok := fs.ResolveLibPath()
	if !ok {
		fs.warnJvmRunnerOnce("jar security: cannot resolve the install root — skipping manifest verification for the JVM runner")
		return nil
	}
	err := jarsecurity.VerifyJar(root, runner)
	if err == nil {
		return nil
	}
	if errors.Is(err, jarsecurity.ErrNoManifest) || errors.Is(err, jarsecurity.ErrNoManifestSignature) || errors.Is(err, jarsecurity.ErrNoManifestEntry) {
		fs.warnJvmRunnerOnce(fmt.Sprintf("jar security: %v — proceeding without full manifest verification for %s", err, runner))
		return nil
	}
	return err
}

// warnJvmRunnerOnce logs a JVM-runner verification warning at most
// once per process (see jvmRunnerWarned).
func (fs *FileService) warnJvmRunnerOnce(msg string) {
	jvmRunnerWarnMu.Lock()
	defer jvmRunnerWarnMu.Unlock()
	if jvmRunnerWarned {
		return
	}
	jvmRunnerWarned = true
	fs.Warn(msg)
}

// jvmRunnerExe resolves the JVM bridge executable on Android:
// AIXFY_JVM_RUNNER (the Flutter app sets it to the runner in
// nativeLibraryDir, the only place Android 10+ lets an app exec
// from), else tools/aixfy-jvm-runner under the tool tree
// (Termux-style installs, where exec from the home dir works),
// else the bare name on PATH.
func (fs *FileService) jvmRunnerExe() string {
	if v := strings.TrimSpace(os.Getenv("AIXFY_JVM_RUNNER")); v != "" {
		return ExpandHome(v)
	}
	if p, ok := fs.ResolveLibPath("tools", "aixfy-jvm-runner"); ok {
		return p
	}
	return "aixfy-jvm-runner"
}

// BundledJDKHome returns the bundled OpenJDK's home directory on
// Android (the Termux OpenJDK 17 the bundle ships under jdk/),
// or "" when no bundled JDK is present. AIXFY_JDK_HOME overrides
// the location. Desktop always returns "" — there the JDK comes
// from java_home / JAVA_HOME / PATH, never from a bundle.
func (fs *FileService) BundledJDKHome() string {
	if runtime.GOOS != "android" {
		return ""
	}
	if v := strings.TrimSpace(os.Getenv("AIXFY_JDK_HOME")); v != "" {
		if fi, err := os.Stat(ExpandHome(v)); err == nil && fi.IsDir() {
			return ExpandHome(v)
		}
		return ""
	}
	if p, ok := fs.ResolveLibPath("jdk"); ok {
		return p
	}
	if fi, err := os.Stat(filepath.Join(fs.AIXFYHomeDir, "jdk")); err == nil && fi.IsDir() {
		return filepath.Join(fs.AIXFYHomeDir, "jdk")
	}
	return ""
}

// javaExeWithOverride is JavaExe with the project JDK override
// passed as a parameter (see javaHomeDirWithOverride): the override
// must never be mutated on the shared struct to get the
// no-override behaviour.
func (fs *FileService) javaExeWithOverride(override string) string {
	// An explicitly configured JDK (java_home or JAVA_HOME) that is
	// invalid must fail loudly at exec time, not silently fall back
	// to whatever `java` happens to be on PATH: doctor/ide already
	// hard-fail on the same configuration, and a silent fallback
	// builds with the wrong JDK.
	if override != "" {
		home := ExpandHome(override)
		if !filepath.IsAbs(home) {
			home = filepath.Join(fs.Cwd, home)
		}
		exe := filepath.Join(filepath.Clean(home), "bin", "java")
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		return exe
	}
	if javaHome := ExpandHome(os.Getenv("JAVA_HOME")); javaHome != "" {
		exe := filepath.Join(javaHome, "bin", "java")
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		return exe
	}
	jh, err := fs.javaHomeDirWithOverride(override)
	if err == nil && jh != "" {
		exe := filepath.Join(jh, "bin", "java")
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		return exe
	}
	return "java"
}

// SystemJavaExe is the JDK's java ignoring any project-level java_home.
// Dependency tooling (the Gradle launcher and its daemon) always uses
// this: the daemon needs JDK 17+, and resolving dependencies does not
// depend on which JDK compiles the extension.
func (fs *FileService) SystemJavaExe() string {
	// Android: the system JDK is the bundled one, reached through
	// the runner like every other `java` invocation.
	if runtime.GOOS == "android" {
		return fs.jvmRunnerExe()
	}
	return fs.javaExeWithOverride("")
}

func (fs *FileService) JavacExe() string {
	// Android: javac is the same jvm-runner binary — the runner
	// translates the call into com.sun.tools.javac.Main (see
	// pkg/utils/process_runner_android.go, which marks the call
	// with --javac). Desktop behaviour is untouched.
	if runtime.GOOS == "android" {
		return fs.jvmRunnerExe()
	}
	// Same rule as JavaExe: an explicitly configured JDK never
	// silently falls back to PATH.
	if fs.javaHomeOverride != "" {
		home := ExpandHome(fs.javaHomeOverride)
		if !filepath.IsAbs(home) {
			home = filepath.Join(fs.Cwd, home)
		}
		exe := filepath.Join(filepath.Clean(home), "bin", "javac")
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		return exe
	}
	if javaHome := ExpandHome(os.Getenv("JAVA_HOME")); javaHome != "" {
		exe := filepath.Join(javaHome, "bin", "javac")
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		return exe
	}
	jh, err := fs.JavaHomeDir()
	if err == nil && jh != "" {
		exe := filepath.Join(jh, "bin", "javac")
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		return exe
	}
	return "javac"
}

// AnnotationsJarEnv returns "AIXFY_ANNOTATIONS_JAR=<resolved path>"
// for the annotation processor's helper classloader (see
// AixfyHelper.kt), or "" when annotations.jar cannot be resolved.
// Best effort: the processor falls back to
// $AIXFY_HOME/runtime/annotations.jar when the variable is
// unset, so a failure here only keeps the old behaviour — it never
// breaks a build.
func (fs *FileService) AnnotationsJarEnv() string {
	if path, err := fs.ResolveFilePath("runtime", "annotations.jar"); err == nil {
		return "AIXFY_ANNOTATIONS_JAR=" + path
	}
	return ""
}

// AppendAnnotationsJarEnv appends AnnotationsJarEnv to env when it
// resolved to a path.
func AppendAnnotationsJarEnv(env []string, fs *FileService) []string {
	if v := fs.AnnotationsJarEnv(); v != "" {
		return append(env, v)
	}
	return env
}

func (fs *FileService) ResolveFilePath(subPaths ...string) (string, error) {
	// ResolveLibPath already tries the install root, the cwd and
	// the data dir, new layout first and the old lib/ layout as a
	// fallback — there is no further place to look.
	if path, ok := fs.ResolveLibPath(subPaths...); ok {
		return path, nil
	}
	return "", fmt.Errorf("unable to resolve path: %s", filepath.Join(subPaths...))
}
