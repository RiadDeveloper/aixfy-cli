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

// gradleStopTimeout bounds one distribution's --stop; gradleStopTotalTimeout
// bounds all of them together (B-F4): without the shared budget a hung
// --stop could stall the uninstall for 60 s per distribution.
var gradleStopTimeout = 60 * time.Second
var gradleStopTotalTimeout = 2 * time.Minute

// pollForRemoval reports whether path disappears within timeout,
// polling every 200 ms. It is the test helper waitForRemoval's
// wait: on Windows the install root is deleted by a detached
// helper after this process exits, so an immediate check races
// the helper even when it works. Run itself no longer polls —
// polling for the root while this process is alive holds the
// running binary locked and the helper can never delete it,
// which is exactly how every Windows uninstall ended in a false
// "leftovers" error (see the scheduled-removal block in Run).
func pollForRemoval(path string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// formatElapsed renders a duration for the uninstall progress
// lines: sub-millisecond steps read as "<1ms", anything slower
// as the rounded duration ("12ms", "2.5s").
func formatElapsed(d time.Duration) string {
	if d < time.Millisecond {
		return "<1ms"
	}
	return d.Round(time.Millisecond).String()
}

// selfDeleteLogPath is where the detached Windows helper writes
// its diagnostics log: %TEMP%, next to its batch file — NOT
// inside the install root, so the log survives the root's removal
// and stays readable exactly when the removal failed (C1-M2).
// The helper deletes it on success, so a successful uninstall
// leaves no log behind.
func selfDeleteLogPath() string {
	return filepath.Join(os.TempDir(), selfDeleteLogName)
}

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
	// Inside the Android app there is no install tree to delete
	// by hand: the CLI lives in the APK, so uninstalling is
	// Android removing the app. The CLI deletes nothing itself —
	// it leaves a request for the app shell, which opens the
	// system uninstall screen. That screen is the confirmation,
	// so --force changes nothing here; --dry-run only explains.
	if isAppTermuxEnv() {
		if dryRun {
			u.lgr.Info("Dry run: nothing was removed.")
			u.lgr.Info("In the app, `aixfy uninstall` opens the Android uninstall screen for the Aixfy app — Android removes the app and its data. Your extension projects on shared storage are not touched.")
			return 0
		}
		if err := writeAppRequest(appRequest{Action: appActionUninstallApp}); err != nil {
			u.lgr.Err(fmt.Sprintf("Could not ask the app to open the Android uninstall screen: %v", err))
			return 1
		}
		u.lgr.Info("Opening the Android uninstall screen for the Aixfy app — confirm there to remove it.")
		u.lgr.Info("Your extension projects on shared storage are not touched.")
		return 0
	}
	if runtime.GOOS == "android" {
		u.lgr.Err("`aixfy uninstall` is not available on Android outside the Aixfy app: the CLI cannot remove itself there. Remove the Aixfy files by hand, or uninstall the Aixfy app from Android settings.")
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
			u.lgr.Log(fmt.Sprintf("    - %s (%s)", t.what, installRoot))
		} else {
			u.lgr.Log(fmt.Sprintf("    - %s: %s", t.what, t.path))
		}
	}
	u.lgr.Info("Your extension projects are not touched — only the tool itself is removed.")
	if dryRun {
		u.lgr.Info("Dry run: nothing was removed.")
		return 0
	}

	// C5-L4: uninstall shares no exclusion with the other
	// mutators, and it RemoveAlls the install root — so it must
	// refuse while an install, an upgrade, or a build holds the
	// install. (What this does NOT cover: uninstall takes no
	// lock of its own, so an install/upgrade/build that starts
	// after this check can still race the removal, and a build
	// that never takes the build lock is invisible to the marker
	// scan. The check is a refusal, not a global lock — see the
	// concurrency contract in install.sh.)
	// C6-L4: the check runs here, AFTER the dry-run return
	// above — a dry run is a read-only listing, it never
	// deletes, never takes a lock, and cannot race any mutator,
	// so refusing it while one runs only hid the target list.
	if err := u.checkNoLiveMutators(installRoot); err != nil {
		u.lgr.Err(err.Error())
		return 1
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
	// Every step logs what it is removing and how long it took,
	// so the uninstall never sits silent on a slow step, and the
	// final line carries the total time. The timer starts after
	// the confirmation, so waiting on the user's "yes" never
	// inflates it.
	started := time.Now()
	failed := []string{}
	removeTimed := func(what, path string, remove func() error) {
		u.lgr.Info(fmt.Sprintf("Removing %s (%s)...", what, path))
		itemStart := time.Now()
		if err := remove(); err != nil {
			failed = append(failed, fmt.Sprintf("%s (%s): %v", what, path, err))
			return
		}
		u.lgr.Info(fmt.Sprintf("Removed %s (%s) — %s.", what, path, formatElapsed(time.Since(itemStart))))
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
		removeTimed(t.what, t.path, func() error { return os.RemoveAll(t.path) })
	}

	u.lgr.Info("Removing PATH entry...")
	pathStart := time.Now()
	if err := removeInstallDirFromPath(installRoot); err != nil {
		failed = append(failed, fmt.Sprintf("PATH entry: %v", err))
	} else {
		u.lgr.Info(fmt.Sprintf("Removed PATH entry — %s.", formatElapsed(time.Since(pathStart))))
	}

	// The install root: everything except the running binary goes
	// now; the binary itself is removed with the tree on Unix,
	// and by the deferred helper on Windows. On Windows the
	// removal is only scheduled — the helper deletes the exe and
	// the root after this process exits (it waits for the parent
	// PID, see selfDeleteScript) — so Run reports it as
	// scheduled and exits promptly instead of polling for the
	// root: polling here would hold the binary locked for the
	// whole wait, the helper's deletes could never succeed, and
	// every Windows uninstall ended in a false "leftovers"
	// error for files that were actually going to be deleted.
	// The helper logs its outcome to selfDeleteLogPath(); on
	// failure the log stays as the evidence.
	u.lgr.Info(fmt.Sprintf("Removing install root (%s)...", installRoot))
	rootStart := time.Now()
	selfDeleteScheduled, err := removeInstallRoot(installRoot, exePath)
	if err != nil {
		if selfDeleteScheduled {
			u.lgr.Warn(fmt.Sprintf("Could not remove install root (%s) now: %v — the helper will retry those entries after this process exits.", installRoot, err))
		} else {
			failed = append(failed, fmt.Sprintf("install root (%s): %v", installRoot, err))
		}
	} else if !selfDeleteScheduled {
		u.lgr.Info(fmt.Sprintf("Removed install root (%s) — %s.", installRoot, formatElapsed(time.Since(rootStart))))
	}
	if selfDeleteScheduled {
		u.lgr.Info(fmt.Sprintf("The install root and binary will be removed by the background helper as soon as this process exits — helper log: %s.", selfDeleteLogPath()))
	}

	// A system-wide install keeps its binary outside the tree
	// (e.g. /usr/local/bin): try to remove it too. On Windows the
	// running binary is locked — the deferred helper scheduled by
	// removeInstallRootWindows deletes it after this process
	// exits, so no direct attempt is made there.
	if exeDir := filepath.Dir(exePath); exeDir != installRoot && runtime.GOOS != "windows" {
		u.lgr.Info(fmt.Sprintf("Removing binary (%s)...", exePath))
		binStart := time.Now()
		if err := os.Remove(exePath); err != nil {
			failed = append(failed, fmt.Sprintf("binary (%s): %v — delete it by hand", exePath, err))
		} else {
			u.lgr.Info(fmt.Sprintf("Removed binary (%s) — %s.", exePath, formatElapsed(time.Since(binStart))))
		}
	}

	total := formatElapsed(time.Since(started))
	if len(failed) > 0 {
		for _, f := range failed {
			u.lgr.Warn("Could not remove " + f + ".")
		}
		u.lgr.Err(fmt.Sprintf("Uninstall finished with leftovers (listed above) — delete those by hand. (total %s)", total))
		return 1
	}
	if selfDeleteScheduled {
		u.lgr.Info(fmt.Sprintf("Aixfy is uninstalled — the install root and binary are removed by the helper as this process exits. (total %s)", total))
		return 0
	}
	u.lgr.Info(fmt.Sprintf("Aixfy is fully uninstalled. (total %s)", total))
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

// quoteBatchArg quotes one argument for a batch file: inside a .bat
// the batch parser DOES collapse %% to %, so a literal % is doubled
// there — the exact opposite of the command-line rule (on a cmd /C
// line doubling % does NOT collapse — SS64: at the command line
// "doubling a percent character is not needed and will not work as
// an escape" — so %% would reach the program literally and a path
// like C:\Users\R%26D\... would be looked up as C:\Users\R%%26D\...
// (M-2)). That is why no user path ever goes on a /C line as a
// literal: the helpers that carry them use generated batch files
// (this function) or environment variables (see selfDeleteCmd and
// gradleStopCmdLine). Parens pass through untouched: a batch file
// has no parenthesised block in the helpers that use this (see
// selfDeleteScript), and on a plain line a quoted ( or ) is literal
// to cmd. A double quote cannot be represented and is refused.
func quoteBatchArg(s string) (string, error) {
	if strings.Contains(s, `"`) {
		return "", fmt.Errorf("path %q contains a double quote, which cannot be passed to cmd.exe", s)
	}
	return `"` + strings.ReplaceAll(s, "%", "%%") + `"`, nil
}

// selfDeleteLogName is the helper's diagnostics log, in %TEMP%
// next to its batch file (see selfDeleteLogPath): every attempt,
// and the outcome, is appended there. It used to live inside the
// install root, so it vanished with a successful removal — but
// the root can go while a system-wide exe outside it survives,
// and then the log (the only evidence) was deleted with the root
// (C1-M2). In %TEMP% it survives exactly when the removal failed;
// the helper deletes it itself on success, so a successful
// uninstall leaves no log behind. The helper writes it itself
// (see selfDeleteScript); waitForRemoval in the tests dumps it
// when the root survives.
const selfDeleteLogName = ".aixfy-self-delete.log"

// selfDeleteScript builds the batch file the detached Windows
// helper runs (see scheduleSelfDelete): first wait for the parent
// aixfy.exe (parentPid) to actually exit — tasklist on the PID,
// ~1 s between checks, bounded at ~60 s so a wedged parent
// cannot hang the helper forever — and then try up to 10 times,
// deleting the running binary and the install root, with ~2 s
// between attempts, until both are gone. The parent wait is the
// load-bearing part: a fixed ~2 s sleep is not a wait at all —
// the uninstaller used to sleep 2 s and then poll for the root
// while still running, so the exe stayed locked and every delete
// failed with "Access is denied" for the whole 30 s, and the
// uninstall ended in a false "leftovers" error. One delete
// attempt is not enough: a file locked by an AV scan, an open
// editor or a concurrent build fails the first del/rmdir, and a
// single attempt would leave the whole root behind. After the
// last attempt the helper logs FAILED and exits 1, and the root
// stays — the log in %TEMP% is the evidence (Run names its path
// when the removal is scheduled). Every attempt is
// appended to logPath (in %TEMP% next to the script, so it
// survives the root's removal; the helper deletes it on success
// — see selfDeleteCmd), because a silent helper that deletes
// nothing is otherwise undiagnosable — the CI run 46821197289
// failure was exactly that: the helper exited 0, the root
// survived 30 s, and nothing anywhere said why.
//
// The script is a batch FILE, not a cmd /C line, and it has no
// parenthesised block anywhere — both are load-bearing:
//
//   - % (M-2): the old helper was a cmd /C string built with
//     quoteCmdArg doubling % to %%, which the command-line parser
//     never collapses — a profile like C:\Users\R%26D\... was
//     looked up as R%%26D, nothing was deleted, and the
//     `if not exist` check on the same mangled path was trivially
//     true on attempt 1. In a batch file %% DOES collapse to %,
//     so quoteBatchArg's doubling is correct here.
//   - ( ) (B-F2): the old helper put the quoted paths inside a
//     `for /l %i in (1,1,10) do ( ... )` body, and cmd's block
//     scan treats a literal ) as the block end even inside a
//     quoted string — C:\Program Files (x86)\... died at parse
//     time with ") was unexpected at this time" before logging
//     anything. The retry loop here is labels + goto instead, so
//     no path ever sits inside a (...) block and a quoted paren
//     is literal on its plain line.
//
// The rmdir MUST NOT redirect into the log: `rmdir /s /q <root>
// >>log` holds the log open as rmdir's own redirection target
// while rmdir tries to delete the whole root — including that
// open log file — and Windows cannot delete an open file, so
// rmdir fails on the log itself every attempt and the root
// survives with only the log in it. CI run 46835420212 proved
// exactly that pattern. So rmdir's output goes to NUL, and the
// per-attempt outcome is recorded after it with `if exist <root>
// echo ...>>log` — echo opens and closes the log between
// deletions, so nothing holds it open during the delete. `del`
// keeps its log redirect: it deletes the binary, never the log.
//
// The file uses CRLF line endings: cmd's GOTO label search can
// fail on LF-only batch files. The helper deletes its own script
// file as its last act, on the same line as the exit (del ... &
// exit /b N): the line is already read by then, and a .bat left
// in %TEMP% after a successful uninstall would be litter.
// %~f0 is the script's own full path, as invoked.
func selfDeleteScript(exePath, installRoot, logPath string, parentPid int) (string, error) {
	qExe, err := quoteBatchArg(exePath)
	if err != nil {
		return "", err
	}
	qRoot, err := quoteBatchArg(installRoot)
	if err != nil {
		return "", err
	}
	qLog, err := quoteBatchArg(logPath)
	if err != nil {
		return "", err
	}
	lines := []string{
		`@echo off`,
		`set /a aixfy_wait=0`,
		`:aixfy_wait_parent`,
		fmt.Sprintf(`tasklist /FI "PID eq %d" 2>nul | findstr "%d" >nul`, parentPid, parentPid),
		`if errorlevel 1 goto :aixfy_parent_gone`,
		`set /a aixfy_wait+=1`,
		`if %aixfy_wait% gtr 60 goto :aixfy_retry`,
		`ping -n 2 127.0.0.1>nul`,
		`goto :aixfy_wait_parent`,
		`:aixfy_parent_gone`,
		`set /a aixfy_try=0`,
		`:aixfy_retry`,
		`set /a aixfy_try+=1`,
		`if %aixfy_try% gtr 10 goto :aixfy_failed`,
		`echo attempt %aixfy_try%>>` + qLog + ` 2>&1`,
		`del /f /q ` + qExe + `>>` + qLog + ` 2>&1`,
		`rmdir /s /q ` + qRoot + `>nul 2>&1`,
		`if exist ` + qExe + ` goto :aixfy_still`,
		`if exist ` + qRoot + ` goto :aixfy_still`,
		`echo deleted>>` + qLog + ` 2>&1`,
		// The log lives in %TEMP%, outside the root, so it does
		// not vanish with a successful removal — delete it here
		// instead, or every uninstall litters %TEMP% (C1-M2).
		// On the FAILED path below it stays, as the evidence.
		`del /f /q ` + qLog + ` 2>nul`,
		`del /f /q "%~f0" 2>nul & exit /b 0`,
		`:aixfy_still`,
		`echo attempt %aixfy_try%: root still exists>>` + qLog + ` 2>&1`,
		`ping -n 3 127.0.0.1>nul`,
		`goto :aixfy_retry`,
		`:aixfy_failed`,
		`echo FAILED>>` + qLog + ` 2>&1`,
		`del /f /q "%~f0" 2>nul & exit /b 1`,
	}
	return strings.Join(lines, "\r\n") + "\r\n", nil
}

// daemonVersions lists the Gradle versions with a daemon registry
// under gradleHome (daemon/<version>/), sorted. A registry is the
// record of a daemon that ran, whether or not its distribution is
// still on disk.
func daemonVersions(gradleHome string) []string {
	entries, err := os.ReadDir(filepath.Join(gradleHome, "daemon"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// orphanDaemonVersions lists daemon-registry versions with no
// extracted distribution left to stop them with
// (gradle-<version>/bin/gradle, .bat on Windows): the distribution
// was deleted or never extracted into this home, but the registry
// — and possibly a live daemon holding locks — survives.
func orphanDaemonVersions(gradleHome string) []string {
	name := "gradle"
	if runtime.GOOS == "windows" {
		name = "gradle.bat"
	}
	var out []string
	for _, v := range daemonVersions(gradleHome) {
		script := filepath.Join(gradleHome, "gradle-"+v, "bin", name)
		if _, err := os.Stat(script); err != nil {
			out = append(out, v)
		}
	}
	return out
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
// cannot be stopped. When no distribution exists at all, a
// daemon can still be running — its registry (daemon/<version>/)
// outlives a deleted distribution — so an orphan registry warns
// loudly instead of returning silently (B-F3); only a home with
// neither distributions nor registries is truly quiet.
// The wait is bounded twice: gradleStopTimeout per distribution,
// and gradleStopTotalTimeout for all of them together (B-F4) —
// without the shared budget a hung --stop could stall the
// uninstall for 60 s per distribution.
func (u *UninstallCommand) stopGradleDaemons(gradleHome string) {
	scripts := gradleStopScripts(gradleHome)
	orphans := orphanDaemonVersions(gradleHome)
	if len(scripts) == 0 {
		if len(orphans) > 0 {
			u.lgr.Warn(fmt.Sprintf("Gradle daemon registries exist for version(s) %s in %s, but no Gradle distribution was found there, so those daemons could not be stopped — a live daemon may keep the Gradle cache locked; stop it by hand (gradle --stop from a matching distribution) before deleting the cache, or the cache may survive as leftovers.", strings.Join(orphans, ", "), gradleHome))
		}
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
	if len(orphans) > 0 {
		u.lgr.Warn(fmt.Sprintf("Gradle daemon registries exist for version(s) %s in %s with no Gradle distribution to stop them — those daemons could not be stopped and may keep the Gradle cache locked.", strings.Join(orphans, ", "), gradleHome))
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
	totalCtx, totalCancel := context.WithTimeout(context.Background(), gradleStopTotalTimeout)
	defer totalCancel()
	for _, script := range scripts {
		if totalCtx.Err() != nil {
			u.lgr.Warn(fmt.Sprintf("Gradle daemon-stop time budget (%s) is exhausted — the remaining daemons were not stopped and the Gradle cache may survive as leftovers.", gradleStopTotalTimeout))
			return
		}
		ctx, cancel := context.WithTimeout(totalCtx, gradleStopTimeout)
		out, err := gradleStopRunner(ctx, script, gradleHome, env, u.lgr)
		cancel()
		if err != nil {
			u.lgr.Warn(fmt.Sprintf("Could not stop the Gradle daemons for %s (%v) — the Gradle cache may survive as leftovers: %s", script, err, strings.TrimSpace(string(out))))
		}
	}
}

// checkNoLiveMutators refuses the uninstall while another
// operation is mutating the install: a live installer lock next
// to the install root, a live upgrade lock (in the install root
// or the data dir — the upgrade lock lives in the AIXFY home
// dir, which is the install root in portable mode and a separate
// data dir otherwise), or a live build marker. A stale lock or
// marker (dead owner) never blocks the uninstall — its leftover
// is removed with the install (see collectTargets).
func (u *UninstallCommand) checkNoLiveMutators(installRoot string) error {
	if held, owner := installerLockHeld(installRoot); held {
		lockDir := installRoot + ".lock"
		if owner != "" {
			return fmt.Errorf("another aixfy install into %s is already running (lock %s, pid %s); wait for it to finish before uninstalling, or delete %s if that install crashed", installRoot, lockDir, owner, lockDir)
		}
		return fmt.Errorf("another aixfy install into %s is already running (lock %s, no owner pid yet); wait for it to finish before uninstalling, or delete %s if that install crashed", installRoot, lockDir, lockDir)
	}
	seen := map[string]bool{}
	for _, dir := range []string{installRoot, u.fs.AIXFYHomeDir} {
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		lockPath := filepath.Join(dir, upgradeLockFileName)
		if held, owner := globalLockHeldByOther(lockPath); held {
			return fmt.Errorf("another aixfy upgrade is already running (lock %s, owner PID %s); wait for it to finish before uninstalling, or delete %s if that upgrade crashed", lockPath, owner, lockPath)
		}
	}
	if err := checkNoLiveBuildMarkers(u.fs.AIXFYHomeDir, "uninstalling the tool tree"); err != nil {
		return err
	}
	return nil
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
	envDataDir := paths.ExpandHome(os.Getenv("AIXFY_HOME"))
	for _, candidate := range uninstallDataDirs(u.fs.AIXFYHomeDir) {
		if samePath(candidate, installRoot) {
			continue
		}
		// An env-derived candidate (AIXFY_HOME) that is neither
		// the resolved home dir nor the default location must
		// prove it is an Aixfy data dir before it is removed:
		// AIXFY_HOME pointing at ~/Documents (a typo, a stale
		// export) used to RemoveAll it on uninstall. Aixfy
		// markers — cache/, dependencies/, the tools manifest
		// — are what a real data dir carries; without one the
		// candidate is skipped with a warning, never deleted.
		if envDataDir != "" && samePath(candidate, envDataDir) &&
			!samePath(candidate, u.fs.AIXFYHomeDir) &&
			!samePath(candidate, paths.DefaultAixfyHomeDir()) &&
			!hasAixfyDataMarkers(candidate) {
			if u.lgr != nil {
				u.lgr.Warn(fmt.Sprintf("Skipping %s: AIXFY_HOME points there but it carries no Aixfy data markers (cache/, dependencies/, %s) — not removing a directory that does not look like an Aixfy data dir.", candidate, installedToolsManifestFile))
			}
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

	// The Gradle module cache the installer creates next to home,
	// plus the embedded-mode home (Android/app resolution).
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, name := range []string{".aixfy-gradle", ".aixfy-gradle-embedded"} {
			if gradleHome := filepath.Join(home, name); isSafeToRemove(gradleHome) {
				if _, err := os.Stat(gradleHome); err == nil {
					targets = append(targets, uninstallTarget{path: gradleHome, what: "Gradle cache"})
				}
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

	// A leftover installer lock dir (<install root>.lock) from an
	// interrupted install.
	if lockDir := installRoot + ".lock"; isSafeToRemove(lockDir) {
		if _, err := os.Stat(lockDir); err == nil {
			targets = append(targets, uninstallTarget{path: lockDir, what: "leftover install lock"})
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

// hasAixfyDataMarkers reports whether dir carries any of the
// entries a real Aixfy data dir holds: the CacheBox cache/,
// the dependency store dependencies/, or the signed tools
// manifest at its root.
func hasAixfyDataMarkers(dir string) bool {
	for _, marker := range []string{"cache", "dependencies", installedToolsManifestFile} {
		if _, err := os.Stat(filepath.Join(dir, marker)); err == nil {
			return true
		}
	}
	return false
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
		// Dedup on the compared form: the same data dir spelled
		// with different case (or in 8.3 short form on Windows)
		// is one dir, not two targets (see samePath).
		if key := normalizePathForCompare(dir); !seen[key] {
			seen[key] = true
			out = append(out, dir)
		}
	}
	add(homeDir)
	add(paths.ExpandHome(os.Getenv("AIXFY_HOME")))
	add(paths.DefaultAixfyHomeDir())
	return out
}

// normalizePathForCompare folds a path for safety comparisons:
// cleaned, 8.3 short names expanded (getLongPath), and lower-cased.
// The fold is deliberate on every OS, not just Windows/macOS: this
// is a fail-closed guard — refusing a case-variant of home costs a
// loud uninstall refusal, while missing it on a case-insensitive
// filesystem costs the whole user profile (M-1). A case-variant of
// home on a case-sensitive filesystem is a different directory, but
// it is never a legitimate install or data dir spelling, so
// refusing it is safe.
func normalizePathForCompare(p string) string {
	return strings.ToLower(filepath.Clean(getLongPath(p)))
}

// samePath reports whether two paths name the same directory for
// safety purposes (see normalizePathForCompare): equal after
// cleaning, short-name expansion and case-folding.
func samePath(a, b string) bool {
	return normalizePathForCompare(a) == normalizePathForCompare(b)
}

// isSafeToRemove refuses the paths that must never be deleted:
// empty, relative, a filesystem root, the user's home directory
// itself, or any ancestor of home (removing an ancestor removes
// home with it). The home comparison is case-folded with 8.3
// short names expanded (see normalizePathForCompare): on
// Windows/macOS a home dir spelled with different case
// (C:\Users\RIAD vs C:\Users\Riad) or in short form
// (C:\Users\RIADDE~1) is the same directory, and the old
// case-sensitive == after Clean alone let it straight through to
// os.RemoveAll (M-1). The same guard covers the install root
// (collectTargets) and every data-dir candidate.
func isSafeToRemove(dir string) bool {
	if dir == "" || !filepath.IsAbs(dir) {
		return false
	}
	clean := filepath.Clean(dir)
	if filepath.Dir(clean) == clean {
		return false
	}
	// C5-L2: never RemoveAll a system directory itself.
	if isSystemRoot(dir) {
		return false
	}
	// C7-L1: never RemoveAll a shared temp directory itself
	// either — the same four literals install.sh refuses, plus
	// the live $TMPDIR. The installer can no longer create such
	// an install, but a hand-placed tree (or one predating the
	// installer guard) would otherwise pass every check here
	// and delete the whole shared directory.
	if isSharedTempDir(dir) {
		return false
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rel, err := filepath.Rel(normalizePathForCompare(dir), normalizePathForCompare(home)); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return false
		}
	}
	return true
}

// isSystemRoot reports whether dir IS a well-known system
// directory itself (C5-L2): /usr, /usr/local, /opt, /var, /etc,
// /bin, /sbin, /lib, /lib64 on Unix, /System, /Library, /private,
// /private/var and /private/etc on macOS (C6-L1: /var is a
// symlink to /private/var there, so the resolved spelling must
// be listed too — same for /etc → /private/etc, which install.sh
// gained in the CI-final fix and this list mirrors — and
// /private itself was in neither list), C:\Windows,
// C:\ProgramData on Windows. A subdirectory of one (e.g.
// /usr/local/aixfy, the deliberate system-wide install) is NOT
// a system root and stays allowed — only the exact dir is the
// hazard, because uninstalling it would RemoveAll the whole
// system tree. Compared on the cleaned, case-folded form with
// separators normalised, so a Windows spelling is refused on
// any OS and vice versa.
var systemRootDenyList = []string{
	"/usr", "/usr/local", "/opt", "/var", "/etc", "/bin", "/sbin",
	"/lib", "/lib64", "/system", "/library", "/private", "/private/var",
	"/private/etc",
	"c:/windows", "c:/program files", "c:/program files (x86)", "c:/programdata",
}

func isSystemRoot(dir string) bool {
	norm := strings.ToLower(strings.ReplaceAll(filepath.Clean(dir), `\`, "/"))
	for _, denied := range systemRootDenyList {
		if norm == denied {
			return true
		}
	}
	return false
}

// sharedTempDenyList is the shared-temp half of the uninstall
// guard (C7-L1): the same five literals install.sh refuses, in
// their literal spellings and — in resolved form — /private/tmp
// and /private/var/tmp (/tmp is a symlink to the first on macOS,
// /var/tmp to the second). Only the exact dir is
// refused: a subdirectory (e.g. /tmp/aixfy) is a normal install
// root and stays allowed, exactly like the system-root list
// above. Compared on the cleaned, case-folded form, so a
// Windows spelling is refused on any OS and vice versa.
var sharedTempDenyList = []string{
	"/tmp", "/var/tmp", "/private/tmp", "/private/var/tmp", "/dev/shm",
}

// isSharedTempDir reports whether dir IS a shared temp directory
// itself (C7-L1) — one of the five literals above, or the live
// temp dir (os.TempDir(), i.e. $TMPDIR), which install.sh refuses
// as well. The live value matters where $TMPDIR points elsewhere:
// a per-user dir under /var/folders on macOS, an override on
// Linux. Only the exact dir counts — never a subdirectory.
func isSharedTempDir(dir string) bool {
	norm := strings.ToLower(strings.ReplaceAll(filepath.Clean(dir), `\`, "/"))
	for _, denied := range sharedTempDenyList {
		if norm == denied {
			return true
		}
	}
	if tmp := os.TempDir(); tmp != "" {
		if norm == strings.ToLower(strings.ReplaceAll(filepath.Clean(tmp), `\`, "/")) {
			return true
		}
	}
	return false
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
// the PATH line install.sh wrote for this install dir — the
// current single-quoted sh form (export PATH='<dir>':"$PATH",
// "$HOME" concatenated with the quoted remainder under home)
// or fish form (set -gx PATH '<dir>' $PATH), the legacy
// double-quoted forms, with the dir literal, in its
// $HOME form, or with forward slashes — each also in its legacy
// slashed spelling (a trailing slash before :$PATH / $PATH,
// C8-04). Only exact matches: no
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
			// Case-insensitive filesystems: Windows, and macOS
			// by default — a case-differing spelling of the
			// same directory must still match (C1-L4). The
			// registry PATH cleanup (filterPathSegments) folds
			// unconditionally; sameDirPath folds on
			// windows+darwin too.
			if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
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
		// C8-04: accept the legacy slashed form per dir form too
		// (`export PATH="<dir>/:$PATH"`, fish `set -gx PATH
		// "<dir>/" $PATH`) — the pre-C2-L2 installer wrote the
		// dir with a trailing slash, and the installer side
		// already recognises that spelling (path_line_present,
		// C3-L3), so a reinstall never adds a second line but
		// uninstall never removed the slashed one either.
		if line == `export PATH="`+dir+`:$PATH"` || line == `export PATH="`+dir+`/:$PATH"` ||
			line == `set -gx PATH "`+dir+`" $PATH` || line == `set -gx PATH "`+dir+`/" $PATH` {
			return true
		}
		// Current single-quoted spelling: sh closes and reopens
		// around an escaped quote (export PATH='<dir>':"$PATH");
		// fish escapes backslash and quote
		// (set -gx PATH '<dir>' $PATH) — a dir carrying $() or a
		// quote can no longer break out of the rc line. The
		// $HOME form concatenates "$HOME" with the single-quoted
		// remainder (export PATH="$HOME"'/.aixfy':"$PATH"); the
		// fish line always carries the literal dir. Slashed
		// variants of each are accepted like the legacy ones.
		if strings.HasPrefix(dir, "$HOME/") {
			rest := strings.TrimPrefix(dir, "$HOME")
			sq := shSingleQuoteEscape(rest)
			if line == `export PATH="$HOME"'`+sq+`':"$PATH"` ||
				line == `export PATH="$HOME"'`+sq+`/':"$PATH"` {
				return true
			}
			continue
		}
		sq := shSingleQuoteEscape(dir)
		fq := fishSingleQuoteEscape(dir)
		if line == `export PATH='`+sq+`':"$PATH"` || line == `export PATH='`+sq+`/':"$PATH"` ||
			line == `set -gx PATH '`+fq+`' $PATH` || line == `set -gx PATH '`+fq+`/' $PATH` {
			return true
		}
	}
	return false
}

// shSingleQuoteEscape escapes a string for POSIX sh single
// quotes, where nothing escapes: a quote becomes close-quote,
// escaped quote, reopen-quote. install.sh's _sh_sq is the
// writing side; the two must agree byte for byte.
func shSingleQuoteEscape(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}

// fishSingleQuoteEscape escapes a string for fish single
// quotes, where \' and \\ are the only escapes. install.sh's
// _fish_sq is the writing side.
func fishSingleQuoteEscape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, "'", `\'`)
}

// uninstallRcFiles lists the shell rc files the installer may
// have written a PATH line into, resolved against home: the
// Unix set (~/.bashrc, ~/.bash_profile, ~/.zshrc, fish's
// config.fish), plus ${ZDOTDIR:-$HOME}/.zshrc when ZDOTDIR is
// set and ${XDG_CONFIG_HOME}/fish/config.fish when
// XDG_CONFIG_HOME is set (C7-L3). Shared by the Unix and Windows PATH cleanup — install.sh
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
	// C7-L3: the installer writes the fish PATH line to
	// ${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish
	// (install.sh), so under a custom XDG_CONFIG_HOME the line
	// lives outside $HOME/.config and the $HOME-based list above
	// never sees it — the stale line survived uninstall. Same
	// shape as the ZDOTDIR branch above: a relative
	// XDG_CONFIG_HOME is read relative to $HOME, and the entry
	// is skipped when it duplicates the $HOME/.config one.
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		if !filepath.IsAbs(xdg) {
			xdg = filepath.Join(home, xdg)
		}
		if fishrc := filepath.Join(xdg, "fish", "config.fish"); fishrc != filepath.Join(home, ".config", "fish", "config.fish") {
			rcs = append(rcs, fishrc)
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
	// C2-L4: a symlinked rc file (the normal shape for
	// dotfiles-managed homes: ~/.bashrc -> ~/dotfiles/bashrc) must
	// keep its link. replaceFileAtomic renames a temp file over
	// its path, which replaces the symlink itself instead of
	// following it — the old straight WriteFile it replaced (C1-L2)
	// did follow it. Resolve the link first and rewrite the
	// target, so the content changes and the symlink survives.
	target := rcFile
	if resolved, err := filepath.EvalSymlinks(rcFile); err == nil {
		target = resolved
	}
	// C1-L2: the rewrite goes through replaceFileAtomic (temp file
	// + rename + fsync, preserving the file's mode) instead of a
	// straight WriteFile onto the user's shell rc file — a kill
	// mid-write must never leave a truncated .bashrc/.zshrc
	// behind, breaking every new terminal until hand-repaired.
	return replaceFileAtomic(target, []byte(strings.Join(kept, "\n")))
}

// removeInstallRoot deletes the install tree; the platform files
// define it. On Unix the running binary unlinks fine, so the
// whole tree goes at once. On Windows the running exe is locked:
// everything except the exe is removed there, and the exe + the
// (then empty) root are deleted by a detached helper after this
// process exits (see uninstall_windows.go): the helper waits for
// the parent PID to exit before touching the binary, and Run
// exits promptly instead of polling — polling would hold the
// binary locked and the helper could never succeed. It reports
// (selfDeleteScheduled, err): scheduled is true only on Windows
// when the helper was spawned, meaning the root is NOT gone yet —
// Run reports that as scheduled, with the helper log path, and
// exits 0 instead of printing a false leftovers error.
