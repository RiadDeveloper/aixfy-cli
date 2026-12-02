package commands

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"aixfy/pkg/paths"
	"aixfy/pkg/services"
)

// uninstallOsExecutable is os.Executable behind a variable so tests
// can point the command at a fake install tree.
var uninstallOsExecutable = os.Executable

// gradleStopRunner is runGradleStop behind a variable so tests can
// record the exact daemon-stop invocation (script, Gradle home,
// environment) without executing a Gradle distribution — the
// .bat form runs through cmd.exe on Windows, which the sandbox
// cannot exercise.
var gradleStopRunner = runGradleStop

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
		if t.what == "install root" || t.what == "binary" || t.path == "" {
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
	// and by the deferred helper on Windows. On Windows the
	// removal may only be scheduled (the helper deletes the exe
	// and the root after this process exits), so a scheduled
	// removal is reported honestly below — never as done — and
	// entries the helper will retry are warnings, not leftovers
	// to delete by hand.
	selfDeleteScheduled, err := removeInstallRoot(installRoot, exePath)
	if err != nil {
		if selfDeleteScheduled {
			u.lgr.Warn(fmt.Sprintf("Could not remove install root (%s) now: %v — removal was scheduled after this process exits.", installRoot, err))
		} else {
			failed = append(failed, fmt.Sprintf("install root (%s): %v", installRoot, err))
		}
	} else if !selfDeleteScheduled {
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
	if selfDeleteScheduled {
		// The install root is gone only once the detached helper
		// runs after this process exits, and the helper is never
		// verified — so say exactly that instead of claiming a
		// full uninstall. The helper logs every attempt inside
		// the root (see selfDeleteLogName): if the root survives,
		// that log is where the reason is.
		u.lgr.Info(fmt.Sprintf("Aixfy is uninstalled. The install root (%s) is removed after this process exits — check that it is gone; if it survives, the helper's log is at %s.", installRoot, filepath.Join(installRoot, selfDeleteLogName)))
		return 0
	}
	u.lgr.Info("Aixfy is fully uninstalled.")
	return 0
}

// confirm asks for an explicit "yes" on stdin. Anything else —
// including EOF, so a non-interactive run aborts instead of
// hanging — cancels the uninstall.
func (u *UninstallCommand) confirm() bool {
	u.lgr.Prompt("Type yes to remove all of this: ")
	reader := bufio.NewReader(u.stdin)
	input, err := reader.ReadString('\n')
	if err != nil && input == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(input), "yes")
}

// gradleStopScript is the stock Gradle CLI the launcher extracted
// into the Gradle user home (gradle-<version>/bin/gradle, .bat on
// Windows). The launcher jar itself cannot stop daemons — it only
// knows build tasks and rejects --stop as an unknown flag — so the
// extracted distribution is what --stop runs through. The version
// is services.GradleVersion, shared with GradleLauncherJar, so a
// Gradle bump moves both together.
func gradleStopScript(gradleHome string) string {
	name := "gradle"
	if runtime.GOOS == "windows" {
		name = "gradle.bat"
	}
	return filepath.Join(gradleHome, "gradle-"+services.GradleVersion, "bin", name)
}

// gradleStopScripts returns the --stop entry point of every Gradle
// distribution extracted into gradleHome
// (gradle-<version>/bin/gradle, .bat on Windows): the pinned
// version first, then the rest sorted. Daemons are per-version — a
// `gradle --stop` only stops daemons of the distribution that runs
// it — so an older distribution left in the shared Gradle home
// keeps its daemons (and their locks) unless it is stopped too.
// Entries without the script (a bare version dir, a lock file, a
// non-gradle dir) are skipped, never treated as a stop target.
func gradleStopScripts(gradleHome string) []string {
	name := "gradle"
	if runtime.GOOS == "windows" {
		name = "gradle.bat"
	}
	entries, err := os.ReadDir(gradleHome)
	if err != nil {
		return nil
	}
	pinned := gradleStopScript(gradleHome)
	var rest []string
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "gradle-") {
			continue
		}
		script := filepath.Join(gradleHome, e.Name(), "bin", name)
		if _, err := os.Stat(script); err != nil {
			continue
		}
		if script == pinned {
			continue
		}
		rest = append(rest, script)
	}
	sort.Strings(rest)
	if _, err := os.Stat(pinned); err == nil {
		return append([]string{pinned}, rest...)
	}
	return rest
}

