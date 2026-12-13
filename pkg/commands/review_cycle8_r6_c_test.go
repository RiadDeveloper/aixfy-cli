package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Review cycle 8, round 6, area C: installer / uninstall / upgrade
// / release scripts + jar security. Each test pins one C8R6
// finding; see
// ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-r6-c.md.

// c8r6RunInstallSh runs the worktree's install.sh from the given
// working directory (unlike runInstallShArgs, which always runs
// from the scratch home): the C8R6-02 pins need the installer
// invoked from a directory holding a full tool tree.
func c8r6RunInstallSh(t *testing.T, home, dir string, args ...string) (string, error) {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{filepath.Join(repoRoot, "install.sh")}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{
		"HOME=" + home,
		"SHELL=/bin/bash",
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"USER=tester",
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// c8r6EmptyDist builds a dist/ tree whose five tool dirs exist
// but hold no jars — the C8R6-01 shape: a partial or
// hand-assembled dist. The binary only needs to exist; the
// installer must refuse before it is ever copied or run.
func c8r6EmptyDist(t *testing.T) string {
	t.Helper()
	dist := filepath.Join(t.TempDir(), "dist")
	for _, dir := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
		if err := os.MkdirAll(filepath.Join(dist, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	fake := "#!/bin/sh\n" +
		"echo \"aixfy test binary\"\n"
	if err := os.WriteFile(filepath.Join(dist, "aixfy"), []byte(fake), 0755); err != nil {
		t.Fatal(err)
	}
	return dist
}

// c8r6DoctorCwdDist returns a complete dist (all smoke-test jars
// plus a signed manifest) whose fake binary records the working
// directory its doctor run saw, in doctor-cwd.txt next to the
// installed binary, and reports the manifest as valid — so a
// successful install proves the R-22 gate ran doctor from the
// install dir (C8R6-02), not from the caller's directory.
func c8r6DoctorCwdDist(t *testing.T) string {
	t.Helper()
	dist := fakeDist(t)
	distManifest(t, dist, `{"version":"good"}`, true)
	fake := "#!/bin/sh\n" +
		"DIR=\"$(cd \"$(dirname \"$0\")\" && pwd)\"\n" +
		"if [ \"$1\" = \"--help\" ]; then echo \"aixfy test binary\"; exit 0; fi\n" +
		"if [ \"$1\" = \"doctor\" ]; then\n" +
		"  pwd > \"$DIR/doctor-cwd.txt\"\n" +
		"  if [ -f \"$DIR/.aixfy-tools-manifest.json\" ]; then if [ -f \"$DIR/.aixfy-tools-manifest.json.sig\" ]; then echo \"\u2713 Signed tools manifest \u2014 signature valid, processor jar hash-checked\"; fi; fi\n" +
		"  exit 0\n" +
		"fi\n" +
		"echo \"aixfy test binary\"\n"
	if err := os.WriteFile(filepath.Join(dist, "aixfy"), []byte(fake), 0755); err != nil {
		t.Fatal(err)
	}
	return dist
}

// ---------------------------------------------------------------------------
// C8R6-01: --from-dir installs an empty tool tree with exit 0.
// ---------------------------------------------------------------------------

// TestInstallShC8R6EmptyDistRefused (C8R6-01, live sh): a dist
// whose tool dirs exist but hold no jars must be refused by the
// --from-dir gate — naming the missing jars — and must install
// nothing. A dist missing just one smoke-test jar is refused the
// same way, naming that jar.
func TestInstallShC8R6EmptyDistRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	out, err := runInstallSh(t, home, c8r6EmptyDist(t), "--no-modify-path")
	if err == nil {
		t.Fatalf("install from an empty-dirs dist succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "missing tool jars") {
		t.Errorf("empty-dist refusal does not name the missing jars:\n%s (C8R6-01)", out)
	}
	if !strings.Contains(out, "tools/aixfy-processor.jar") {
		t.Errorf("empty-dist refusal does not name the processor jar:\n%s (C8R6-01)", out)
	}
	if strings.Contains(out, "Installed AIXFY") {
		t.Errorf("empty-dist refusal still claims success:\n%s (C8R6-01)", out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); !os.IsNotExist(err) {
		t.Error("empty-dist install left a binary behind (C8R6-01)")
	}

	// One jar short of complete: refused, naming that jar.
	partial := fakeDist(t)
	if err := os.Remove(filepath.Join(partial, "tools", "rt.jar")); err != nil {
		t.Fatal(err)
	}
	out, err = runInstallSh(t, home, partial, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a dist missing tools/rt.jar succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "tools/rt.jar") {
		t.Errorf("partial-dist refusal does not name the missing jar:\n%s (C8R6-01)", out)
	}
}

// TestInstallShC8R6ManifestEmptyToolsRefusesWithoutRepoPath
// (C8R6-01 + C8R6-02, live sh): the reviewer's C8R6-02 probe —
// a manifest-carrying dist with an empty tools/ dir, installed
// from a cwd holding a full tool tree (the repo checkout, the
// documented invocation) — used to be refused citing a repo
// path (doctor had substituted the checkout's jars). It must
// still be refused, but by the --from-dir jar gate, naming the
// installed jar, with no repo path anywhere in the refusal.
func TestInstallShC8R6ManifestEmptyToolsRefusesWithoutRepoPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	repoRoot := c5RepoRoot(t)

	dist := c8r6EmptyDist(t)
	distManifest(t, dist, `{"version":"good"}`, true)
	out, err := c8r6RunInstallSh(t, home, repoRoot, "--install-dir", filepath.Join(home, ".aixfy"), "--from-dir", dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("manifest-carrying empty-tools dist installed from the repo checkout, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "tools/aixfy-processor.jar") {
		t.Errorf("refusal does not name the installed processor jar:\n%s (C8R6-01/C8R6-02)", out)
	}
	if strings.Contains(out, repoRoot) {
		t.Errorf("refusal cites the repo checkout tree, want only the installed jar:\n%s (C8R6-02)", out)
	}
}

// ---------------------------------------------------------------------------
// C8R6-02: the R-22 gate's doctor run inherits the caller's CWD.
// ---------------------------------------------------------------------------

// TestInstallShC8R6DoctorRunsFromInstallDir (C8R6-02, live sh): a
// complete signed install invoked from the repo checkout (a cwd
// holding a full tool tree) must run the gate's doctor with its
// working directory at the install dir — the fake binary records
// the cwd it saw, and the recorded directory must be the install
// dir, not the checkout. Before the fix the recorded cwd was the
// caller's directory, so the gate verified the wrong tree.
func TestInstallShC8R6DoctorRunsFromInstallDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")
	repoRoot := c5RepoRoot(t)

	out, err := c8r6RunInstallSh(t, home, repoRoot, "--install-dir", installDir, "--from-dir", c8r6DoctorCwdDist(t), "--no-modify-path")
	if err != nil {
		t.Fatalf("complete signed install from the repo checkout failed: %v\n%s", err, out)
	}
	marker, err := os.ReadFile(filepath.Join(installDir, "doctor-cwd.txt"))
	if err != nil {
		t.Fatalf("doctor left no cwd marker in the install dir: %v", err)
	}
	got := strings.TrimSpace(string(marker))
	want, evalErr := filepath.EvalSymlinks(installDir)
	if evalErr != nil {
		want = installDir
	}
	if got != installDir && got != want {
		t.Errorf("gate doctor ran with cwd %q, want the install dir %q (C8R6-02)", got, installDir)
	}
	if got == repoRoot {
		t.Errorf("gate doctor ran from the repo checkout %q — it verified the wrong tree (C8R6-02)", got)
	}
}

// TestInstallPs1C8R6FromDirGateAndDoctorCwd (C8R6-01 + C8R6-02,
// text pins): no PowerShell in this sandbox, so these guard the
// script text (the live check is the CI windows-latest installer
// job) — the same pattern as
// TestInstallPs1C8R4ReleaseStatusAndDoctorGuard. The --from-dir
// gate must require the package.bat step-6 smoke-test jars and
// throw naming the missing ones, and the R-22 doctor call must
// run with its working directory forced to the install dir.
func TestInstallPs1C8R6FromDirGateAndDoctorCwd(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// C8R6-01: the FromDir block requires the smoke-test jars.
	fromDirIdx := strings.Index(text, "if ($FromDir) {")
	if fromDirIdx < 0 {
		t.Fatal("install.ps1 has no if ($FromDir) block")
	}
	fromDirEnd := strings.Index(text[fromDirIdx:], "} else {")
	if fromDirEnd < 0 {
		t.Fatal("install.ps1 FromDir block has no closing else")
	}
	fromDir := text[fromDirIdx : fromDirIdx+fromDirEnd]
	for _, want := range []string{
		"tools/aixfy-processor.jar",
		"tools/aixfy-desugar.jar",
		"tools/aixfy-relocator.jar",
		"tools/aixfy-gradle-9.9.4.jar",
		"optimizers/r8/d8.jar",
		"tools/jetifier.jar",
		"tools/asm-9.11.1.jar",
		"optimizers/proguard/proguard-7.10.0.jar",
		"tools/rt.jar",
		"platform/android-36/android.jar",
		"compilers/kotlin-compiler/kotlin-compiler-*.jar",
		"compilers/xtend-compiler/*.jar",
		"runtime/*.jar",
		"$missingJars",
		// Braced ${FromDir}: PowerShell 5.1 rejects bare $FromDir:
		// inside a double-quoted string (CI-final fix, run
		// 47472736580 Windows installer parse error).
		`throw "Missing tool jars under ${FromDir}:`,
	} {
		if !strings.Contains(fromDir, want) {
			t.Errorf("install.ps1 --from-dir gate (C8R6-01) is missing %q", want)
		}
	}
	// The jar gate sits before the copy (and before the symlink
	// scan), so a partial dist is refused before anything lands.
	gateIdx := strings.Index(fromDir, "$missingJars")
	copyIdx := strings.Index(fromDir, "Copy-Item -LiteralPath $exe")
	if gateIdx < 0 || copyIdx < 0 || gateIdx > copyIdx {
		t.Error("install.ps1 --from-dir jar gate must sit before the copy (C8R6-01)")
	}

	// C8R6-02: the doctor call runs from the install dir. The
	// call itself is unchanged (one site, inside try/catch per
	// C8R4-03), but a Push-Location to $InstallDir must precede
	// it and a Pop-Location must follow it in a finally, so the
	// caller's working directory is restored even when doctor
	// throws.
	call := "$doctorOut = & $installedExe doctor 2>&1 | Out-String"
	if strings.Count(text, call) != 1 {
		t.Errorf("install.ps1 R-22 doctor call must appear exactly once, found %d (C8R6-02)", strings.Count(text, call))
	}
	callIdx := strings.Index(text, call)
	pushIdx := strings.LastIndex(text[:callIdx], "Push-Location $InstallDir")
	if pushIdx < 0 {
		t.Error("install.ps1 R-22 doctor call must be preceded by Push-Location $InstallDir (C8R6-02)")
	}
	finallyIdx := strings.Index(text[callIdx:], "} finally {")
	popIdx := strings.Index(text[callIdx:], "Pop-Location")
	if finallyIdx < 0 || popIdx < 0 || popIdx < finallyIdx {
		t.Error("install.ps1 R-22 doctor call must be followed by Pop-Location in a finally (C8R6-02)")
	}
	// The push must be guarded: Pop-Location only runs when the
	// push succeeded, or a failed push pops the caller's own
	// location.
	if !strings.Contains(text, "$doctorDirPushed") {
		t.Error("install.ps1 doctor Push-Location must be guarded so a failed push does not pop the caller's location (C8R6-02)")
	}
}
