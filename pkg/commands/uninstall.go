package commands

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"aixfy/pkg/paths"
	"aixfy/pkg/services"
)

// uninstallOsExecutable is os.Executable behind a variable so tests
// can point the command at a fake install tree.
var uninstallOsExecutable = os.Executable

// uninstallTarget is one thing `aixfy uninstall` removes: a
// directory (the install root, the data dir, the Gradle cache) or
// the PATH entry (not a file — handled by the platform code).
type uninstallTarget struct {
	path string // "" for the PATH entry
	what string // "install root", "data dir", "Gradle cache", "PATH entry"
}

// UninstallCommand removes the whole Aixfy installation: the tool
// tree + binary, the per-user data dir, the Gradle module cache,
// and the install dir's PATH entry. It never touches extension
// projects — their sources, .AIXFY/ and out/ stay exactly where
// they are; only the tool itself goes.
type UninstallCommand struct {
	fs    *services.FileService
	lgr   *services.Logger
	stdin io.Reader
}

func NewUninstallCommand(fs *services.FileService, lgr *services.Logger) *UninstallCommand {
	return &UninstallCommand{fs: fs, lgr: lgr, stdin: os.Stdin}
}

func (u *UninstallCommand) Run(force, dryRun bool) int {
	if runtime.GOOS == "android" {
		u.lgr.Err("`aixfy uninstall` is not available on Android: the CLI lives inside the app (APK) and cannot remove itself. Uninstall the Aixfy app from Android settings instead.")
		return 1
	}

	exePath, err := uninstallOsExecutable()
	if err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to determine running executable: %v", err))
		return 1
	}

	targets, installRoot, err := u.collectTargets(exePath)
	if err != nil {
		u.lgr.Err(err.Error())
		return 1
	}
	if len(targets) == 0 {
		u.lgr.Info("Nothing to uninstall: no Aixfy install, data dir or Gradle cache was found.")
		return 0
	}

	u.lgr.Info("This will remove:")
	for _, t := range targets {
		if t.path == "" {
			u.lgr.Info(fmt.Sprintf("  - %s (%s)", t.what, installRoot))
		} else {
			u.lgr.Info(fmt.Sprintf("  - %s: %s", t.what, t.path))
		}
	}
	u.lgr.Info("Your extension projects are not touched — only the tool itself is removed.")
	if dryRun {
		u.lgr.Info("Dry run: nothing was removed.")
		return 0
	}

	if !force {
		if !u.confirm() {
			u.lgr.Info("Uninstall cancelled — nothing was removed.")
			return 1
		}
	}

	// Data dir and Gradle cache first: the install root holds the
	// running binary, which Windows cannot delete while it runs,
	// so the tree goes last (and on Windows the binary itself is
	// deleted by a detached helper after this process exits).
	removed, failed := []string{}, []string{}
	removeDir := func(t uninstallTarget) {
		if err := os.RemoveAll(t.path); err != nil {
			failed = append(failed, fmt.Sprintf("%s (%s): %v", t.what, t.path, err))
			return
		}
		removed = append(removed, fmt.Sprintf("%s (%s)", t.what, t.path))
	}
	for _, t := range targets {
		if t.what == "install root" || t.path == "" {
			continue
		}
		// The Gradle cache first: a running Gradle daemon holds
		// its lock files (fileContent.lock, ...), and on Windows a
		// locked file cannot be deleted at all — without stopping
		// the daemons the cache always survives the uninstall with
		// leftovers. Stopping them is best effort (see
		// stopGradleDaemons); the removal is attempted either way.
		if t.what == "Gradle cache" {
			u.stopGradleDaemons(t.path)
		}
		removeDir(t)
	}

	if err := removeInstallDirFromPath(installRoot); err != nil {
		failed = append(failed, fmt.Sprintf("PATH entry: %v", err))
	} else {
		removed = append(removed, "PATH entry")
	}

	// The install root: everything except the running binary goes
	// now; the binary itself is removed with the tree on Unix,
	// and by the deferred helper on Windows.
	if err := removeInstallRoot(installRoot, exePath); err != nil {
		failed = append(failed, fmt.Sprintf("install root (%s): %v", installRoot, err))
	} else {
		removed = append(removed, fmt.Sprintf("install root (%s)", installRoot))
	}

	// A system-wide install keeps its binary outside the tree
	// (e.g. /usr/local/bin): try to remove it too. On Windows the
	// running binary is locked — the deferred helper scheduled by
	// removeInstallRootWindows deletes it after this process
	// exits, so no direct attempt is made there.
	if exeDir := filepath.Dir(exePath); exeDir != installRoot && runtime.GOOS != "windows" {
		if err := os.Remove(exePath); err != nil {
			failed = append(failed, fmt.Sprintf("binary (%s): %v — delete it by hand", exePath, err))
		} else {
			removed = append(removed, fmt.Sprintf("binary (%s)", exePath))
		}
	}

	for _, r := range removed {
		u.lgr.Info("Removed " + r + ".")
	}
	if len(failed) > 0 {
		for _, f := range failed {
			u.lgr.Warn("Could not remove " + f + ".")
		}
		u.lgr.Err("Uninstall finished with leftovers (listed above) — delete those by hand.")
		return 1
	}
	u.lgr.Info("Aixfy is fully uninstalled.")
	return 0
}