// quoteCmdArg quotes one argument for cmd.exe. The Windows
// self-delete helper and the gradle.bat --stop call both run
// through cmd.exe, whose parser expands %VAR%, splits on & and
// treats ^ as an escape — and Go's own quoting
// (syscall.EscapeArg) only handles spaces and quotes, so a
// profile/install path with % & ^ would be mangled before the
// command ever runs. Inside double quotes & ^ | < > are literal,
// and % is doubled so cmd passes it through instead of expanding
// it. A double quote cannot be represented and is refused —
// callers check for it and warn instead of guessing.
func quoteCmdArg(s string) (string, error) {
	if strings.Contains(s, `"`) {
		return "", fmt.Errorf("path %q contains a double quote, which cannot be passed to cmd.exe", s)
	}
	return `"` + strings.ReplaceAll(s, "%", "%%") + `"`, nil
}

// selfDeleteLogName is the helper's diagnostics log inside the
// install root: every attempt, and the outcome, is appended
// there. The log is deleted with the root on success, so it only
// survives when the helper failed — which is exactly when the
// failure message needs it to say why. The helper writes it
// itself (see selfDeleteCmdLine); waitForRemoval in the tests
// dumps it when the root survives.
const selfDeleteLogName = ".aixfy-self-delete.log"

// selfDeleteCmdLine builds the command line the detached Windows
// helper runs (see scheduleSelfDelete): wait ~2 s for this process
// to exit, then try up to 10 times — deleting the running binary
// and the install root, with ~2 s between attempts — until both
// are gone. One attempt is not enough: a file locked by an AV
// scan, an open editor or a concurrent build fails the first
// del/rmdir, and a single attempt would leave the whole root
// behind. `exit /b 0` ends the helper as soon as both are gone;
// after the last attempt the helper logs FAILED and exits, and
// the root stays — the uninstall reports that the removal was
// only scheduled, never that it is done (see Run). Every attempt
// is appended to logPath (inside the root, so it vanishes with a
// successful removal and survives exactly when the removal
// failed), because a silent helper that deletes nothing is
// otherwise undiagnosable — the CI run 46821197289 failure was
// exactly that: the helper exited 0, the root survived 30 s, and
// nothing anywhere said why.
//
// The rmdir MUST NOT redirect into the log: `rmdir /s /q <root>
// >>log` holds the log open as rmdir's own redirection target
// while rmdir tries to delete the whole root — including that
// open log file — and Windows cannot delete an open file, so
// rmdir fails on the log itself every attempt and the root
// survives with only the log in it. CI run 46835420212 proved
// exactly that pattern. So rmdir's output goes to NUL, and the
// per-attempt outcome is recorded after it with `if exist <root>
// echo attempt %i: root still exists>>log` — echo opens and
// closes the log between deletions, so nothing holds it open
// during the delete. `del` keeps its log redirect: it deletes
// the binary, never the log.
func selfDeleteCmdLine(exePath, installRoot, logPath string) (string, error) {
	qExe, err := quoteCmdArg(exePath)
	if err != nil {
		return "", err
	}
	qRoot, err := quoteCmdArg(installRoot)
	if err != nil {
		return "", err
	}
	qLog, err := quoteCmdArg(logPath)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`ping -n 3 127.0.0.1>nul & for /l %%i in (1,1,10) do (echo attempt %%i>>%s 2>&1 & del /f /q %s>>%s 2>&1 & rmdir /s /q %s>nul 2>&1 & if not exist %s if not exist %s (echo deleted>>%s 2>&1 & exit /b 0) & if exist %s echo attempt %%i: root still exists>>%s 2>&1 & ping -n 3 127.0.0.1>nul) & echo FAILED>>%s 2>&1`, qLog, qExe, qLog, qRoot, qExe, qRoot, qLog, qRoot, qLog, qLog), nil
}

