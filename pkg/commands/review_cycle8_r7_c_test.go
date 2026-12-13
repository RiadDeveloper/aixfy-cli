package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Review cycle 8, round 7, area C: installer / uninstall / upgrade
// / release scripts + jar security. Each test pins one C8R7
// finding; see
// ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-r7-c.md.

// ---------------------------------------------------------------------------
// C8R7-01: install.sh --from-dir installs a dead binary with exit 0
// and "Verified: runs" — the gate checked only that `aixfy`
// exists, and the final --help check checked only the exit code.
// ---------------------------------------------------------------------------

// TestInstallShC8R7ZeroByteBinaryRefused (C8R7-01, live sh): a
// dist whose aixfy is zero bytes (+x) must be refused by the
// --from-dir gate — bash runs an empty executable as an empty
// script (ENOEXEC fallback), so without the gate the install
// "succeeds" and the installed CLI silently exits 0 doing
// nothing. Nothing must be installed.
func TestInstallShC8R7ZeroByteBinaryRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	if err := os.WriteFile(filepath.Join(dist, "aixfy"), []byte{}, 0755); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a zero-byte-binary dist succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "is empty (zero bytes)") {
		t.Errorf("zero-byte refusal does not name the empty binary:\n%s (C8R7-01)", out)
	}
	if strings.Contains(out, "Installed AIXFY") || strings.Contains(out, "Verified:") {
		t.Errorf("zero-byte refusal still claims success:\n%s (C8R7-01)", out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); !os.IsNotExist(err) {
		t.Error("zero-byte install left a binary behind (C8R7-01)")
	}
}

// TestInstallShC8R7SymlinkedBinaryRefused (C8R7-01, live sh): a
// dist whose aixfy is a symlink to /usr/bin/true must be refused by
// the --from-dir gate — cp dereferences the link when staging,
// so check_stage_symlinks never sees it and the installed CLI
// would otherwise be /usr/bin/true. Nothing must be installed.
func TestInstallShC8R7SymlinkedBinaryRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	bin := filepath.Join(dist, "aixfy")
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/bin/true", bin); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a symlinked-binary dist succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "is a symlink") {
		t.Errorf("symlink refusal does not name the symlinked binary:\n%s (C8R7-01)", out)
	}
	if strings.Contains(out, "Installed AIXFY") || strings.Contains(out, "Verified:") {
		t.Errorf("symlink refusal still claims success:\n%s (C8R7-01)", out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); !os.IsNotExist(err) {
		t.Error("symlink install left a binary behind (C8R7-01)")
	}
}

// TestInstallShC8R7ForeignBinaryRefusedByFinalCheck (C8R7-01,
// live sh): a dist whose aixfy is a regular non-empty file that
// is NOT the CLI — a copy of /usr/bin/true — passes the gate (it is
// a real, non-empty file), so the final verification must catch
// it: /usr/bin/true --help exits 0, and on Linux its usage line
// even contains "aixfy" (it echoes argv[0], $INSTALL_DIR/aixfy)
// — so the check must anchor the name to the START of a line,
// where only the real CLI prints it. (On macOS the BSD true
// prints nothing at all, which fails the check the same way.)
// The install must fail at the final check, not report
// "Verified: runs".
func TestInstallShC8R7ForeignBinaryRefusedByFinalCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()

	dist := fakeDist(t)
	trueBin, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "aixfy"), trueBin, 0755); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a /usr/bin/true-binary dist succeeded, want refusal at the final check:\n%s", out)
	}
	if strings.Contains(out, "is a symlink") || strings.Contains(out, "is empty (zero bytes)") {
		t.Errorf("foreign-binary install was refused by the gate, want the final verification to catch it:\n%s (C8R7-01)", out)
	}
	if !strings.Contains(out, "does not look like the aixfy CLI") {
		t.Errorf("foreign-binary refusal does not name the failed final check:\n%s (C8R7-01)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("foreign-binary install still claims Verified:\n%s (C8R7-01)", out)
	}
}

