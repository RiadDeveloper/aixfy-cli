package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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

func TestUninstallTargets(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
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
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	// A separate data dir exists from an earlier non-portable
	// install — but this install is portable, so the resolved home
	// dir IS the install root and cannot name it. The data dir
	// must still be found (via the default location) and removed.
	dataDir := filepath.Join(home, ".config", "aixfy")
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
	t.Setenv("HOME", home)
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

func TestUninstallRefusesNonInstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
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
	t.Setenv("HOME", home)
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
	for _, dir := range []string{root, dataDir, gradleHome} {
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
	t.Setenv("HOME", home)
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
	t.Setenv("HOME", home)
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
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Error("install root still exists after confirmed uninstall")
	}
}

// makeFakeGradleScript plants a fake extracted Gradle distribution
// (gradle-9.9.3/bin/gradle) in the Gradle home: when invoked it
// records its arguments in marker (outside the Gradle home, so the
// uninstall deleting the cache does not delete the evidence) and
// exits with exitCode.
func makeFakeGradleScript(t *testing.T, gradleHome, marker string, exitCode int) {
	t.Helper()
	script := filepath.Join(gradleHome, "gradle-9.9.3", "bin", "gradle")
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
	t.Setenv("HOME", home)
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
	t.Setenv("HOME", home)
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
	want := filepath.Join(home, ".aixfy-gradle", "gradle-9.9.3", "bin", "gradle")
	if runtime.GOOS == "windows" {
		want += ".bat"
	}
	if script != want {
		t.Errorf("gradleStopScript = %q, want %q", script, want)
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
	t.Setenv("HOME", home)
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
}