// confirm asks for an explicit "yes" on stdin. Anything else —
// including EOF, so a non-interactive run aborts instead of
// hanging — cancels the uninstall.
func (u *UninstallCommand) confirm() bool {
	fmt.Print("Type yes to remove all of this: ")
	reader := bufio.NewReader(u.stdin)
	input, err := reader.ReadString('\n')
	if err != nil && input == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(input), "yes")
}

// gradleStopScript is the stock Gradle CLI the launcher extracted
// into the Gradle user home (gradle-9.9.3/bin/gradle, .bat on
// Windows). The launcher jar itself cannot stop daemons — it only
// knows build tasks and rejects --stop as an unknown flag — so the
// extracted distribution is what --stop runs through.
func gradleStopScript(gradleHome string) string {
	name := "gradle"
	if runtime.GOOS == "windows" {
		name = "gradle.bat"
	}
	return filepath.Join(gradleHome, "gradle-9.9.3", "bin", name)
}

// stopGradleDaemons stops the Gradle daemons of this install's
// Gradle user home, so their lock files are released before the
// cache dir is deleted. Best effort, by design: no distribution
// (Gradle never ran, so no daemon can exist), no java, a failed
// --stop, or a timeout only warns — the removal is attempted
// anyway, and a still-locked file reports as a leftover exactly
// as before. --stop is synchronous: it returns only after the
// daemons are gone, so no wait-and-retry is needed after it.
func (u *UninstallCommand) stopGradleDaemons(gradleHome string) {
	script := gradleStopScript(gradleHome)
	if _, err := os.Stat(script); err != nil {
		return
	}
	env := os.Environ()
	if javaExe := u.fs.SystemJavaExe(); javaExe != "" {
		// The gradle script finds java via JAVA_HOME or PATH;
		// point it at the system JDK the CLI itself resolved so
		// --stop works even when no java is on PATH.
		if home := filepath.Dir(filepath.Dir(javaExe)); home != "" && home != "." {
			env = append(env, "JAVA_HOME="+home)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, script, "--gradle-user-home", gradleHome, "--stop")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		u.lgr.Warn(fmt.Sprintf("Could not stop the Gradle daemons (%v) — the Gradle cache may survive as leftovers: %s", err, strings.TrimSpace(string(out))))
	}
}

