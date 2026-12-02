package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The Linux installer is tested end to end in a scratch HOME: fake
// dist/ -> install -> fresh shell finds `aixfy` from an unrelated
// directory. The Windows installer has no PowerShell on this machine,
// so it is review-only here plus a CI job on windows-latest
// (see .github/workflows/ci.yml).

func fakeDist(t *testing.T) string {
	t.Helper()
	dist := filepath.Join(t.TempDir(), "dist")
	// A real dist/ tree carries all five tool dirs (install.sh's
	// --from-dir check and post-install verification both require
	// them), so the fake one does too — only tools/ holds a file.
	for _, dir := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
		if err := os.MkdirAll(filepath.Join(dist, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	// A stand-in for the real binary: it only needs to run --help,
	// and to emulate `doctor`'s manifest lines well enough for the
	// R-22 gate in install.sh: a processor jar containing
	// "tampered" fails with a jar-security line, a signed manifest
	// reports valid, an unsigned one warns, and no manifest at all
	// prints no manifest line.
	fake := "#!/bin/sh\n" +
		"DIR=\"$(cd \"$(dirname \"$0\")\" && pwd)\"\n" +
		"if [ \"$1\" = \"--help\" ]; then echo \"aixfy test binary\"; exit 0; fi\n" +
		"if [ \"$1\" = \"doctor\" ]; then\n" +
		"  if grep -q tampered \"$DIR/tools/aixfy-processor.jar\" 2>/dev/null; then echo \"\u2717 Annotation processor jar \u2014 failed verification: jar security: tools manifest hash check failed\"; exit 1; fi\n" +
		"  if [ -f \"$DIR/.aixfy-tools-manifest.json\" ]; then if [ -f \"$DIR/.aixfy-tools-manifest.json.sig\" ]; then echo \"\u2713 Signed tools manifest \u2014 signature valid, processor jar hash-checked\"; else echo \"\u26a0 Signed tools manifest \u2014 no signature: manifest is UNVERIFIED\"; fi; fi\n" +
		"  exit 0\n" +
		"fi\n" +
		"echo \"aixfy test binary\"\n"
	if err := os.WriteFile(filepath.Join(dist, "aixfy"), []byte(fake), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "tools", "dummy.jar"), []byte("jar"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "icon.png"), []byte("png"), 0644); err != nil {
		t.Fatal(err)
	}
	return dist
}

// distProcessor writes tools/aixfy-processor.jar with the given
// marker content into dist. The fake binary's doctor fails the
// R-22 gate when the marker contains "tampered".
func distProcessor(t *testing.T, dist, marker string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dist, "tools", "aixfy-processor.jar"), []byte(marker), 0644); err != nil {
		t.Fatal(err)
	}
}

