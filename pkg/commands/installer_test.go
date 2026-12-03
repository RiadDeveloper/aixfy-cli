package commands

import (
	"bytes"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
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
	// prints no manifest line. The unsigned case also emits the
	// real resolver warn line (verifyOwnJar in
	// pkg/services/lib_service.go, via Logger.Warn): the gate must
	// see exactly what the real doctor prints, or a test can pass
	// while the real install refuses (C2-M1).
	fake := "#!/bin/sh\n" +
		"DIR=\"$(cd \"$(dirname \"$0\")\" && pwd)\"\n" +
		"if [ \"$1\" = \"--help\" ]; then echo \"aixfy test binary\"; exit 0; fi\n" +
		"if [ \"$1\" = \"doctor\" ]; then\n" +
		"  if grep -q tampered \"$DIR/tools/aixfy-processor.jar\" 2>/dev/null; then echo \"\u2717 Annotation processor jar \u2014 failed verification: jar security: tools manifest hash check failed\"; exit 1; fi\n" +
		"  if [ -f \"$DIR/.aixfy-tools-manifest.json\" ]; then if [ -f \"$DIR/.aixfy-tools-manifest.json.sig\" ]; then echo \"\u2713 Signed tools manifest \u2014 signature valid, processor jar hash-checked\"; else echo \"\u26a0 Signed tools manifest \u2014 no signature: manifest is UNVERIFIED\"; echo \"\u26a0 warn  jar security: jar security: tools manifest has no signature file (hash checked against the unsigned manifest) \u2014 proceeding without full manifest verification for $DIR/tools/aixfy-processor.jar\"; fi; fi\n" +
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

func runInstallShDir(t *testing.T, home, dist, installDir string, args ...string) (string, error) {
	t.Helper()
	// The repo root is two levels up from pkg/commands.
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmdArgs := append([]string{filepath.Join(repoRoot, "install.sh"), "--install-dir", installDir, "--from-dir", dist}, args...)
	cmd := exec.Command("bash", cmdArgs...)
	// Run in the scratch home: a --install-dir the installer fails
	// to expand (a literal ~user) would land here, where the test
	// can see it, instead of under the repo checkout.
	cmd.Dir = home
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

func runInstallSh(t *testing.T, home, dist string, args ...string) (string, error) {
	t.Helper()
	return runInstallShDir(t, home, dist, filepath.Join(home, ".aixfy"), args...)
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

// TestInstallShTrailingSlashInstallDir (C2-L2): --install-dir with a
// trailing slash must install exactly like the slash-free spelling.
// Before the fix the stage landed at <dir>/.tmp instead of the
// sibling <dir>.tmp, the PATH line carried the slash so uninstall
// never matched it, and a reinstall after uninstall duplicated the
// PATH block.
func TestInstallShTrailingSlashInstallDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	installDir := filepath.Join(home, ".aixfy")

	out, err := runInstallShDir(t, home, dist, installDir+"/", "-y")
	if err != nil {
		t.Fatalf("install.sh with trailing-slash --install-dir failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); err != nil {
		t.Errorf("installed binary missing: %v", err)
	}
	// No hidden stage dir inside the install root.
	if _, err := os.Stat(filepath.Join(installDir, ".tmp")); !os.IsNotExist(err) {
		t.Errorf("install left a .tmp dir inside the install root")
	}
	rcFile := installerRCFile(runtime.GOOS, home)
	if n := countPathBlocks(t, rcFile); n != 1 {
		t.Errorf("%s has %d aixfy PATH blocks after first install, want 1", rcFile, n)
	}
	rcData, err := os.ReadFile(rcFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rcData), ".aixfy/:") {
		t.Errorf("PATH line carries the trailing slash:\n%s", rcData)
	}

	// Reinstall with the same trailing slash: still exactly one
	// block (a slashed spelling that the idempotency grep missed
	// would append a duplicate).
	if out, err := runInstallShDir(t, home, dist, installDir+"/", "-y"); err != nil {
		t.Fatalf("second install.sh failed: %v\n%s", err, out)
	}
	if n := countPathBlocks(t, rcFile); n != 1 {
		t.Errorf("%s has %d aixfy PATH blocks after second install, want 1", rcFile, n)
	}

	// And uninstall must match the line the installer wrote: the
	// slash-free spelling is what stripInstallerPathLines is
	// handed, so a slashed line would survive uninstall. The
	// installer wrote the $HOME form against the scratch HOME, so
	// the test process must resolve $HOME the same way.
	setTestHome(t, home)
	if err := stripInstallerPathLines(rcFile, installDir); err != nil {
		t.Fatalf("stripInstallerPathLines: %v", err)
	}
	rcData, err = os.ReadFile(rcFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rcData), "export PATH=") {
		t.Errorf("installer PATH line survived uninstall:\n%s", rcData)
	}
}

// currentTestUser returns the username and home directory of the
// user running the test. user.Current needs cgo; without it (this
// sandbox) /etc/passwd by uid is the fallback.
func currentTestUser(t *testing.T) (username, homedir string) {
	t.Helper()
	if me, err := user.Current(); err == nil && me.Username != "" && me.HomeDir != "" {
		return me.Username, me.HomeDir
	}
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		t.Skip("cannot determine the current user (no cgo user.Current, no /etc/passwd)")
	}
	wantUID := strconv.Itoa(os.Getuid())
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) >= 6 && fields[2] == wantUID {
			return fields[0], fields[5]
		}
	}
	t.Skip("current uid not found in /etc/passwd")
	return "", ""
}