// collectTargets finds everything the uninstall removes. The
// install root is the directory of the running binary when it
// holds a tool tree — never the working directory: a source
// checkout mirrors the installed tree exactly, and uninstalling
// from inside one must not delete the repo. A system-wide install
// (binary outside the tree) falls back to the data dir when it
// holds the tree. A directory carrying go.mod is a source
// checkout, never an install, and is refused outright.
func (u *UninstallCommand) collectTargets(exePath string) ([]uninstallTarget, string, error) {
	exeDir := filepath.Dir(exePath)
	installRoot := ""
	if paths.IsToolTreeDir(exeDir) {
		installRoot = exeDir
	} else if u.fs.AIXFYHomeDir != "" && paths.IsToolTreeDir(u.fs.AIXFYHomeDir) {
		installRoot = u.fs.AIXFYHomeDir
	} else {
		return nil, "", fmt.Errorf("no Aixfy install found: the running binary (%s) is not inside an install, and neither is the data dir (%s)", exePath, u.fs.AIXFYHomeDir)
	}
	if _, err := os.Stat(filepath.Join(installRoot, "go.mod")); err == nil {
		return nil, "", fmt.Errorf("refusing to uninstall %s: it carries go.mod, so it is a source checkout, not an install", installRoot)
	}
	if !isSafeToRemove(installRoot) {
		return nil, "", fmt.Errorf("refusing to uninstall %s: the path is not safe to remove", installRoot)
	}

	targets := []uninstallTarget{{path: installRoot, what: "install root"}}

	// The per-user data dir (jar-security keys, caches, dependency
	// store): removed too, unless it IS the install root or unsafe
	// to delete. In portable mode fs.AIXFYHomeDir IS the install
	// root, so it cannot name the data dir — a separate one may
	// still exist from a non-portable install (or AIXFY_HOME), so
	// the environment and the default location are checked too
	// (see uninstallDataDirs).
	for _, candidate := range uninstallDataDirs(u.fs.AIXFYHomeDir) {
		if candidate == installRoot || !isSafeToRemove(candidate) {
			continue
		}
		if _, err := os.Stat(candidate); err == nil {
			targets = append(targets, uninstallTarget{path: candidate, what: "data dir"})
		}
	}

	// The Gradle module cache the installer creates next to home.
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if gradleHome := filepath.Join(home, ".aixfy-gradle"); isSafeToRemove(gradleHome) {
			if _, err := os.Stat(gradleHome); err == nil {
				targets = append(targets, uninstallTarget{path: gradleHome, what: "Gradle cache"})
			}
		}
	}

	// A leftover installer stage dir (<install root>.tmp) from an
	// interrupted install.
	if stageDir := installRoot + ".tmp"; isSafeToRemove(stageDir) {
		if _, err := os.Stat(stageDir); err == nil {
			targets = append(targets, uninstallTarget{path: stageDir, what: "leftover install stage dir"})
		}
	}

	// The PATH entry is listed last: it is removed by the
	// platform code, not by deleting a file.
	targets = append(targets, uninstallTarget{path: "", what: "PATH entry"})
	return targets, installRoot, nil
}

// uninstallDataDirs lists every directory that may hold the
// per-user Aixfy data: the resolved home dir, AIXFY_HOME when set,
// and the default per-user data dir. Duplicates are dropped, so a
// non-portable install (all three the same dir) yields one entry.
func uninstallDataDirs(homeDir string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(dir string) {
		if dir == "" {
			return
		}
		dir = filepath.Clean(dir)
		if !seen[dir] {
			seen[dir] = true
			out = append(out, dir)
		}
	}
	add(homeDir)
	add(paths.ExpandHome(os.Getenv("AIXFY_HOME")))
	add(paths.DefaultAixfyHomeDir())
	return out
}

// isSafeToRemove refuses the paths that must never be deleted:
// empty, relative, the filesystem root, or the user's home
// directory itself.
func isSafeToRemove(dir string) bool {
	if dir == "" || !filepath.IsAbs(dir) {
		return false
	}
	if dir == string(filepath.Separator) {
		return false
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if filepath.Clean(dir) == filepath.Clean(home) {
			return false
		}
	}
	return true
}

// filterPathSegments drops every ';'-separated segment of a
// Windows PATH value that names dir. Comparison is
// case-insensitive with either separator and trailing separators
// ignored, so "C:\Users\Riad\.aixfy\" matches
// "C:/Users/Riad/.aixfy". Empty segments are kept as-is.
func filterPathSegments(path, dir string) string {
	normalize := func(s string) string {
		return strings.ToLower(strings.TrimRight(filepath.Clean(strings.ReplaceAll(s, `\`, "/")), "/"))
	}
	want := normalize(dir)
	parts := strings.Split(path, ";")
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" && normalize(p) == want {
			continue
		}
		kept = append(kept, p)
	}
	return strings.Join(kept, ";")
}

// installerPathLine reports whether a shell rc line is exactly
// the PATH line install.sh wrote for this install dir — the sh
// form (export PATH="<dir>:$PATH") or the fish form
// (set -gx PATH "<dir>" $PATH), with the dir literal or in its
// $HOME form. Only exact matches: no other user line is ever
// touched.
func installerPathLine(line, installDir string) bool {
	line = strings.TrimRight(strings.TrimSpace(line), "\r")
	if line == "" {
		return false
	}
	forms := []string{installDir}
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(installDir, home+string(filepath.Separator)) {
		forms = append(forms, "$HOME"+installDir[len(home):])
	}
	for _, dir := range forms {
		if line == `export PATH="`+dir+`:$PATH"` || line == `set -gx PATH "`+dir+`" $PATH` {
			return true
		}
	}
	return false
}

// removeInstallRoot deletes the install tree; the platform files
// define it. On Unix the running binary unlinks fine, so the
// whole tree goes at once. On Windows the running exe is locked:
// everything except the exe is removed there, and the exe + the
// (then empty) root are deleted by a detached helper after this
// process exits (see uninstall_windows.go).