// stopGradleDaemons stops the Gradle daemons of this install's
// Gradle user home, so their lock files are released before the
// cache dir is deleted. Best effort, by design: no distribution
// (Gradle never ran, so no daemon can exist), no java, a failed
// --stop, or a timeout only warns — the removal is attempted
// anyway, and a still-locked file reports as a leftover exactly
// as before. --stop is synchronous: it returns only after the
// daemons are gone, so no wait-and-retry is needed after it.
// Every distribution found in the home is stopped, pinned
// version first — older versions share the home and their
// daemons hold the same locks. When the pinned distribution is
// missing but other versions are present, that is warned about
// loudly: its daemons (if any survive from before a Gradle bump)
// cannot be stopped. When no distribution exists at all, no
// daemon can be running from this home, so there is nothing to
// warn about.
func (u *UninstallCommand) stopGradleDaemons(gradleHome string) {
	scripts := gradleStopScripts(gradleHome)
	if len(scripts) == 0 {
		return
	}
	pinned := gradleStopScript(gradleHome)
	foundPinned := false
	for _, s := range scripts {
		if s == pinned {
			foundPinned = true
			break
		}
	}
	if !foundPinned {
		u.lgr.Warn(fmt.Sprintf("Gradle %s was not found in %s, so its daemons could not be stopped — the Gradle cache may survive as leftovers.", services.GradleVersion, gradleHome))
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
	for _, script := range scripts {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		out, err := gradleStopRunner(ctx, script, gradleHome, env)
		cancel()
		if err != nil {
			u.lgr.Warn(fmt.Sprintf("Could not stop the Gradle daemons for %s (%v) — the Gradle cache may survive as leftovers: %s", script, err, strings.TrimSpace(string(out))))
		}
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
		if candidate == installRoot {
			continue
		}
		// The go.mod checkout guard covers data-dir candidates
		// too: if AIXFY_HOME points at a source checkout it is
		// a repo, not a data dir, and must be refused exactly
		// like an install root carrying go.mod.
		if _, err := os.Stat(filepath.Join(candidate, "go.mod")); err == nil {
			return nil, "", fmt.Errorf("refusing to uninstall: data dir %s carries go.mod, so it is a source checkout, not an Aixfy data dir", candidate)
		}
		if !isSafeToRemove(candidate) {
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

	// A system-wide install keeps its binary outside the tree
	// (e.g. /usr/local/bin): it is listed here so --dry-run shows
	// everything the real run removes — the real run deletes it
	// in Run, after the install root (never in the loop above,
	// which would try it before the root is gone and, on
	// Windows, while the binary is still locked).
	if exeDir := filepath.Dir(exePath); exeDir != installRoot {
		targets = append(targets, uninstallTarget{path: exePath, what: "binary"})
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
		// Expand 8.3 short names first: a PATH entry recorded
		// in short form (C:\Users\RIADDE~1\.aixfy) never matches
		// the long install root without it. On non-Windows
		// getLongPath is the identity, so behaviour there is
		// unchanged.
		return strings.ToLower(strings.TrimRight(filepath.Clean(strings.ReplaceAll(getLongPath(s), `\`, "/")), "/"))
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
// (set -gx PATH "<dir>" $PATH), with the dir literal, in its
// $HOME form, or with forward slashes. Only exact matches: no
// other user line is ever touched.
//
// The $HOME form is derived from the path relative to the user's
// home, with both sides normalized first: on Windows the home
// dir may come back in 8.3 short form (C:\Users\RUNNER~1)
// while the install dir is long (C:\Users\runneradmin), or
// differ only in case — either breaks a raw prefix test — and
// the $HOME form itself always uses forward slashes, the way
// install.sh writes it ($HOME/.aixfy, never $HOME\.aixfy). The
// forward-slash form of the literal dir is accepted too, for
// the same reason: install.sh under Git Bash writes slashes
// even on Windows.
func installerPathLine(line, installDir string) bool {
	line = strings.TrimRight(strings.TrimSpace(line), "\r")
	if line == "" {
		return false
	}
	forms := []string{installDir}
	// filepath.ToSlash is the identity on Linux (backslash is
	// not the separator there), so build the slash form by
	// hand: a Windows-style install dir must match its
	// forward-slash spelling on every OS.
	if slash := strings.ReplaceAll(installDir, `\`, "/"); slash != installDir {
		forms = append(forms, slash)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		norm := func(p string) string {
			p = filepath.Clean(getLongPath(p))
			if runtime.GOOS == "windows" {
				p = strings.ToLower(p)
			}
			return p
		}
		homeN, dirN := norm(home), norm(installDir)
		if rel, err := filepath.Rel(homeN, dirN); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			forms = append(forms, "$HOME/"+filepath.ToSlash(rel))
		}
	}
	for _, dir := range forms {
		if line == `export PATH="`+dir+`:$PATH"` || line == `set -gx PATH "`+dir+`" $PATH` {
			return true
		}
	}
	return false
}

// uninstallRcFiles lists the shell rc files the installer may
// have written a PATH line into, resolved against home: the
// Unix set (~/.bashrc, ~/.bash_profile, ~/.zshrc, fish's
// config.fish), plus ${ZDOTDIR:-$HOME}/.zshrc when ZDOTDIR is
// set. Shared by the Unix and Windows PATH cleanup — install.sh
// under Git Bash writes the same lines on Windows, so they need
// the same cleanup even though the registry Path is
// Windows-only.
func uninstallRcFiles(home string) []string {
	rcs := []string{
		filepath.Join(home, ".bashrc"),
		filepath.Join(home, ".bash_profile"),
		filepath.Join(home, ".zshrc"),
		filepath.Join(home, ".config", "fish", "config.fish"),
	}
	// The installer writes the zsh PATH line to
	// ${ZDOTDIR:-$HOME}/.zshrc (install.sh), so under a custom
	// ZDOTDIR the line lives outside $HOME and the $HOME-based
	// list above never sees it. A relative ZDOTDIR is read
	// relative to $HOME, matching the shell.
	if zdot := os.Getenv("ZDOTDIR"); zdot != "" {
		if !filepath.IsAbs(zdot) {
			zdot = filepath.Join(home, zdot)
		}
		if zshrc := filepath.Join(zdot, ".zshrc"); zshrc != filepath.Join(home, ".zshrc") {
			rcs = append(rcs, zshrc)
		}
	}
	return rcs
}

// stripInstallerPathLines drops every exact installer PATH line
// for installRoot out of rcFile, leaving every other line
// byte-for-byte. A file is rewritten only when a line was
// actually dropped, and a missing file is a no-op.
func stripInstallerPathLines(rcFile, installRoot string) error {
	data, err := os.ReadFile(rcFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	lines := strings.Split(string(data), "\n")
	kept := make([]string, 0, len(lines))
	changed := false
	for _, line := range lines {
		if installerPathLine(line, installRoot) {
			changed = true
			continue
		}
		kept = append(kept, line)
	}
	if !changed {
		return nil
	}
	info, err := os.Stat(rcFile)
	if err != nil {
		return err
	}
	return os.WriteFile(rcFile, []byte(strings.Join(kept, "\n")), info.Mode().Perm())
}

// removeInstallRoot deletes the install tree; the platform files
// define it. On Unix the running binary unlinks fine, so the
// whole tree goes at once. On Windows the running exe is locked:
// everything except the exe is removed there, and the exe + the
// (then empty) root are deleted by a detached helper after this
// process exits (see uninstall_windows.go). It reports
// (selfDeleteScheduled, err): scheduled is true only on Windows
// when the helper was spawned, meaning the root is NOT gone yet —
// Run reports that honestly instead of claiming a full uninstall.