// TestInstallShTildeUserInstallDir (C2-L3): --install-dir ~user/
// must expand to that user's home, like the Go side's ExpandHome
// — not create a directory literally named ~user under the
// working directory. An unresolvable user must fail loudly.
func TestInstallShTildeUserInstallDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	username, userHome := currentTestUser(t)
	home := t.TempDir()
	dist := fakeDist(t)

	target := filepath.Join(userHome, ".aixfy-c2-l3-test")
	t.Cleanup(func() { os.RemoveAll(target) })
	// runInstallShDir runs the installer in the scratch home, so a
	// literal ~user dir would appear here.
	literal := filepath.Join(home, "~"+username)
	t.Cleanup(func() { os.RemoveAll(literal) })

	out, err := runInstallShDir(t, home, dist, "~"+username+"/.aixfy-c2-l3-test", "--no-modify-path")
	if err != nil {
		t.Fatalf("~user install failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(target, "aixfy")); err != nil {
		t.Errorf("binary not installed under the expanded ~user dir %s: %v", target, err)
	}
	if _, err := os.Stat(literal); !os.IsNotExist(err) {
		t.Errorf("installer created a literal %q directory instead of expanding ~%s", literal, username)
	}

	out, err = runInstallShDir(t, home, dist, "~no-such-user-c2-l3/.aixfy", "--no-modify-path")
	if err == nil {
		t.Fatalf("install for a nonexistent user succeeded, want a loud refusal:\n%s", out)
	}
	if !strings.Contains(out, "no such user") {
		t.Errorf("refusal does not name the missing user:\n%s", out)
	}
}

// TestInstallPs1GateIsAscii (C2-M2): install.ps1's header promises
// pure ASCII with no BOM, because Windows PowerShell 5.1 decodes a
// BOM-less script as ANSI — a literal fail/warn mark in the file
// becomes mojibake and the R-22 gate can never match. The gate
// must therefore use [char] code-point escapes, and doctor's
// output must be decoded as UTF-8 before matching. There is no
// PowerShell in this sandbox, so this test guards the script text
// (the live check is the CI windows-latest installer job).
func TestInstallPs1GateIsAscii(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"install.ps1", "install.bat"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}) {
			t.Errorf("%s must not have a UTF-8 BOM (it breaks irm | iex on PS 5.1)", name)
		}
		for i, b := range data {
			if b >= 0x80 {
				t.Errorf("%s: non-ASCII byte 0x%02x at offset %d — the file must stay pure ASCII for PS 5.1", name, b, i)
				break
			}
		}
	}
	script, err := os.ReadFile(filepath.Join(repoRoot, "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)
	if strings.Contains(text, "✗") || strings.Contains(text, "⚠") {
		t.Error("install.ps1 must not contain a literal fail/warn mark — PS 5.1 reads the file as ANSI and the gate patterns become mojibake; use [char] escapes")
	}
	if !strings.Contains(text, "[char]0x2717") || !strings.Contains(text, "[char]0x26A0") {
		t.Error("install.ps1 gate must build its fail/warn marks from [char] code-point escapes")
	}
	if !strings.Contains(text, "$failedManifest = ($doctorOut -split \"`n\") | Where-Object { ($_ -match $failMark)") {
		t.Error("install.ps1 fail gate must match on $failMark")
	}
	if !strings.Contains(text, "($_ -match $warnMark)") {
		t.Error("install.ps1 warn gate must match on $warnMark")
	}
	if !strings.Contains(text, "[Console]::OutputEncoding = [System.Text.Encoding]::UTF8") {
		t.Error("install.ps1 must decode doctor's output as UTF-8 before the gate reads it (stock PS 5.1 consoles are OEM-encoded)")
	}
	// C2-M1: the unsigned-manifest exclusion must be present here too.
	if !strings.Contains(text, "has no signature file") {
		t.Error("install.ps1 warn gate must exclude the unsigned-manifest resolver line ('has no signature file')")
	}
}

// TestInstallersPreferGhToken (C2-L1): both installers must honour
// GH_TOKEN first, then GITHUB_TOKEN — the same order as
// `aixfy upgrade` (resolveGitHubToken) — and name both variables
// in their error hints. The download path needs the network, so
// this guards the script text; the shell idiom itself is verified
// by direct simulation (see the cycle-2 area-C fix report).
func TestInstallersPreferGhToken(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	sh, err := os.ReadFile(filepath.Join(repoRoot, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shText := string(sh)
	if !strings.Contains(shText, `GITHUB_TOKEN="${GH_TOKEN:-${GITHUB_TOKEN:-}}"`) {
		t.Error("install.sh must fold GH_TOKEN over GITHUB_TOKEN (GH_TOKEN wins, like `aixfy upgrade`)")
	}
	if !strings.Contains(shText, "set GH_TOKEN or GITHUB_TOKEN") {
		t.Error("install.sh error hints must name both GH_TOKEN and GITHUB_TOKEN")
	}
	ps, err := os.ReadFile(filepath.Join(repoRoot, "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	psText := string(ps)
	if !strings.Contains(psText, "function Get-GitHubToken") {
		t.Error("install.ps1 must resolve its token through a Get-GitHubToken helper")
	}
	gh := strings.Index(psText, "if ($env:GH_TOKEN) { return $env:GH_TOKEN }")
	ghub := strings.Index(psText, "return $env:GITHUB_TOKEN")
	if gh < 0 || ghub < 0 || gh > ghub {
		t.Error("install.ps1 Get-GitHubToken must try GH_TOKEN before GITHUB_TOKEN")
	}
	if !strings.Contains(psText, "set `$env:GH_TOKEN or `$env:GITHUB_TOKEN") {
		t.Error("install.ps1 error hints must name both GH_TOKEN and GITHUB_TOKEN")
	}
}
