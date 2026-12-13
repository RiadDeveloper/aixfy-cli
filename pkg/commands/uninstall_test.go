package commands

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/paths"
	"aixfy/pkg/services"
)

// Fix 2026-12-01 (user order): `aixfy uninstall` removes the whole
// installation — install root, data dir, Gradle cache, PATH entry —
// and nothing else. Extension projects are never touched.

func makeFakeInstall(t *testing.T, root string) string {
	t.Helper()
	for _, dir := range []string{"platform", "runtime", "tools", "dependencies", "cache"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{
		"tools/aixfy-processor.jar",
		".aixfy-tools-manifest.json",
	} {
		if err := os.WriteFile(filepath.Join(root, f), []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(root, "aixfy")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho fake\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

func newUninstallTestCommand(t *testing.T, cwd, dataDir string) *UninstallCommand {
	t.Helper()
	t.Setenv("AIXFY_HOME", dataDir)
	fs, err := services.NewFileService(cwd, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	return NewUninstallCommand(fs, services.NewLogger())
}

func overrideExe(t *testing.T, exe string) {
	t.Helper()
	old := uninstallOsExecutable
	uninstallOsExecutable = func() (string, error) { return exe, nil }
	t.Cleanup(func() { uninstallOsExecutable = old })
}

// waitForRemoval polls until path is gone (or 30 s pass): on
// Windows the install root is deleted by a detached helper ~2 s
// after the process exits, so an immediate check races the
// helper even when it works. On Unix the removal is
// synchronous, so this returns at once.
func waitForRemoval(t *testing.T, path string) {
	t.Helper()
	if pollForRemoval(path, 30*time.Second) {
		return
	}
	// The helper logs every attempt — dump it, so a failure says
	// why the root survived instead of only that it did. The log
	// lives in %TEMP% next to the script (C1-M2), not inside the
	// root; the in-root path is only a fallback for a helper
	// from before that move.
	logPath := selfDeleteLogPath()
	if log, err := os.ReadFile(logPath); err == nil {
		t.Errorf("%s still exists 30s after uninstall; helper log:\n%s", path, log)
		return
	}
	logPath = filepath.Join(path, selfDeleteLogName)
	if log, err := os.ReadFile(logPath); err == nil {
		t.Errorf("%s still exists 30s after uninstall; helper log:\n%s", path, log)
	} else {
		t.Errorf("%s still exists 30s after uninstall (no helper log at %s: %v)", path, logPath, err)
	}
}

// captureStdoutStderr runs fn with os.Stdout/os.Stderr pointed at
// pipes and returns everything each captured. The uninstall tests
// are not parallel, so swapping the process-wide descriptors here
// cannot race another test.
func captureStdoutStderr(t *testing.T, fn func()) (string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outW, errW
	fn()
	outW.Close()
	errW.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	out, _ := io.ReadAll(outR)
	errOut, _ := io.ReadAll(errR)
	return string(out), string(errOut)
}

func TestUninstallTargets(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gradleHome := filepath.Join(home, ".aixfy-gradle")
	if err := os.MkdirAll(gradleHome, 0o755); err != nil {
		t.Fatal(err)
	}
	// A leftover installer stage dir is listed too.
	if err := os.MkdirAll(root+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	targets, installRoot, err := u.collectTargets(exe)
	if err != nil {
		t.Fatalf("collectTargets: %v", err)
	}
	if installRoot != root {
		t.Errorf("installRoot = %q, want %q", installRoot, root)
	}
	want := map[string]string{
		"install root":               root,
		"data dir":                   dataDir,
		"Gradle cache":               gradleHome,
		"leftover install stage dir": root + ".tmp",
		"PATH entry":                 "",
	}
	if len(targets) != len(want) {
		t.Fatalf("got %d targets %v, want %d", len(targets), targets, len(want))
	}
	for _, tg := range targets {
		w, ok := want[tg.what]
		if !ok {
			t.Errorf("unexpected target %q (%s)", tg.what, tg.path)
			continue
		}
		if tg.path != w {
			t.Errorf("target %q path = %q, want %q", tg.what, tg.path, w)
		}
	}
}

func TestUninstallPortableStillRemovesDataDir(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	// A separate data dir exists from an earlier non-portable
	// install — but this install is portable, so the resolved home
	// dir IS the install root and cannot name it. The data dir
	// must still be found (via the default location) and removed.
	// The location is the platform default, not the Unix path:
	// on Windows it is %APPDATA%\aixfy, and a hardcoded
	// home/.config/aixfy never exists there.
	dataDir := paths.DefaultAixfyHomeDir()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	u := newUninstallTestCommand(t, t.TempDir(), filepath.Join(home, "nowhere"))
	u.fs.AIXFYHomeDir = root // portable: home dir collapsed onto the install root
	targets, installRoot, err := u.collectTargets(exe)
	if err != nil {
		t.Fatalf("collectTargets: %v", err)
	}
	if installRoot != root {
		t.Errorf("installRoot = %q, want %q", installRoot, root)
	}
	found := false
	for _, tg := range targets {
		if tg.what == "data dir" && tg.path == dataDir {
			found = true
		}
	}
	if !found {
		t.Errorf("data dir %q not among targets %v (portable install)", dataDir, targets)
	}
}

func TestUninstallRefusesCheckout(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	// A source checkout mirrors the installed tree exactly — the
	// go.mod guard is what keeps uninstall from deleting the repo.
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module aixfy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := newUninstallTestCommand(t, t.TempDir(), filepath.Join(home, ".config", "aixfy"))
	if _, _, err := u.collectTargets(exe); err == nil {
		t.Fatal("collectTargets accepted a source checkout, want refusal")
	} else if !strings.Contains(err.Error(), "go.mod") {
		t.Errorf("refusal = %q, want it to name go.mod", err)
	}
}

// A data dir carrying go.mod is a source checkout, not a data
// dir — the checkout guard must refuse it exactly like an
// install root carrying go.mod, instead of deleting the repo as
// a "data dir".
func TestUninstallRefusesCheckoutDataDir(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "go.mod"), []byte("module aixfy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	if _, _, err := u.collectTargets(exe); err == nil {
		t.Fatal("collectTargets accepted a data dir carrying go.mod, want refusal")
	} else if !strings.Contains(err.Error(), "go.mod") || !strings.Contains(err.Error(), dataDir) {
		t.Errorf("refusal = %q, want it to name go.mod and %q", err, dataDir)
	}
}

// A system-wide install keeps its binary outside the install
// root: the dry-run list must include it, since the real run
// deletes it — and the dry run itself must remove nothing.
func TestUninstallDryRunListsSystemWideBinary(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	makeFakeInstall(t, root)
	// The binary lives outside the tree (e.g. /usr/local/bin);
	// the install root is found through the data dir instead.
	exeDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(exeDir, "aixfy")
	if err := os.WriteFile(exe, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	u.fs.AIXFYHomeDir = root
	targets, _, err := u.collectTargets(exe)
	if err != nil {
		t.Fatalf("collectTargets: %v", err)
	}
	found := false
	for _, tg := range targets {
		if tg.what == "binary" && tg.path == exe {
			found = true
		}
	}
	if !found {
		t.Errorf("system-wide binary %q not among targets %v", exe, targets)
	}

	overrideExe(t, exe)
	if code := u.Run(false, true); code != 0 {
		t.Fatalf("Run(dry-run) = %d, want 0", code)
	}
	if _, err := os.Stat(exe); err != nil {
		t.Errorf("system-wide binary is gone after a dry run: %v", err)
	}
	if _, err := os.Stat(root); err != nil {
		t.Errorf("install root is gone after a dry run: %v", err)
	}
}

func TestUninstallRefusesNonInstall(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	exe := filepath.Join(home, "bin", "aixfy")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	u := newUninstallTestCommand(t, t.TempDir(), filepath.Join(home, ".config", "aixfy"))
	if _, _, err := u.collectTargets(exe); err == nil {
		t.Fatal("collectTargets accepted a binary outside any install, want refusal")
	}
}

func TestUninstallRemovesEverything(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(filepath.Join(dataDir, "jar-security"), 0o755); err != nil {
		t.Fatal(err)
	}
	gradleHome := filepath.Join(home, ".aixfy-gradle")
	if err := os.MkdirAll(gradleHome, 0o755); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(home, ".bashrc")
	if err := os.WriteFile(rc, []byte("export PATH=\"$HOME/.aixfy:$PATH\"\n# my own line\nexport EDITOR=vim\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// An extension project next door must survive untouched.
	project := filepath.Join(home, "MyExt")
	for _, dir := range []string{"src", ".AIXFY", "out"} {
		if err := os.MkdirAll(filepath.Join(project, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(project, "aixfy.yml"), []byte("name: MyExt\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	if code := u.Run(true, false); code != 0 {
		t.Fatalf("Run(force) = %d, want 0", code)
	}
	// The install root goes last and, on Windows, only after
	// the detached helper runs — poll for it; the data dir and
	// Gradle cache removals are synchronous, so they stay
	// immediate checks.
	waitForRemoval(t, root)
	for _, dir := range []string{dataDir, gradleHome} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s still exists after uninstall", dir)
		}
	}
	rcAfter, err := os.ReadFile(rc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rcAfter), ".aixfy") {
		t.Errorf(".bashrc still has the installer line: %q", rcAfter)
	}
	if !strings.Contains(string(rcAfter), "# my own line") || !strings.Contains(string(rcAfter), "export EDITOR=vim") {
		t.Errorf(".bashrc lost unrelated lines: %q", rcAfter)
	}
	if _, err := os.Stat(filepath.Join(project, "aixfy.yml")); err != nil {
		t.Errorf("extension project was touched: %v", err)
	}
}

// The uninstall shows its work as it goes: every item is logged
// as it is removed, with how long that step took, and the final
// line carries the total time — no silent stretches on a slow
// step, and a clear success line at the end.
func TestUninstallRunShowsProgressAndTiming(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gradleHome := filepath.Join(home, ".aixfy-gradle")
	if err := os.MkdirAll(gradleHome, 0o755); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(home, ".bashrc")
	if err := os.WriteFile(rc, []byte("export PATH=\"$HOME/.aixfy:$PATH\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	out, errOut := captureStdoutStderr(t, func() {
		if code := u.Run(true, false); code != 0 {
			t.Fatalf("Run(force) = %d, want 0", code)
		}
	})
	combined := out + errOut
	for _, want := range []string{
		"Removing data dir (" + dataDir + ")...",
		"Removed data dir (" + dataDir + ") — ",
		"Removing Gradle cache (" + gradleHome + ")...",
		"Removed Gradle cache (" + gradleHome + ") — ",
		"Removing PATH entry...",
		"Removed PATH entry — ",
		"Removing install root (" + root + ")...",
		"Removed install root (" + root + ") — ",
		"Aixfy is fully uninstalled. (total ",
	} {
		if !strings.Contains(combined, want) {
			t.Errorf("uninstall output %q does not contain %q", combined, want)
		}
	}
	if strings.Contains(combined, "leftovers") {
		t.Errorf("uninstall output reports leftovers for a successful uninstall: %q", combined)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("install root still exists after uninstall: %v", err)
	}
}

func TestUninstallDryRunRemovesNothing(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	if code := u.Run(false, true); code != 0 {
		t.Fatalf("Run(dry-run) = %d, want 0", code)
	}
	for _, dir := range []string{root, dataDir} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s is gone after a dry run: %v", dir, err)
		}
	}
}

func TestUninstallNeedsConfirmation(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, answer := range []string{"no\n", "n\n", ""} {
		u := newUninstallTestCommand(t, t.TempDir(), dataDir)
		u.stdin = strings.NewReader(answer)
		if code := u.Run(false, false); code == 0 {
			t.Fatalf("Run with answer %q succeeded, want refusal", answer)
		}
		if _, err := os.Stat(root); err != nil {
			t.Fatalf("install root was removed without confirmation (answer %q)", answer)
		}
	}
	// "yes" goes ahead.
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	u.stdin = strings.NewReader("yes\n")
	if code := u.Run(false, false); code != 0 {
		t.Fatalf("Run with answer \"yes\" = %d, want 0", code)
	}
	// On Windows the root is deleted by the detached helper
	// after this process exits — poll for it instead of
	// asserting immediately.
	waitForRemoval(t, root)
}

// The installer writes the zsh PATH line to
// ${ZDOTDIR:-$HOME}/.zshrc: under a custom ZDOTDIR the line must
// still be cleaned, and unrelated lines kept.
func TestUninstallCleansZshrcUnderCustomZdotdir(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	zdot := filepath.Join(home, "zdot")
	if err := os.MkdirAll(zdot, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZDOTDIR", zdot)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(zdot, ".zshrc")
	if err := os.WriteFile(rc, []byte("export PATH=\"$HOME/.aixfy:$PATH\"\n# my own line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	if code := u.Run(true, false); code != 0 {
		t.Fatalf("Run(force) = %d, want 0", code)
	}
	after, err := os.ReadFile(rc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), ".aixfy") {
		t.Errorf("ZDOTDIR .zshrc still has the installer line: %q", after)
	}
	if !strings.Contains(string(after), "# my own line") {
		t.Errorf("ZDOTDIR .zshrc lost unrelated lines: %q", after)
	}
}

// The confirmation prompt goes through the logger: in JSON mode
// it must not appear on stdout (the machine-readable output
// contract), while in human mode it still shows on stdout.
func TestUninstallConfirmHonoursFormat(t *testing.T) {
	// JSON mode: nothing on stdout; the prompt is on stderr.
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	u := NewUninstallCommand(fs, &services.Logger{JSON: true})
	u.stdin = strings.NewReader("yes\n")
	var confirmed bool
	out, errOut := captureStdoutStderr(t, func() { confirmed = u.confirm() })
	if !confirmed {
		t.Error("confirm with answer \"yes\" returned false (JSON mode)")
	}
	if out != "" {
		t.Errorf("confirm printed %q to stdout in JSON mode, want nothing", out)
	}
	if !strings.Contains(errOut, "Type yes to remove all of this: ") {
		t.Errorf("confirm printed %q to stderr in JSON mode, want the prompt there", errOut)
	}

	// Human mode: the prompt is on stdout as before.
	u = NewUninstallCommand(fs, services.NewLogger())
	u.stdin = strings.NewReader("yes\n")
	out, errOut = captureStdoutStderr(t, func() { confirmed = u.confirm() })
	if !confirmed {
		t.Error("confirm with answer \"yes\" returned false (human mode)")
	}
	if !strings.Contains(out, "Type yes to remove all of this: ") {
		t.Errorf("confirm printed %q to stdout in human mode, want the prompt there", out)
	}
	if errOut != "" {
		t.Errorf("confirm printed %q to stderr in human mode, want nothing", errOut)
	}
}

// makeFakeGradleScript plants a fake extracted Gradle distribution
// (gradle-9.9.3/bin/gradle) in the Gradle home: when invoked it
// records its arguments in marker (outside the Gradle home, so the
// uninstall deleting the cache does not delete the evidence) and
// exits with exitCode.
func makeFakeGradleScript(t *testing.T, gradleHome, marker string, exitCode int) {
	t.Helper()
	makeFakeGradleScriptVersion(t, gradleHome, "9.9.3", marker, exitCode)
}

// makeFakeGradleScriptVersion is makeFakeGradleScript for an
// explicit distribution version (gradle-<version>/bin/gradle).
func makeFakeGradleScriptVersion(t *testing.T, gradleHome, version, marker string, exitCode int) {
	t.Helper()
	script := filepath.Join(gradleHome, "gradle-"+version, "bin", "gradle")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("#!/bin/sh\necho \"$@\" > %q\nexit %d\n", marker, exitCode)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestUninstallStopsGradleDaemons(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gradle script is a shell script")
	}
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gradleHome := filepath.Join(home, ".aixfy-gradle")
	marker := filepath.Join(home, "stop-called.txt")
	makeFakeGradleScript(t, gradleHome, marker, 0)
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	if code := u.Run(true, false); code != 0 {
		t.Fatalf("Run(force) = %d, want 0", code)
	}
	called, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("gradle --stop was never invoked (no marker): %v", err)
	}
	want := "--gradle-user-home " + gradleHome + " --stop"
	if strings.TrimSpace(string(called)) != want {
		t.Errorf("gradle invoked with %q, want %q", strings.TrimSpace(string(called)), want)
	}
	if _, err := os.Stat(gradleHome); !os.IsNotExist(err) {
		t.Error("Gradle cache still exists after uninstall")
	}
}

func TestUninstallStopFailureStillRemoves(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gradle script is a shell script")
	}
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gradleHome := filepath.Join(home, ".aixfy-gradle")
	makeFakeGradleScript(t, gradleHome, filepath.Join(home, "stop-called.txt"), 1)
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	if code := u.Run(true, false); code != 0 {
		t.Fatalf("Run(force) = %d, want 0 (a failed --stop must not fail the uninstall)", code)
	}
	if _, err := os.Stat(gradleHome); !os.IsNotExist(err) {
		t.Error("Gradle cache still exists after uninstall")
	}
}

func TestGradleStopScript(t *testing.T) {
	home := t.TempDir()
	script := gradleStopScript(filepath.Join(home, ".aixfy-gradle"))
	want := filepath.Join(home, ".aixfy-gradle", "gradle-"+services.GradleVersion, "bin", "gradle")
	if runtime.GOOS == "windows" {
		want += ".bat"
	}
	if script != want {
		t.Errorf("gradleStopScript = %q, want %q", script, want)
	}
	// The stop and the launcher jar must pin the same Gradle
	// version: a bump that moves one and not the other silently
	// disables the daemon-stop (or the resolver).
	if services.GradleLauncherJar != "aixfy-gradle-"+services.GradleVersion+".jar" {
		t.Errorf("GradleLauncherJar = %q, want it built from GradleVersion %q", services.GradleLauncherJar, services.GradleVersion)
	}
}

// gradleStopScripts must find every extracted distribution — the
// pinned version first, then the rest sorted — and skip entries
// that hold no script (a bare version dir, a lock file, a
// non-gradle dir).
func TestGradleStopScripts(t *testing.T) {
	home := t.TempDir()
	gradleHome := filepath.Join(home, ".aixfy-gradle")
	name := "gradle"
	if runtime.GOOS == "windows" {
		name = "gradle.bat"
	}
	mkScript := func(version string) {
		p := filepath.Join(gradleHome, "gradle-"+version, "bin", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fake"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []string{"8.14.5", "9.9.1", "9.9.2", services.GradleVersion} {
		mkScript(v)
	}
	// No script here: a bare dir, a lock file, a non-gradle dir.
	if err := os.MkdirAll(filepath.Join(gradleHome, "gradle-7.6", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gradleHome, "gradle-"+services.GradleVersion+".lock"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(gradleHome, "caches"), 0o755); err != nil {
		t.Fatal(err)
	}

	scripts := gradleStopScripts(gradleHome)
	want := []string{
		filepath.Join(gradleHome, "gradle-"+services.GradleVersion, "bin", name),
		filepath.Join(gradleHome, "gradle-8.14.5", "bin", name),
		filepath.Join(gradleHome, "gradle-9.9.1", "bin", name),
		filepath.Join(gradleHome, "gradle-9.9.2", "bin", name),
	}
	if len(scripts) != len(want) {
		t.Fatalf("gradleStopScripts = %v, want %v", scripts, want)
	}
	for i, w := range want {
		if scripts[i] != w {
			t.Errorf("gradleStopScripts[%d] = %q, want %q", i, scripts[i], w)
		}
	}

	// Pinned missing: the other distributions are still found.
	if err := os.RemoveAll(filepath.Join(gradleHome, "gradle-"+services.GradleVersion)); err != nil {
		t.Fatal(err)
	}
	scripts = gradleStopScripts(gradleHome)
	if len(scripts) != 3 || scripts[0] != want[1] {
		t.Errorf("gradleStopScripts without pinned = %v, want %v", scripts, want[1:])
	}

	// No distributions at all: nothing to stop.
	if err := os.RemoveAll(gradleHome); err != nil {
		t.Fatal(err)
	}
	if scripts := gradleStopScripts(gradleHome); len(scripts) != 0 {
		t.Errorf("gradleStopScripts on missing home = %v, want none", scripts)
	}
}

func TestUninstallStopsAllGradleVersions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gradle scripts are shell scripts")
	}
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Several distributions share the Gradle home (older
	// versions left behind by Gradle bumps): every one's
	// daemons must be stopped, not just the pinned version's.
	gradleHome := filepath.Join(home, ".aixfy-gradle")
	markers := map[string]string{}
	for _, v := range []string{"8.14.5", "9.9.1", "9.9.2", "9.9.3"} {
		marker := filepath.Join(home, "stop-"+v+".txt")
		markers[v] = marker
		makeFakeGradleScriptVersion(t, gradleHome, v, marker, 0)
	}
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	if code := u.Run(true, false); code != 0 {
		t.Fatalf("Run(force) = %d, want 0", code)
	}
	want := "--gradle-user-home " + gradleHome + " --stop"
	for v, marker := range markers {
		called, err := os.ReadFile(marker)
		if err != nil {
			t.Errorf("gradle %s --stop was never invoked (no marker): %v", v, err)
			continue
		}
		if strings.TrimSpace(string(called)) != want {
			t.Errorf("gradle %s invoked with %q, want %q", v, strings.TrimSpace(string(called)), want)
		}
	}
	if _, err := os.Stat(gradleHome); !os.IsNotExist(err) {
		t.Error("Gradle cache still exists after uninstall")
	}
}

func TestUninstallStopsOtherGradleVersionsWhenPinnedMissing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gradle scripts are shell scripts")
	}
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The pinned distribution is gone (Gradle bumped and it was
	// removed), but an older one remains: its daemons must still
	// be stopped, and the uninstall must still succeed.
	gradleHome := filepath.Join(home, ".aixfy-gradle")
	marker := filepath.Join(home, "stop-called.txt")
	makeFakeGradleScriptVersion(t, gradleHome, "9.9.2", marker, 0)
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	if code := u.Run(true, false); code != 0 {
		t.Fatalf("Run(force) = %d, want 0 (a missing pinned distribution must not fail the uninstall)", code)
	}
	if _, err := os.ReadFile(marker); err != nil {
		t.Fatalf("gradle 9.9.2 --stop was never invoked (no marker): %v", err)
	}
	if _, err := os.Stat(gradleHome); !os.IsNotExist(err) {
		t.Error("Gradle cache still exists after uninstall")
	}
}

// quoteBatchArg quotes one argument for a batch file, where %% DOES
// collapse to % — the opposite of the command-line rule: a literal
// % is doubled, and parens pass through because the helpers that
// use it put no path inside a (...) block (see
// TestSelfDeleteScript). A double quote cannot be represented and
// is an error.
func TestQuoteBatchArg(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`C:\Users\Riad\.aixfy`, `"C:\Users\Riad\.aixfy"`},
		{`C:\Users\R%26D\.aixfy`, `"C:\Users\R%%26D\.aixfy"`},
		{`C:\Users\%USERNAME%\.aixfy`, `"C:\Users\%%USERNAME%%\.aixfy"`},
		{`C:\Program Files (x86)\aixfy`, `"C:\Program Files (x86)\aixfy"`},
		{`C:\A&B\.aixfy`, `"C:\A&B\.aixfy"`},
		{``, `""`},
	}
	for _, tc := range cases {
		got, err := quoteBatchArg(tc.in)
		if err != nil {
			t.Errorf("quoteBatchArg(%q) errored: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("quoteBatchArg(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if _, err := quoteBatchArg(`C:\A"B\.aixfy`); err == nil {
		t.Error("quoteBatchArg accepted a path with a double quote, want an error")
	}
}

// The self-delete helper is a batch FILE, not a cmd /C string, and
// it retries with labels + goto instead of a for loop — both load
// bearing (M-2, B-F2):
//
//   - % in a path is doubled to %% in the file, which the batch
//     parser collapses back to %; on a /C line the same doubling
//     is never collapsed and the helper looked up R%%26D.
//   - No path ever sits inside a (...) block, so a ) in
//     C:\Program Files (x86)\... cannot close a block at parse
//     time; the script text itself contains no parens at all
//     except the ones inside the quoted paths.
//
// The script is CRLF (cmd's GOTO label search can fail on LF-only
// files), first waits for the parent aixfy.exe to actually exit
// (tasklist on the parent PID, ~1 s between checks, bounded at
// ~60 s — a fixed sleep is not a wait, and the old 2 s sleep
// plus a polling parent left the exe locked on every delete),
// then retries 10 times with ~2 s between attempts, logs every
// attempt inside the root, and deletes its own .bat file on the
// same line as the exit. The rmdir itself must NOT redirect into
// that log: it would hold the log open while deleting the root
// that contains it, and Windows cannot delete an open file — CI
// run 46835420212 proved the root then survives with only the
// log in it. So rmdir's output goes to NUL and the outcome is
// recorded by an `if exist` echo after it.
func TestSelfDeleteScript(t *testing.T) {
	exe := `C:\Users\R%26D (x86)\.aixfy\aixfy.exe`
	root := `C:\Users\R%26D (x86)\.aixfy`
	log := `C:\Users\R%26D (x86)\.aixfy\.aixfy-self-delete.log`
	script, err := selfDeleteScript(exe, root, log, 1234)
	if err != nil {
		t.Fatalf("selfDeleteScript: %v", err)
	}
	for _, want := range []string{
		"@echo off",
		// The parent wait: tasklist on the parent PID, not a
		// fixed sleep — the delete loop below must only run
		// once the parent aixfy.exe has actually exited, or
		// the exe stays locked and every del fails.
		"set /a aixfy_wait=0",
		":aixfy_wait_parent",
		`tasklist /FI "PID eq 1234" 2>nul | findstr "1234" >nul`,
		"if errorlevel 1 goto :aixfy_parent_gone",
		"set /a aixfy_wait+=1",
		"if %aixfy_wait% gtr 60 goto :aixfy_retry",
		"ping -n 2 127.0.0.1>nul",
		"goto :aixfy_wait_parent",
		":aixfy_parent_gone",
		"set /a aixfy_try=0",
		":aixfy_retry",
		"if %aixfy_try% gtr 10 goto :aixfy_failed",
		`echo attempt %aixfy_try%>>"C:\Users\R%%26D (x86)\.aixfy\.aixfy-self-delete.log" 2>&1`,
		`del /f /q "C:\Users\R%%26D (x86)\.aixfy\aixfy.exe">>"C:\Users\R%%26D (x86)\.aixfy\.aixfy-self-delete.log" 2>&1`,
		`rmdir /s /q "C:\Users\R%%26D (x86)\.aixfy">nul 2>&1`,
		`if exist "C:\Users\R%%26D (x86)\.aixfy\aixfy.exe" goto :aixfy_still`,
		`if exist "C:\Users\R%%26D (x86)\.aixfy" goto :aixfy_still`,
		`echo deleted>>"C:\Users\R%%26D (x86)\.aixfy\.aixfy-self-delete.log" 2>&1`,
		// C1-M2: the log lives in %TEMP% now, outside the root,
		// so the helper deletes it itself on success instead of
		// relying on the root's removal — on the FAILED path
		// below it stays, as the evidence.
		`del /f /q "C:\Users\R%%26D (x86)\.aixfy\.aixfy-self-delete.log" 2>nul`,
		`del /f /q "%~f0" 2>nul & exit /b 0`,
		":aixfy_still",
		`echo attempt %aixfy_try%: root still exists>>"C:\Users\R%%26D (x86)\.aixfy\.aixfy-self-delete.log" 2>&1`,
		"goto :aixfy_retry",
		":aixfy_failed",
		`echo FAILED>>"C:\Users\R%%26D (x86)\.aixfy\.aixfy-self-delete.log" 2>&1`,
		`del /f /q "%~f0" 2>nul & exit /b 1`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("self-delete script %q does not contain %q", script, want)
		}
	}
	// No parenthesised block anywhere: a for/if body would break
	// on the ) in "(x86)" even inside quotes.
	if strings.Contains(script, "for /l") || strings.Contains(script, "do (") {
		t.Errorf("self-delete script %q still uses a for loop with a block", script)
	}
	// With paren-free paths the script must contain no parens at
	// all: the only ( ) in the script are the ones inside the
	// quoted paths themselves.
	plain, err := selfDeleteScript(`C:\Users\Riad\.aixfy\aixfy.exe`, `C:\Users\Riad\.aixfy`, `C:\Users\Riad\.aixfy\.aixfy-self-delete.log`, 9876)
	if err != nil {
		t.Fatalf("selfDeleteScript (plain paths): %v", err)
	}
	if strings.ContainsAny(plain, "()") {
		t.Errorf("self-delete script with paren-free paths contains parens: %q", plain)
	}
	// The parent PID is the one baked into the script, not a
	// constant: a different PID waits on a different process.
	if !strings.Contains(plain, `tasklist /FI "PID eq 9876" 2>nul | findstr "9876" >nul`) {
		t.Errorf("self-delete script for PID 9876 does not wait on 9876: %q", plain)
	}
	// CRLF throughout: cmd's GOTO search can fail on LF-only
	// batch files.
	if !strings.Contains(script, "\r\n") {
		t.Error("self-delete script has no CRLF line endings")
	}
	if strings.Contains(strings.ReplaceAll(script, "\r\n", ""), "\n") {
		t.Error("self-delete script has a bare LF line ending")
	}
	// No unescaped % may survive: every % is either part of a %%
	// pair (a literal % inside a quoted path), the %aixfy_try%
	// counter, the %aixfy_wait% parent-wait counter, or %~f0
	// (the script's own path).
	for i := 0; i < len(script); i++ {
		if script[i] != '%' {
			continue
		}
		if strings.HasPrefix(script[i:], "%aixfy_try%") {
			i += len("%aixfy_try%") - 1
			continue
		}
		if strings.HasPrefix(script[i:], "%aixfy_wait%") {
			i += len("%aixfy_wait%") - 1
			continue
		}
		if strings.HasPrefix(script[i:], "%~f0") {
			i += len("%~f0") - 1
			continue
		}
		if i+1 < len(script) && script[i+1] == '%' {
			i++
			continue
		}
		t.Errorf("self-delete script %q has an unescaped %% at byte %d", script, i)
	}
	if _, err := selfDeleteScript(`C:\A"B\aixfy.exe`, root, log, 1234); err == nil {
		t.Error("selfDeleteScript accepted a path with a double quote, want an error")
	}
}

func TestFilterPathSegments(t *testing.T) {
	cases := []struct{ path, dir, want string }{
		{`C:/Users/Riad/.aixfy;C:/Windows/System32`, `C:/Users/Riad/.aixfy`, `C:/Windows/System32`},
		{`C:/Windows/System32;C:/Users/Riad/.aixfy`, `C:/Users/Riad/.aixfy`, `C:/Windows/System32`},
		{`C:\Users\Riad\.aixfy;C:\Windows`, `C:/Users/Riad/.aixfy`, `C:\Windows`},
		{`C:/Users/RIAD/.AIXFY;C:/Windows`, `C:/Users/Riad/.aixfy`, `C:/Windows`},
		{`C:/Users/Riad/.aixfy/;C:/Windows`, `C:/Users/Riad/.aixfy`, `C:/Windows`},
		{`C:/Windows/System32`, `C:/Users/Riad/.aixfy`, `C:/Windows/System32`},
		{`C:/Users/Riad/.aixfy;C:/Users/Riad/.aixfy`, `C:/Users/Riad/.aixfy`, ``},
		{`C:/Users/Riad/.aixfy-other;C:/Windows`, `C:/Users/Riad/.aixfy`, `C:/Users/Riad/.aixfy-other;C:/Windows`},
		{``, `C:/Users/Riad/.aixfy`, ``},
	}
	for _, tc := range cases {
		if got := filterPathSegments(tc.path, tc.dir); got != tc.want {
			t.Errorf("filterPathSegments(%q, %q) = %q, want %q", tc.path, tc.dir, got, tc.want)
		}
	}
}

func TestInstallerPathLine(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	dir := filepath.Join(home, ".aixfy")
	cases := []struct {
		line string
		want bool
	}{
		{`export PATH="` + dir + `:$PATH"`, true},
		{`export PATH="$HOME/.aixfy:$PATH"`, true},
		{`set -gx PATH "` + dir + `" $PATH`, true},
		{`set -gx PATH "$HOME/.aixfy" $PATH`, true},
		// C8-04: the legacy slashed spelling the pre-C2-L2
		// installer wrote — uninstall must strip it too.
		{`export PATH="` + dir + `/:$PATH"`, true},
		{`export PATH="$HOME/.aixfy/:$PATH"`, true},
		{`set -gx PATH "` + dir + `/" $PATH`, true},
		{`set -gx PATH "$HOME/.aixfy/" $PATH`, true},
		{`export PATH="/usr/local/bin:$PATH"`, false},
		{`export PATH="/usr/local/bin/:$PATH"`, false},
		{`export PATH="` + dir + `/bin:$PATH"`, false},
		{`# export PATH="` + dir + `:$PATH"`, false},
		{`export PATH=$HOME/.aixfy:$PATH`, false},
		// Current single-quoted spelling (literal, $HOME-concat,
		// fish literal, and slashed variants).
		{`export PATH='` + dir + `':"$PATH"`, true},
		{`export PATH="$HOME"'/.aixfy':"$PATH"`, true},
		{`export PATH="$HOME"'/.aixfy/':"$PATH"`, true},
		{`set -gx PATH '` + dir + `' $PATH`, true},
		{`set -gx PATH '` + dir + `/' $PATH`, true},
		{`export PATH='/usr/local/bin':"$PATH"`, false},
		{``, false},
	}
	for _, tc := range cases {
		if got := installerPathLine(tc.line, dir); got != tc.want {
			t.Errorf("installerPathLine(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
	// A Windows-style install dir (backslashes) also matches
	// its forward-slash form — install.sh under Git Bash writes
	// slashes even on Windows.
	winDir := `C:\Users\Riad\.aixfy`
	if !installerPathLine(`export PATH="C:/Users/Riad/.aixfy:$PATH"`, winDir) {
		t.Error("installerPathLine missed the forward-slash form of a Windows install dir")
	}
	if installerPathLine(`export PATH="C:\Users\Riad\.aixfy\bin:$PATH"`, winDir) {
		t.Error("installerPathLine matched a non-install dir in forward-slash form")
	}
}

// C1-L4: on macOS the default filesystem is case-insensitive, so
// an install path spelled with different case (a case-variant
// $PWD at install time) is the same directory — the $HOME-form rc
// line must still match and be cleaned on uninstall. Darwin-only:
// on Linux the filesystem is case-sensitive, so no fold applies.
func TestInstallerPathLineCaseFoldsOnDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("case-folding only applies on darwin (and windows, covered by the shared test)")
	}
	home := t.TempDir()
	setTestHome(t, home)
	dir := filepath.Join(home, ".AIXFY")
	if !installerPathLine(`export PATH="$HOME/.aixfy:$PATH"`, dir) {
		t.Error("installerPathLine missed the $HOME form of an install dir spelled in another case")
	}
	if installerPathLine(`export PATH="$HOME/.other:$PATH"`, dir) {
		t.Error("installerPathLine matched a different dir in another case")
	}
}

// formatElapsed renders sub-millisecond steps as "<1ms" and
// anything slower as the rounded duration, so the progress lines
// never read "0s" for a fast step.
func TestFormatElapsed(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{0, "<1ms"},
		{500 * time.Microsecond, "<1ms"},
		{1500 * time.Microsecond, "2ms"},
		{12 * time.Millisecond, "12ms"},
		{2500 * time.Millisecond, "2.5s"},
	}
	for _, tc := range cases {
		if got := formatElapsed(tc.in); got != tc.want {
			t.Errorf("formatElapsed(%s) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// C1-L7: one unreadable rc file must not abort the rest of the
// PATH cleanup — the error is reported, but the remaining files
// are still cleaned.
func TestRemoveInstallDirFromPathContinuesPastBadRcFile(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("ZDOTDIR", "")
	installRoot := filepath.Join(home, ".aixfy")
	// .bashrc as a directory: ReadFile fails, so it is the bad file.
	if err := os.Mkdir(filepath.Join(home, ".bashrc"), 0o755); err != nil {
		t.Fatal(err)
	}
	// .zshrc carries a real installer line plus a line to keep.
	zshrc := filepath.Join(home, ".zshrc")
	content := "export PATH=\"" + installRoot + ":$PATH\"\nexport KEEP_ME=1\n"
	if err := os.WriteFile(zshrc, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	err := removeInstallDirFromPath(installRoot)
	if err == nil {
		t.Fatal("removeInstallDirFromPath with an unreadable rc file returned nil error, want the .bashrc failure")
	}
	if !strings.Contains(err.Error(), ".bashrc") {
		t.Errorf("removeInstallDirFromPath error %q does not name the unreadable .bashrc", err.Error())
	}
	kept, err := os.ReadFile(zshrc)
	if err != nil {
		t.Fatal(err)
	}
	if string(kept) != "export KEEP_ME=1\n" {
		t.Errorf("removeInstallDirFromPath left .zshrc as %q, want only the kept line (the installer line should still have been stripped)", string(kept))
	}
}

// isSafeToRemove must refuse the user's home directory no matter
// how it is spelled (M-1): with different case (C:\Users\RIAD vs
// C:\Users\Riad) or in 8.3 short form (C:\Users\RIADDE~1) — on a
// case-insensitive filesystem both name the same directory, and
// the old case-sensitive == after Clean alone let them straight
// through to os.RemoveAll. The case check runs on every OS (the
// fold is fail-closed — see normalizePathForCompare); the short
// form is only exercised on Windows, and only when the volume
// actually provides one.
func TestIsSafeToRemoveRefusesHomeCaseVariant(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	if isSafeToRemove(home) {
		t.Errorf("isSafeToRemove(%q) = true, want false for the home dir itself", home)
	}
	if upper := strings.ToUpper(home); upper != home && isSafeToRemove(upper) {
		t.Errorf("isSafeToRemove(%q) = true, want false for the home dir in another case", upper)
	}
	if lower := strings.ToLower(home); lower != home && isSafeToRemove(lower) {
		t.Errorf("isSafeToRemove(%q) = true, want false for the home dir in another case", lower)
	}
	// A subdir of home is fine, in any case: only home itself
	// (and its ancestors) are refused.
	if !isSafeToRemove(filepath.Join(home, ".aixfy")) {
		t.Errorf("isSafeToRemove(%q) = false, want true for a subdir of home", filepath.Join(home, ".aixfy"))
	}
	if !isSafeToRemove(filepath.Join(strings.ToUpper(home), ".AIXFY")) {
		t.Errorf("isSafeToRemove(%q) = false, want true for a subdir of home in another case", filepath.Join(strings.ToUpper(home), ".AIXFY"))
	}
	// An ancestor of home would delete home with it.
	if isSafeToRemove(filepath.Dir(home)) {
		t.Errorf("isSafeToRemove(%q) = true, want false for an ancestor of home", filepath.Dir(home))
	}
	// The filesystem root is refused too.
	if isSafeToRemove(string(filepath.Separator)) {
		t.Errorf("isSafeToRemove(%q) = true, want false for the filesystem root", string(filepath.Separator))
	}
	// Empty and relative paths stay refused.
	if isSafeToRemove("") || isSafeToRemove("relative/path") {
		t.Error("isSafeToRemove accepted an empty or relative path, want false")
	}
	if runtime.GOOS == "windows" {
		if short := getShortPath(home); short != home {
			if isSafeToRemove(short) {
				t.Errorf("isSafeToRemove(%q) = true, want false for the home dir in 8.3 short form", short)
			}
		} else {
			t.Log("8.3 short names are disabled on this volume, so no short form exists to check")
		}
	}
	if !samePath(strings.ToUpper(home), home) {
		t.Errorf("samePath(%q, %q) = false, want true", strings.ToUpper(home), home)
	}
}

// orphanDaemonVersions finds daemon registries whose distribution
// is gone (B-F3): the sandbox's own ~/.aixfy-gradle has
// daemon/8.5/ with no gradle-8.5 dir, so that version is the
// textbook orphan — its daemons can never be stopped by the
// distributions that remain.
func TestOrphanDaemonVersions(t *testing.T) {
	home := t.TempDir()
	gradleHome := filepath.Join(home, ".aixfy-gradle")
	mkRegistry := func(version string) {
		if err := os.MkdirAll(filepath.Join(gradleHome, "daemon", version), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gradleHome, "daemon", version, "registry.bin"), []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mkRegistry("8.5")
	mkRegistry("9.9.3")
	// 9.9.3 still has its distribution: only 8.5 is orphaned.
	name := "gradle"
	if runtime.GOOS == "windows" {
		name = "gradle.bat"
	}
	script := filepath.Join(gradleHome, "gradle-9.9.3", "bin", name)
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	orphans := orphanDaemonVersions(gradleHome)
	if len(orphans) != 1 || orphans[0] != "8.5" {
		t.Errorf("orphanDaemonVersions = %v, want [8.5]", orphans)
	}
	// No daemon dir at all: no orphans, and no home either.
	if orphans := orphanDaemonVersions(filepath.Join(home, "no-such-home")); len(orphans) != 0 {
		t.Errorf("orphanDaemonVersions on a missing home = %v, want none", orphans)
	}
	if orphans := orphanDaemonVersions(filepath.Join(home, "empty-home")); len(orphans) != 0 {
		t.Errorf("orphanDaemonVersions on a home with no daemon dir = %v, want none", orphans)
	}
}

// With only an orphan daemon registry and no distribution at all,
// stopGradleDaemons used to return silently (B-F3) — now it warns
// loudly, naming the orphaned version, and never invokes a stop.
func TestUninstallWarnsOnOrphanDaemonsOnly(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	gradleHome := filepath.Join(home, ".aixfy-gradle")
	if err := os.MkdirAll(filepath.Join(gradleHome, "daemon", "8.5"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gradleHome, "daemon", "8.5", "registry.bin"), []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := 0
	old := gradleStopRunner
	gradleStopRunner = func(ctx context.Context, s, gh string, env []string, lgr *services.Logger) ([]byte, error) {
		calls++
		return []byte("stopped"), nil
	}
	t.Cleanup(func() { gradleStopRunner = old })
	u := newUninstallTestCommand(t, t.TempDir(), filepath.Join(home, ".config", "aixfy"))
	out, errOut := captureStdoutStderr(t, func() { u.stopGradleDaemons(gradleHome) })
	if calls != 0 {
		t.Errorf("stopGradleDaemons invoked --stop %d times with no distribution, want 0", calls)
	}
	if !strings.Contains(out+errOut, "8.5") || !strings.Contains(out+errOut, "could not be stopped") {
		t.Errorf("stopGradleDaemons printed %q + %q, want a warning naming version 8.5", out, errOut)
	}
}

// pollForRemoval (B-F5) reports a directory that disappears
// mid-wait as gone, and one that survives the timeout as not.
func TestPollForRemoval(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		os.RemoveAll(dir)
	}()
	if !pollForRemoval(dir, 5*time.Second) {
		t.Error("pollForRemoval = false for a dir deleted after 300ms, want true")
	}
	staying := filepath.Join(t.TempDir(), "staying")
	if err := os.MkdirAll(staying, 0o755); err != nil {
		t.Fatal(err)
	}
	if pollForRemoval(staying, 300*time.Millisecond) {
		t.Error("pollForRemoval = true for a dir that survives, want false")
	}
}

// A hung --stop must not stall the uninstall for 60 s per
// distribution (B-F4): the shared budget caps the whole daemon
// stop, so with three distributions and a runner that never
// returns on its own, the second stop is cut short by the total
// budget and the third never starts.
func TestStopGradleDaemonsSharesTimeBudget(t *testing.T) {
	oldTimeout, oldTotal := gradleStopTimeout, gradleStopTotalTimeout
	gradleStopTimeout, gradleStopTotalTimeout = 50*time.Millisecond, 80*time.Millisecond
	t.Cleanup(func() { gradleStopTimeout, gradleStopTotalTimeout = oldTimeout, oldTotal })
	home := t.TempDir()
	setTestHome(t, home)
	gradleHome := filepath.Join(home, ".aixfy-gradle")
	name := "gradle"
	if runtime.GOOS == "windows" {
		name = "gradle.bat"
	}
	for _, v := range []string{"9.9.1", "9.9.2", services.GradleVersion} {
		script := filepath.Join(gradleHome, "gradle-"+v, "bin", name)
		if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(script, []byte("fake"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	old := gradleStopRunner
	gradleStopRunner = func(ctx context.Context, s, gh string, env []string, lgr *services.Logger) ([]byte, error) {
		calls++
		<-ctx.Done()
		return nil, ctx.Err()
	}
	t.Cleanup(func() { gradleStopRunner = old })
	u := newUninstallTestCommand(t, t.TempDir(), filepath.Join(home, ".config", "aixfy"))
	start := time.Now()
	out, errOut := captureStdoutStderr(t, func() { u.stopGradleDaemons(gradleHome) })
	elapsed := time.Since(start)
	if calls != 2 {
		t.Errorf("stopGradleDaemons invoked --stop %d times, want 2 (third cut by the shared budget)", calls)
	}
	if elapsed > 5*time.Second {
		t.Errorf("stopGradleDaemons took %s, want it bounded by the shared budget", elapsed)
	}
	if !strings.Contains(out+errOut, "time budget") {
		t.Errorf("stopGradleDaemons printed %q + %q, want the exhausted-budget warning", out, errOut)
	}
}

// TestStripInstallerPathLinesFollowsSymlink (C2-L4): uninstalling
// when ~/.bashrc is a symlink — the normal shape for
// dotfiles-managed homes (~/.bashrc -> ~/dotfiles/bashrc) — must
// strip the installer PATH line out of the link TARGET and leave
// the symlink itself intact. Before the fix the C1-L2 atomic
// rewrite renamed a temp file over the symlink, silently unlinking
// it: the content came out right, but future dotfiles updates no
// longer reached the shell.
func TestStripInstallerPathLinesFollowsSymlink(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	installRoot := filepath.Join(home, ".aixfy")
	target := filepath.Join(home, "dotfiles-bashrc")
	rc := filepath.Join(home, ".bashrc")
	line := `export PATH="` + installRoot + `:$PATH"`
	content := "# my rc\nexport FOO=1\n" + line + "\n"
	if err := os.WriteFile(target, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, rc); err != nil {
		t.Fatal(err)
	}
	if err := stripInstallerPathLines(rc, installRoot); err != nil {
		t.Fatalf("stripInstallerPathLines: %v", err)
	}
	// The symlink itself must survive, still pointing at the target.
	fi, err := os.Lstat(rc)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf(".bashrc is no longer a symlink after strip (mode %v) — the rewrite replaced the link", fi.Mode())
	}
	if got, err := os.Readlink(rc); err != nil || got != target {
		t.Errorf("symlink now points at %q, want %q", got, target)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), line) {
		t.Errorf("target still contains the installer PATH line:\n%s", got)
	}
	if !strings.Contains(string(got), "export FOO=1") || !strings.Contains(string(got), "# my rc") {
		t.Errorf("target lost unrelated lines:\n%s", got)
	}
}