// TestInstallShC8R7Mode644RealBinaryInstalls (C8R7-01 control,
// live sh): a mode-644 real binary in the dist still installs
// fine — the installer chmods the staged binary 755. The gate
// must refuse only dead binaries, not merely unexecutable ones.
func TestInstallShC8R7Mode644RealBinaryInstalls(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	if err := os.Chmod(filepath.Join(dist, "aixfy"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err != nil {
		t.Fatalf("install from a mode-644-binary dist failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Verified:") {
		t.Errorf("mode-644 install does not print Verified:\n%s (C8R7-01)", out)
	}
	info, err := os.Stat(filepath.Join(installDir, "aixfy"))
	if err != nil {
		t.Fatalf("mode-644 install left no binary: %v", err)
	}
	if info.Mode().Perm()&0111 == 0 {
		t.Errorf("installed binary is not executable (mode %o) (C8R7-01)", info.Mode().Perm())
	}
}

// TestInstallPs1C8R7FromDirGateAndFinalCheck (C8R7-01, text
// pins): no PowerShell in this sandbox, so these guard the
// script text (the live check is the CI windows-latest installer
// job) — the same pattern as
// TestInstallPs1C8R6FromDirGateAndDoctorCwd. The --from-dir gate
// must refuse a zero-byte or symlinked aixfy.exe before any
// copy, the post-swap completeness check must treat a zero-byte
// exe as missing, and the final --help verification must require
// output naming aixfy, not just exit 0.
func TestInstallPs1C8R7FromDirGateAndFinalCheck(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// C8R7-01 gate: zero-byte + symlink refusal, before the copy.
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
		"$exeItem = Get-Item -LiteralPath $exe",
		"if ($exeItem.LinkType) {",
		`throw "$exe is a symlink`,
		"if ($exeItem.Length -eq 0) {",
		`throw "$exe is empty (zero bytes)`,
	} {
		if !strings.Contains(fromDir, want) {
			t.Errorf("install.ps1 --from-dir gate (C8R7-01) is missing %q", want)
		}
	}
	// The gate sits before the copy, so a dead binary is refused
	// before anything lands.
	gateIdx := strings.Index(fromDir, "$exeItem = Get-Item -LiteralPath $exe")
	copyIdx := strings.Index(fromDir, "Copy-Item -LiteralPath $exe")
	if gateIdx < 0 || copyIdx < 0 || gateIdx > copyIdx {
		t.Error("install.ps1 --from-dir binary gate must sit before the copy (C8R7-01)")
	}

	// C8R7-01 post-swap check: a zero-byte installed exe counts
	// as missing.
	if !strings.Contains(text, "$installedExeCheck = Join-Path $InstallDir \"aixfy.exe\"") {
		t.Error("install.ps1 post-swap check (C8R7-01) is missing the installed-exe variable")
	}
	if !strings.Contains(text, "(Get-Item -LiteralPath $installedExeCheck).Length -eq 0") {
		t.Error("install.ps1 post-swap check (C8R7-01) must treat a zero-byte aixfy.exe as missing")
	}

	// C8R7-01 final verification: --help output is captured and
	// must name aixfy; exit code alone is not enough.
	verifyIdx := strings.Index(text, "# --- Verify: the installed binary runs. ---")
	if verifyIdx < 0 {
		t.Fatal("install.ps1 has no final-verification block")
	}
	verify := text[verifyIdx:]
	// Cut at the next top-level section marker (the C5-L9
	// comment ends the block's own tail) — the checks below only
	// need the first few lines of the block.
	if end := strings.Index(verify, "# C5-L9:"); end > 0 {
		verify = verify[:end]
	}
	for _, want := range []string{
		"$helpOut = & $exePath --help 2>&1 | Out-String",
		"if ($LASTEXITCODE -ne 0)",
		// Anchored to a line start: a bare -match 'aixfy' would
		// match a foreign exe echoing its own argv[0] path
		// (…\aixfy\aixfy.exe) in its usage line (C8R7-01).
		"$helpOut -notmatch '(?m)^\\s*aixfy(\\s|$)'",
		`throw "$exePath --help produced no output starting with 'aixfy'`,
	} {
		if !strings.Contains(verify, want) {
			t.Errorf("install.ps1 final verification (C8R7-01) is missing %q", want)
		}
	}
	if strings.Contains(verify, "& $exePath --help | Out-Null") {
		t.Error("install.ps1 final verification (C8R7-01) still discards --help output instead of checking it")
	}
}
