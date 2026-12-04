package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Review cycle 6, area C — installer / uninstall / upgrade /
// release-script findings. Every test here fails before its fix
// and passes after it, proven by the patch round-trip (apply
// fix, test passes; revert the fix only, test fails; re-apply,
// test passes). The sh halves run the real install.sh against
// a scratch HOME and a fake dist; the ps1 halves guard the
// script text (no PowerShell in this sandbox — the CI
// windows-latest installer job is the live check for those).

// TestInstallShC6L1PrivateDirs (C6-L1, residual of C5-L2):
// installing into /private/var or /private itself must be
// refused — on macOS /var is a symlink to /private/var, so the
// guard compares the RESOLVED dir and the /var entry never
// matched it, while the Go side already refused /private/var;
// /private was in neither list. The sh list and the Go list
// must agree exactly.
func TestInstallShC6L1PrivateDirs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	for _, dir := range []string{"/private/var", "/private"} {
		out, err := runInstallShDir(t, home, dist, dir, "--no-modify-path")
		if err == nil {
			t.Errorf("install into %s succeeded, want a loud refusal:\n%s", dir, out)
			continue
		}
		if !strings.Contains(out, "refusing to install into") || !strings.Contains(out, "system directory") {
			t.Errorf("install into %s: refusal does not name the system directory:\n%s", dir, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "aixfy")); !os.IsNotExist(err) {
			t.Errorf("refused install left a binary in %s", dir)
		}
	}
	// The Go side must agree: both spellings are system roots,
	// while a subdirectory of one stays allowed.
	for _, dir := range []string{"/private", "/private/var", "/var"} {
		if !isSystemRoot(dir) {
			t.Errorf("isSystemRoot(%q) = false, want true", dir)
		}
	}
	if isSystemRoot("/private/var/foo") {
		t.Error("isSystemRoot(\"/private/var/foo\") = true, want false (a subdirectory of a system dir stays allowed)")
	}
}

// TestInstallPs1C6L2UpgradeProbeGrace (C6-L2, residual of
// C5-M1): install.ps1's upgrade-lock probe must give an
// empty-pid lock the same 10 s grace the sh probe and the ps1
// install lock already give — an upgrade that just created its
// lock has not written its pid yet, and the probe used to fall
// through silently in that window. Text-level only (no
// PowerShell in this sandbox).
func TestInstallPs1C6L2UpgradeProbeGrace(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	probeStart := strings.Index(text, `$upgradeLock = Join-Path $InstallDir "upgrade.lock"`)
	if probeStart < 0 {
		t.Fatal("install.ps1 has no upgrade-lock probe")
	}
	markerStart := strings.Index(text[probeStart:], "aixfy-build-")
	if markerStart < 0 {
		t.Fatal("install.ps1 upgrade-lock probe has no following build-marker scan")
	}
	probe := text[probeStart : probeStart+markerStart]
	// The live-pid refusal is the old behaviour; the grace is
	// the new one: an empty/unparseable pid refuses while the
	// lock file is fresh (LastWriteTime within 10 s) and only
	// proceeds once it is old (a torn write).
	for _, want := range []string{
		"already running (lock $upgradeLock, pid $upPid)",
		"no owner pid yet",
		"LastWriteTime",
		"New-TimeSpan -Seconds 10",
	} {
		if !strings.Contains(probe, want) {
			t.Errorf("install.ps1 upgrade-lock probe (C6-L2) is missing %q", want)
		}
	}
}