// distManifest writes a fake signed-manifest pair into dist: the
// manifest itself, plus its .sig when sig is true.
func distManifest(t *testing.T, dist, manifest string, sig bool) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dist, ".aixfy-tools-manifest.json"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	if sig {
		if err := os.WriteFile(filepath.Join(dist, ".aixfy-tools-manifest.json.sig"), []byte("sig"), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func runInstallSh(t *testing.T, home, dist string, args ...string) (string, error) {
	t.Helper()
	// The repo root is two levels up from pkg/commands.
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmdArgs := append([]string{filepath.Join(repoRoot, "install.sh"), "--install-dir", filepath.Join(home, ".aixfy"), "--from-dir", dist}, args...)
	cmd := exec.Command("bash", cmdArgs...)
	cmd.Env = []string{
		"HOME=" + home,
		"SHELL=/bin/bash",
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"USER=tester",
	}
	// No TTY: without -y the installer must NOT edit rc files.
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func countPathBlocks(t *testing.T, rcFile string) int {
	t.Helper()
	data, err := os.ReadFile(rcFile)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return strings.Count(string(data), "Added by aixfy installer")
}

// installerRCFile mirrors the bash branch of install.sh's rc-file
// selection: macOS always uses ~/.bash_profile (login shells read
// it; .bashrc is not read the way it is on Linux), and so does any
// home that already has a .bash_profile — otherwise ~/.bashrc.
// It is a pure function of GOOS so the darwin branch is
// unit-testable on Linux: a GOOS=darwin test binary cannot execute
// here, so the CI macOS installer job is the live check for it.
// install.sh also has fish/zsh branches, but those are selected by
// $SHELL, not by OS, and the tests below always run bash
// (runInstallSh sets SHELL=/bin/bash), so they are out of scope
// here. install.sh has no Windows branch — Windows uses
// install.ps1 — so there is no windows case to cover.
func installerRCFile(goos, home string) string {
	if goos == "darwin" {
		return filepath.Join(home, ".bash_profile")
	}
	if info, err := os.Stat(filepath.Join(home, ".bash_profile")); err == nil && !info.IsDir() {
		return filepath.Join(home, ".bash_profile")
	}
	return filepath.Join(home, ".bashrc")
}

func TestInstallerRCFile(t *testing.T) {
	home := t.TempDir()

	// Linux home with no .bash_profile: .bashrc.
	if got := installerRCFile("linux", home); got != filepath.Join(home, ".bashrc") {
		t.Errorf("linux without .bash_profile: got %q, want .bashrc", got)
	}
	// Linux home that already has a .bash_profile: install.sh's
	// `-f ~/.bash_profile` check picks it instead.
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("# existing\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := installerRCFile("linux", home); got != filepath.Join(home, ".bash_profile") {
		t.Errorf("linux with .bash_profile: got %q, want .bash_profile", got)
	}

	// macOS always uses .bash_profile, with or without one present.
	macHome := t.TempDir()
	if got := installerRCFile("darwin", macHome); got != filepath.Join(macHome, ".bash_profile") {
		t.Errorf("darwin without .bash_profile: got %q, want .bash_profile", got)
	}
	if err := os.WriteFile(filepath.Join(macHome, ".bash_profile"), []byte("# existing\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := installerRCFile("darwin", macHome); got != filepath.Join(macHome, ".bash_profile") {
		t.Errorf("darwin with .bash_profile: got %q, want .bash_profile", got)
	}
}

func TestInstallShFromDistIdempotent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)

	out, err := runInstallSh(t, home, dist, "-y")
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	installDir := filepath.Join(home, ".aixfy")
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); err != nil {
		t.Errorf("installed binary missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "tools", "dummy.jar")); err != nil {
		t.Errorf("installed tools/ missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "icon.png")); err != nil {
		t.Errorf("installed icon.png missing: %v", err)
	}
	rcFile := installerRCFile(runtime.GOOS, home)
	if n := countPathBlocks(t, rcFile); n != 1 {
		t.Errorf("%s has %d aixfy PATH blocks after first install, want 1", rcFile, n)
	}
	if !strings.Contains(out, "Verified") {
		t.Errorf("installer output has no verification line:\n%s", out)
	}

	// Second run: same result, still exactly one PATH block.
	out, err = runInstallSh(t, home, dist, "-y")
	if err != nil {
		t.Fatalf("second install.sh failed: %v\n%s", err, out)
	}
	if n := countPathBlocks(t, rcFile); n != 1 {
		t.Errorf("%s has %d aixfy PATH blocks after second install, want 1", rcFile, n)
	}
}

func TestInstallShNoModifyPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)

	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	rcFile := installerRCFile(runtime.GOOS, home)
	if n := countPathBlocks(t, rcFile); n != 0 {
		t.Errorf("%s has %d aixfy PATH blocks with --no-modify-path, want 0", rcFile, n)
	}
	if !strings.Contains(out, "Skipped PATH setup") {
		t.Errorf("installer output does not say PATH setup was skipped:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".aixfy", "aixfy")); err != nil {
		t.Errorf("binary was not installed with --no-modify-path: %v", err)
	}
}

func TestInstallShFreshShellFindsAixfy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	if _, err := runInstallSh(t, home, dist, "-y"); err != nil {
		t.Fatal(err)
	}
	// A fresh shell in an unrelated directory, with the scratch
	// HOME: `aixfy` must resolve through the edited rc file.
	// .bash_profile is read by login shells, .bashrc by interactive
	// ones — use the kind that reads the file install.sh edited
	// (bash -l on macOS, matching the CI job; bash -i on Linux).
	unrelated := t.TempDir()
	shellArgs := []string{"-i", "-c", "command -v aixfy && aixfy --help"}
	if runtime.GOOS == "darwin" {
		shellArgs = []string{"-l", "-c", "command -v aixfy && aixfy --help"}
	}
	cmd := exec.Command("bash", shellArgs...)
	cmd.Dir = unrelated
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/local/bin:/usr/bin:/bin", "USER=tester"}
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fresh shell could not run aixfy: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), filepath.Join(home, ".aixfy", "aixfy")) {
		t.Errorf("fresh shell resolved aixfy to %q, want the installed path", string(out))
	}
}

