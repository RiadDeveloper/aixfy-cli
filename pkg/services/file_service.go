package services

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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
	var homeDir string
	var exeDir string
	exePath, errExe := os.Executable()
	if errExe == nil {
		exeDir = filepath.Dir(exePath)
	}

	// First, check if a local "lib" folder exists next to the executable or in cwd.
	// If it does, we are in portable mode and prioritize the local installation directory.
	isPortable := false
	if exeDir != "" {
		if fi, err := os.Stat(filepath.Join(exeDir, "lib")); err == nil && fi.IsDir() {
			homeDir = exeDir
			isPortable = true
		}
	}
	if !isPortable {
		if fi, err := os.Stat(filepath.Join(cwd, "lib")); err == nil && fi.IsDir() {
			// lib/ was found in the cwd, so the cwd IS the home
			// dir — not the executable dir, which may live
			// elsewhere entirely.
			homeDir = cwd
			isPortable = true
		}
	}

	if !isPortable {
		if val := os.Getenv("AIXFY_HOME"); val != "" {
			homeDir = ExpandHome(val)
		} else if val := os.Getenv("AIXFY_DATA_DIR"); val != "" {
			lgr.Warn("AIXFY_DATA_DIR env var is deprecated. Use AIXFY_HOME instead.")
			homeDir = ExpandHome(val)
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

func (fs *FileService) BuildDir() string {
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
func (fs *FileService) BuildGenXtendDir() string {
	return fs.ensureDir(filepath.Join(fs.BuildDir(), "gen", "xtend"))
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

func (fs *FileService) ResolveLibPath(subPaths ...string) (string, bool) {
	// 1. Check next to executable
	exePath, err := os.Executable()
	if err == nil {
		exeDir := filepath.Dir(exePath)
		path := filepath.Join(append([]string{exeDir, "lib"}, subPaths...)...)
		if _, err := os.Stat(path); err == nil {
			return path, true
		}
	}

	// 2. Check in current working directory
	path := filepath.Join(append([]string{fs.Cwd, "lib"}, subPaths...)...)
	if _, err := os.Stat(path); err == nil {
		return path, true
	}

	return "", false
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
	return fs.javaExeWithOverride(fs.javaHomeOverride)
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
	return fs.javaExeWithOverride("")
}

func (fs *FileService) JavacExe() string {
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
// $AIXFY_HOME/lib/appinventor/annotations.jar when the variable is
// unset, so a failure here only keeps the old behaviour — it never
// breaks a build.
func (fs *FileService) AnnotationsJarEnv() string {
	if path, err := fs.ResolveFilePath("appinventor", "annotations.jar"); err == nil {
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
	// First check in portable lib directory
	if path, ok := fs.ResolveLibPath(subPaths...); ok {
		return path, nil
	}
	// Fallback to home directory
	homePath := filepath.Join(append([]string{fs.AIXFYHomeDir}, subPaths...)...)
	if _, err := os.Stat(homePath); err == nil {
		return homePath, nil
	}
	return "", fmt.Errorf("unable to resolve path: %s", filepath.Join(subPaths...))
}
