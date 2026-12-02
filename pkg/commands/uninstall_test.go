package commands

import (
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
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			// The helper logs every attempt inside the root it
			// failed to delete — dump it, so a failure says why
			// the root survived instead of only that it did.
			logPath := filepath.Join(path, selfDeleteLogName)
			if log, err := os.ReadFile(logPath); err == nil {
				t.Errorf("%s still exists 30s after uninstall; helper log:\n%s", path, log)
			} else {
				t.Errorf("%s still exists 30s after uninstall (no helper log at %s: %v)", path, logPath, err)
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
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

// quoteCmdArg must pass a path with cmd metacharacters through
// literally: % doubled so cmd does not expand it, & and ^ kept
// inside the quotes so cmd does not split on them or treat them
// as escapes. A double quote cannot be represented and is an
// error.
func TestQuoteCmdArg(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`C:\Users\Riad\.aixfy`, `"C:\Users\Riad\.aixfy"`},
		{`C:\Users\R%26D\.aixfy`, `"C:\Users\R%%26D\.aixfy"`},
		{`C:\Users\%USERNAME%\.aixfy`, `"C:\Users\%%USERNAME%%\.aixfy"`},
		{`C:\A&B\.aixfy`, `"C:\A&B\.aixfy"`},
		{`C:\A^B\.aixfy`, `"C:\A^B\.aixfy"`},
		{`C:\A B\.aixfy`, `"C:\A B\.aixfy"`},
		{``, `""`},
	}
	for _, tc := range cases {
		got, err := quoteCmdArg(tc.in)
		if err != nil {
			t.Errorf("quoteCmdArg(%q) errored: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("quoteCmdArg(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if _, err := quoteCmdArg(`C:\A"B\.aixfy`); err == nil {
		t.Error("quoteCmdArg accepted a path with a double quote, want an error")
	}
}

// The self-delete command line must retry (one attempt leaves a
// locked root behind) and must carry the paths quoted with %
// doubled, so a profile/install path with cmd metacharacters is
// passed through literally. Every attempt is appended to the
// helper log inside the root (deleted with it on success), and a
// FAILED line is appended when all attempts are spent. The rmdir
// itself must NOT redirect into that log: it would hold the log
// open while deleting the root that contains it, and Windows
// cannot delete an open file — CI run 46835420212 proved the
// root then survives with only the log in it. So rmdir's output
// goes to NUL and the outcome is recorded by an `if exist` echo
// after it, which opens and closes the log between deletions.
func TestSelfDeleteCmdLine(t *testing.T) {
	exe := `C:\Users\R%26D\.aixfy\aixfy.exe`
	root := `C:\Users\R%26D\.aixfy`
	log := `C:\Users\R%26D\.aixfy\.aixfy-self-delete.log`
	line, err := selfDeleteCmdLine(exe, root, log)
	if err != nil {
		t.Fatalf("selfDeleteCmdLine: %v", err)
	}
	for _, want := range []string{
		`for /l %i in (1,1,10) do (`,
		`echo attempt %i>>"C:\Users\R%%26D\.aixfy\.aixfy-self-delete.log" 2>&1`,
		`del /f /q "C:\Users\R%%26D\.aixfy\aixfy.exe">>"C:\Users\R%%26D\.aixfy\.aixfy-self-delete.log" 2>&1`,
		`rmdir /s /q "C:\Users\R%%26D\.aixfy">nul 2>&1`,
		`if not exist "C:\Users\R%%26D\.aixfy\aixfy.exe" if not exist "C:\Users\R%%26D\.aixfy" (echo deleted>>"C:\Users\R%%26D\.aixfy\.aixfy-self-delete.log" 2>&1 & exit /b 0)`,
		`if exist "C:\Users\R%%26D\.aixfy" echo attempt %i: root still exists>>"C:\Users\R%%26D\.aixfy\.aixfy-self-delete.log" 2>&1`,
		`echo FAILED>>"C:\Users\R%%26D\.aixfy\.aixfy-self-delete.log" 2>&1`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("self-delete command line %q does not contain %q", line, want)
		}
	}
	// No unescaped % may survive: every % in the line is either
	// the loop variable %i or part of a %% pair.
	for i := 0; i < len(line); i++ {
		if line[i] != '%' {
			continue
		}
		if strings.HasPrefix(line[i:], "%i") {
			i++
			continue
		}
		if i+1 < len(line) && line[i+1] == '%' {
			i++
			continue
		}
		t.Errorf("self-delete command line %q has an unescaped %% at byte %d", line, i)
	}
	if _, err := selfDeleteCmdLine(`C:\A"B\aixfy.exe`, root, log); err == nil {
		t.Error("selfDeleteCmdLine accepted a path with a double quote, want an error")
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
		{`export PATH="/usr/local/bin:$PATH"`, false},
		{`export PATH="` + dir + `/bin:$PATH"`, false},
		{`# export PATH="` + dir + `:$PATH"`, false},
		{`export PATH=$HOME/.aixfy:$PATH`, false},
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