// TestInstallShTamperedJarRollsBack (M-3): a --from-dir install
// whose processor jar does not match the installed manifest is
// refused by the R-22 doctor gate — and the refusal must leave the
// previous install intact, not a tampered tool tree under the old
// manifest. Reproduces the review's live scenario: a good signed
// install, then an install from a dist with a tampered processor
// jar and no manifest.
func TestInstallShTamperedJarRollsBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	// Good signed install first.
	good := fakeDist(t)
	distProcessor(t, good, "good-processor-jar")
	distManifest(t, good, `{"version":"good"}`, true)
	if out, err := runInstallSh(t, home, good, "--no-modify-path"); err != nil {
		t.Fatalf("good install failed: %v\n%s", err, out)
	}

	// Tampered reinstall: tampered processor jar, NO manifest.
	bad := fakeDist(t)
	distProcessor(t, bad, "tampered-processor-jar")
	out, err := runInstallSh(t, home, bad, "--no-modify-path")
	if err == nil {
		t.Fatalf("tampered install succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "Refusing to install") {
		t.Errorf("refused install does not say so:\n%s", out)
	}

	// The old tool tree is intact: the good processor jar is back,
	// the old manifest + sig are back, and no rollback backup is
	// left behind.
	if got, _ := os.ReadFile(filepath.Join(installDir, "tools", "aixfy-processor.jar")); string(got) != "good-processor-jar" {
		t.Errorf("processor jar after refused install is %q, want the good jar back", got)
	}
	if got, _ := os.ReadFile(filepath.Join(installDir, ".aixfy-tools-manifest.json")); string(got) != `{"version":"good"}` {
		t.Errorf("manifest after refused install is %q, want the good manifest back", got)
	}
	if _, err := os.Stat(filepath.Join(installDir, ".aixfy-tools-manifest.json.sig")); err != nil {
		t.Errorf("manifest .sig missing after refused install: %v", err)
	}
	for _, name := range []string{"platform.old", "runtime.old", "compilers.old", "optimizers.old", "tools.old", "aixfy.old", ".aixfy-tools-manifest.json.bak", ".aixfy-tools-manifest.json.sig.bak"} {
		if _, err := os.Stat(filepath.Join(installDir, name)); !os.IsNotExist(err) {
			t.Errorf("rollback backup %s left behind after refused install", name)
		}
	}
	// And the restored install still verifies: doctor passes and
	// reports the manifest check.
	doctorOut, err := exec.Command(filepath.Join(installDir, "aixfy"), "doctor").CombinedOutput()
	if err != nil {
		t.Errorf("doctor on the restored install failed: %v\n%s", err, doctorOut)
	}
	if !strings.Contains(string(doctorOut), "Signed tools manifest") {
		t.Errorf("doctor on the restored install reports no manifest check:\n%s", doctorOut)
	}
}

// TestInstallShManifestWithoutSigRemovesStaleSig (D-04): a staged
// manifest that ships no .sig must not leave the old manifest's
// .sig in place — it would fail verification against the new
// manifest on every later build.
func TestInstallShManifestWithoutSigRemovesStaleSig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	// Signed install first: manifest + .sig.
	signed := fakeDist(t)
	distProcessor(t, signed, "good-processor-jar")
	distManifest(t, signed, `{"version":"v1"}`, true)
	if out, err := runInstallSh(t, home, signed, "--no-modify-path"); err != nil {
		t.Fatalf("signed install failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(installDir, ".aixfy-tools-manifest.json.sig")); err != nil {
		t.Fatalf("signed install left no .sig: %v", err)
	}

	// Reinstall with a new manifest but NO .sig: the install
	// succeeds (an unsigned manifest only warns) and the stale
	// .sig must be gone.
	unsigned := fakeDist(t)
	distProcessor(t, unsigned, "good-processor-jar")
	distManifest(t, unsigned, `{"version":"v2"}`, false)
	out, err := runInstallSh(t, home, unsigned, "--no-modify-path")
	if err != nil {
		t.Fatalf("unsigned-manifest install failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(installDir, ".aixfy-tools-manifest.json.sig")); !os.IsNotExist(err) {
		t.Errorf("stale manifest .sig still installed after a manifest without one")
	}
	if got, _ := os.ReadFile(filepath.Join(installDir, ".aixfy-tools-manifest.json")); string(got) != `{"version":"v2"}` {
		t.Errorf("manifest after reinstall is %q, want v2", got)
	}
}