// TestInstallPs1C6L3ShortNames (C6-L3): install.ps1's
// install-dir guard must expand 8.3 short names before it
// compares — neither [IO.Path]::GetFullPath nor Get-Item
// expands one, so a short-form spelling (C:\PROGRA~1,
// C:\Users\RIADDE~1) used to pass every refusal while `aixfy
// uninstall` (which expands 8.3 via getLongPath) then refused
// the install root as unsafe. Text-level only (no PowerShell
// in this sandbox).
func TestInstallPs1C6L3ShortNames(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"GetLongPathName",
		"function Expand-ShortPath",
		"Expand-ShortPath (Resolve-LinkPath $InstallDir)",
		"Expand-ShortPath (Resolve-LinkPath $env:USERPROFILE)",
		"Expand-ShortPath (Resolve-LinkPath $shared)",
		"Expand-ShortPath ([IO.Path]::GetFullPath($sys))",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 8.3 short-name expansion (C6-L3) is missing %q", want)
		}
	}
}

// TestUninstallC6L4DryRunWhileUpgradeRuns (C6-L4): `aixfy
// uninstall --dry-run` must list its targets while an upgrade
// holds its lock — a dry run removes nothing, takes no lock,
// and cannot race any mutator. A real uninstall must still
// refuse while the lock is held.
func TestUninstallC6L4DryRunWhileUpgradeRuns(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pid := startSleepPid(t, "120")
	content := strconv.Itoa(pid) + "\n" + time.Now().UTC().Format(time.RFC3339) + "\n"
	if err := os.WriteFile(filepath.Join(root, "upgrade.lock"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	// The dry run lists targets despite the held lock.
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	if code := u.Run(false, true); code != 0 {
		t.Fatalf("Run(dry-run) with a live upgrade.lock = %d, want 0 (a dry run removes nothing)", code)
	}
	if _, err := os.Stat(root); err != nil {
		t.Errorf("install root is gone after a dry run: %v", err)
	}

	// The real uninstall still refuses while the lock is held.
	u2 := newUninstallTestCommand(t, t.TempDir(), dataDir)
	u2.stdin = strings.NewReader("yes\n")
	if code := u2.Run(false, false); code == 0 {
		t.Fatalf("Run with a live upgrade.lock succeeded, want refusal")
	}
	if _, err := os.Stat(root); err != nil {
		t.Errorf("install root was removed while an upgrade lock was held: %v", err)
	}
}

// TestInstallShC6L6BareHashCRLFChecksum (C6-L6): a bare-hash
// CRLF .sha256 file must still verify — `awk '{print $1}'`
// kept the trailing `\r`, so a good download failed its
// checksum. The two-field form was unaffected ($1 was clean
// there), and install.ps1 already trims.
func TestInstallShC6L6BareHashCRLFChecksum(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only")
	}
	// The mechanism, proven live: the old bare-awk read keeps
	// the CR on a bare-hash CRLF file, but not on a two-field
	// one — which is why only the bare-hash form ever failed.
	old := exec.Command("bash", "-c", `printf 'abc123\r\n' | awk '{print $1}' | od -An -c`)
	out, err := old.CombinedOutput()
	if err != nil {
		t.Fatalf("old awk probe failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `\r`) {
		t.Fatalf("old awk probe did not retain the CR (expected abc123\\r):\n%s", out)
	}

	fn := installShGuardFunc(t, "read_sha256_sum")
	run := func(content string) (string, error) {
		f := filepath.Join(t.TempDir(), "x.sha256")
		if err := os.WriteFile(f, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		script := fn + "\nread_sha256_sum " + strconv.Quote(f) + "\n"
		cmd := exec.Command("bash", "-c", script)
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	for _, tc := range []struct {
		name, content string
	}{
		{"bare-hash LF", "abc123\n"},
		{"bare-hash CRLF", "abc123\r\n"},
		{"two-field LF", "abc123  AIXFY-x.zip\n"},
		{"two-field CRLF", "abc123  AIXFY-x.zip\r\n"},
	} {
		if got, err := run(tc.content); err != nil || got != "abc123" {
			t.Errorf("read_sha256_sum(%s) = %q, err %v; want %q", tc.name, got, err, "abc123")
		}
	}

	// Both call sites must read through the helper now.
	repoRoot := c5RepoRoot(t)
	data, err := os.ReadFile(filepath.Join(repoRoot, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, `BIN_SUM=$(awk '{print $1}'`) || strings.Contains(text, `TOOLS_SUM=$(awk '{print $1}'`) {
		t.Error("install.sh must not read a .sha256 file with a bare awk '{print $1}' (C6-L6: CRLF keeps the \\r)")
	}
	if strings.Count(text, "read_sha256_sum") < 3 {
		t.Errorf("install.sh must define read_sha256_sum and use it at both checksum call sites, found %d mentions", strings.Count(text, "read_sha256_sum"))
	}
}

// TestGitattributesC6L7ScriptsLF (C6-L7): every shell script
// must carry `text eol=lf`, so a Windows checkout
// (core.autocrlf=true) cannot turn it CRLF and kill bash —
// the install.sh/install.ps1 treatment stopped at the repo
// root, and the user runs git from a Windows PC now. Proven
// live in the test: the same script runs under LF and dies
// (exit 2) under CRLF.
func TestGitattributesC6L7ScriptsLF(t *testing.T) {
	repoRoot := c5RepoRoot(t)
	data, err := os.ReadFile(filepath.Join(repoRoot, ".gitattributes"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"scripts/*.sh text eol=lf",
		"package.sh text eol=lf",
	} {
		if !strings.Contains(text, want) {
			t.Errorf(".gitattributes (C6-L7) is missing %q", want)
		}
	}
	// The patterns must not be vacuous: there are shell scripts
	// under scripts/ and package.sh at the root.
	scripts, err := filepath.Glob(filepath.Join(repoRoot, "scripts", "*.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if len(scripts) == 0 {
		t.Fatal("no scripts/*.sh files found — the .gitattributes entry covers nothing")
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "package.sh")); err != nil {
		t.Fatalf("package.sh is missing: %v", err)
	}
	// The attributes must actually apply to the files (not
	// just sit in the file): git check-attr on both sides.
	cmd := exec.Command("git", "-C", repoRoot, "check-attr", "eol", "--", "scripts/release.sh", "scripts/common.sh", "package.sh")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git check-attr failed: %v\n%s", err, out)
	}
	for _, want := range []string{
		"scripts/release.sh: eol: lf",
		"scripts/common.sh: eol: lf",
		"package.sh: eol: lf",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("git check-attr (C6-L7) is missing %q in:\n%s", want, out)
		}
	}

	// The hazard itself, live: the same `set -euo pipefail`
	// script runs under LF and dies under CRLF.
	body := "#!/bin/bash\nset -euo pipefail\necho ok hello\n"
	lf := filepath.Join(t.TempDir(), "lf.sh")
	if err := os.WriteFile(lf, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("bash", lf).CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "ok hello" {
		t.Errorf("LF script = %q, err %v; want \"ok hello\", nil", out, err)
	}
	crlf := filepath.Join(t.TempDir(), "crlf.sh")
	if err := os.WriteFile(crlf, []byte(strings.ReplaceAll(body, "\n", "\r\n")), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err = exec.Command("bash", crlf).CombinedOutput()
	if err == nil {
		// Git Bash ignores carriage returns in scripts, so a
		// CRLF script runs fine there — the hazard this live
		// check demonstrates only exists on a bash that honours
		// \r (Linux bash, WSL bash). The .gitattributes entries
		// asserted above still protect that case, so on a
		// \r-tolerant bash the live failure assertions are
		// skipped instead of failing the test. (Proven the hard
		// way: this test failed on the Windows CI runner, whose
		// Git Bash ran the CRLF script successfully.)
		t.Skip("bash on this machine ignores \\r in scripts (Git Bash) — the CRLF hazard does not apply here")
	}
	if !strings.Contains(string(out), "invalid option name") {
		t.Errorf("CRLF script failure does not name the \\r option (want 'set: pipefail\\r: invalid option name'):\n%s", out)
	}
}
