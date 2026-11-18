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
			if exeDir != "" {
				homeDir = exeDir
			} else {
				homeDir = cwd
			}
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

	// Create home dir if it doesn't exist
	if err := os.MkdirAll(homeDir, 0755); err != nil {
		return nil, fmt.Errorf("could not create AIXFY data directory at %s: %v", homeDir, err)
	}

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

func (fs *FileService) BuildDir() string {
	p := filepath.Join(fs.DotAIXFYDir(), "build")
	os.MkdirAll(p, 0755)
	return p
}

func (fs *FileService) BuildClassesDir() string {
	p := filepath.Join(fs.BuildDir(), "classes")
	os.MkdirAll(p, 0755)
	return p
}

func (fs *FileService) BuildRawDir() string {
	p := filepath.Join(fs.BuildDir(), "raw")
	os.MkdirAll(p, 0755)
	return p
}

func (fs *FileService) BuildFilesDir() string {
	p := filepath.Join(fs.BuildDir(), "files")
	os.MkdirAll(p, 0755)
	return p
}

func (fs *FileService) BuildKaptDir() string {
	p := filepath.Join(fs.BuildDir(), "kapt")
	os.MkdirAll(p, 0755)
	return p
}

func (fs *FileService) BuildAarsDir() string {
	p := filepath.Join(fs.BuildDir(), "extracted-aars")
	os.MkdirAll(p, 0755)
	return p
}

// TestDir is where `aixfy test` looks for test sources (<cwd>/test).
func (fs *FileService) TestDir() string {
	return filepath.Join(fs.Cwd, "test")
}

// TestClassesDir is where `aixfy test` compiles test sources to.
func (fs *FileService) TestClassesDir() string {
	p := filepath.Join(fs.BuildDir(), "test-classes")
	os.MkdirAll(p, 0755)
	return p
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
	candidates := []string{
		"aixfy.yml",
		"aixfy.yaml",
		"AIXFY.yml",
		"AIXFY.yaml",
	}

	for _, c := range candidates {
		path := filepath.Join(fs.Cwd, c)
		if _, err := os.Stat(path); err == nil {
			return path
		}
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
	// A project-level `java_home` wins over everything: it pins the JDK
	// that compiles this project.
	if fs.javaHomeOverride != "" {
		home := ExpandHome(fs.javaHomeOverride)
		if !filepath.IsAbs(home) {
			home = filepath.Join(fs.Cwd, home)
		}
		home = filepath.Clean(home)
		if fi, err := os.Stat(home); err != nil || !fi.IsDir() {
			return "", fmt.Errorf("java_home %q is not a directory", fs.javaHomeOverride)
		}
		javaExe := filepath.Join(home, "bin", "java")
		if runtime.GOOS == "windows" {
			javaExe += ".exe"
		}
		if _, err := os.Stat(javaExe); err != nil {
			return "", fmt.Errorf("java_home %q has no bin/java — not a JDK", fs.javaHomeOverride)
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
	return filepath.Dir(filepath.Dir(exe)), nil
}

func (fs *FileService) JavaExe() string {
	jh, err := fs.JavaHomeDir()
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
	saved := fs.javaHomeOverride
	fs.javaHomeOverride = ""
	defer func() { fs.javaHomeOverride = saved }()
	return fs.JavaExe()
}

func (fs *FileService) JavacExe() string {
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
