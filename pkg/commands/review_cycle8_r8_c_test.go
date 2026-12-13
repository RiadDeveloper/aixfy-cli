package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Review cycle 8, round 8, area C: installer / uninstall / upgrade
// / release scripts + jar security. Each test pins one C8R8
// finding; see
// ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-r8-c.md.

// ---------------------------------------------------------------------------
// C8R8-02: corrupt jars pass the --from-dir gate and the R-22 gate
// and install with exit 0 — the gate checked existence only, and
// doctor's "is not a valid jar file" ✗ lines carry no
// "jar security:" prefix, so neither filter fired.
// ---------------------------------------------------------------------------

// TestInstallShC8R8ZeroByteProcessorJarRefused (C8R8-02, live sh):
// a dist whose processor jar is zero bytes (an interrupted copy)
// must be refused by the --from-dir gate — the gate used to
// check existence only, so the install "succeeded" and only
// failed later at the first build. Nothing must be installed.
func TestInstallShC8R8ZeroByteProcessorJarRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	if err := os.WriteFile(filepath.Join(dist, "tools", "aixfy-processor.jar"), []byte{}, 0644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a zero-byte-processor-jar dist succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "not valid jar") {
		t.Errorf("zero-byte-jar refusal does not name the invalid jar:\n%s (C8R8-02)", out)
	}
	if !strings.Contains(out, "tools/aixfy-processor.jar") {
		t.Errorf("zero-byte-jar refusal does not name the jar path:\n%s (C8R8-02)", out)
	}
	if strings.Contains(out, "Installed AIXFY") || strings.Contains(out, "Verified:") {
		t.Errorf("zero-byte-jar refusal still claims success:\n%s (C8R8-02)", out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); !os.IsNotExist(err) {
		t.Error("zero-byte-jar install left a binary behind (C8R8-02)")
	}
}

// TestInstallShC8R8GarbageDesugarJarRefused (C8R8-02, live sh):
// a dist whose desugar jar holds garbage text (not just zero
// bytes) must be refused the same way — this is not a
// zero-byte-only hole, any corrupt content passes the old gate.
func TestInstallShC8R8GarbageDesugarJarRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	if err := os.WriteFile(filepath.Join(dist, "tools", "aixfy-desugar.jar"), []byte("this is not a jar file\n"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a garbage-desugar-jar dist succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "not valid jar") || !strings.Contains(out, "tools/aixfy-desugar.jar") {
		t.Errorf("garbage-jar refusal does not name the invalid jar:\n%s (C8R8-02)", out)
	}
	if strings.Contains(out, "Installed AIXFY") || strings.Contains(out, "Verified:") {
		t.Errorf("garbage-jar refusal still claims success:\n%s (C8R8-02)", out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); !os.IsNotExist(err) {
		t.Error("garbage-jar install left a binary behind (C8R8-02)")
	}
}

// TestInstallShC8R8ZeroByteRuntimeJarRefused (C8R8-02, live sh):
// a dist whose runtime/AndroidRuntime.jar is zero bytes must be
// refused by the --from-dir gate — the gate validity-checks every
// runtime/ jar, and doctor now deep-checks them too (C8R9-01),
// so a header-intact body-corrupt runtime jar is refused by the
// R-22 gate instead.
func TestInstallShC8R8ZeroByteRuntimeJarRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	if err := os.WriteFile(filepath.Join(dist, "runtime", "AndroidRuntime.jar"), []byte{}, 0644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a zero-byte-runtime-jar dist succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "not valid jar") || !strings.Contains(out, "runtime/AndroidRuntime.jar") {
		t.Errorf("zero-byte-runtime-jar refusal does not name the invalid jar:\n%s (C8R8-02)", out)
	}
	if strings.Contains(out, "Installed AIXFY") || strings.Contains(out, "Verified:") {
		t.Errorf("zero-byte-runtime-jar refusal still claims success:\n%s (C8R8-02)", out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); !os.IsNotExist(err) {
		t.Error("zero-byte-runtime-jar install left a binary behind (C8R8-02)")
	}
}

// TestInstallShC8R8InvalidCategoryCheckJarRefusedByR22Gate
// (C8R8-02, live sh): a dist whose category-check jar is garbage
// must be refused by the R-22 gate, not the --from-dir gate —
// the category-check jar is the one jar doctor validity-checks
// that the --from-dir gate does not list, so it is the live pin
// for the R-22 gate's invalid-jar filter (the fake doctor
// reports it the way the real doctor does). Installed over a
// good install, the refusal must also restore the previous
// working install (the R-22 path already rolled back; this pins
// that the new filter refuses the same way).
func TestInstallShC8R8InvalidCategoryCheckJarRefusedByR22Gate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	good := fakeDist(t)
	if out, err := runInstallSh(t, home, good, "--no-modify-path"); err != nil {
		t.Fatalf("good install failed: %v\n%s", err, out)
	}

	dist := fakeDist(t)
	if err := os.WriteFile(filepath.Join(dist, "tools", "aixfy-category-check.jar"), []byte("this is not a jar file\n"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallShDir(t, home, dist, installDir, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a garbage-category-check-jar dist succeeded, want refusal:\n%s", out)
	}
	// The refusal must come from the R-22 gate (doctor's line),
	// not the --from-dir gate.
	if strings.Contains(out, "has tool jars that are not valid jar files") {
		t.Errorf("category-check-jar install was refused by the --from-dir gate, want the R-22 gate to catch it:\n%s (C8R8-02)", out)
	}
	if !strings.Contains(out, "Category-check jar") || !strings.Contains(out, "is not a valid jar file") {
		t.Errorf("R-22 refusal does not show doctor's invalid-jar line:\n%s (C8R8-02)", out)
	}
	if !strings.Contains(out, "previous install has been restored") {
		t.Errorf("R-22 refusal does not promise the restore:\n%s (C8R8-02)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("garbage-category-check-jar install still claims Verified:\n%s (C8R8-02)", out)
	}
	// The previous working install must be back: the good
	// binary runs, and no rollback backup is left behind.
	restoredHelp := exec.Command(filepath.Join(installDir, "aixfy"), "--help")
	restoredOut, err := restoredHelp.Output()
	if err != nil {
		t.Fatalf("restored binary does not run --help: %v", err)
	}
	if !strings.Contains(string(restoredOut), "aixfy test binary") {
		t.Errorf("R-22 refusal did not restore the previous binary: --help is now %q (C8R8-02)", restoredOut)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy.old")); !os.IsNotExist(err) {
		t.Error("R-22 refusal left aixfy.old behind instead of restoring from it (C8R8-02)")
	}
}

// TestInstallShC8R8CompleteDistStillInstalls (C8R8-02 control,
// live sh): an unmodified fake dist still installs fine — the
// validity gate must refuse only corrupt jars, not a complete
// dist. (Guards the fakeDist minimal-zip change: if the fixture
// jars stopped being valid zips, this fails at the gate.)
func TestInstallShC8R8CompleteDistStillInstalls(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err != nil {
		t.Fatalf("install from a complete dist failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Verified:") {
		t.Errorf("complete-dist install does not print Verified:\n%s (C8R8-02)", out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); err != nil {
		t.Fatalf("complete-dist install left no binary: %v", err)
	}
}

// ---------------------------------------------------------------------------
// C8R8-01: a final-verification refusal destroys the previous
// working install — the .old backups were deleted after the R-22
// gate passed but before the final --help check, and the refusal
// never rolled back.
// ---------------------------------------------------------------------------

// TestInstallShC8R8ForeignBinaryOverGoodInstallRestores
// (C8R8-01, live sh): a good install, then a foreign-binary
// (/usr/bin/true) install over the same dir, must refuse at the final
// check AND restore the previous working install — the old
// binary and tool tree come back from the .old backups, and no
// .old backup is left behind.
func TestInstallShC8R8ForeignBinaryOverGoodInstallRestores(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	good := fakeDist(t)
	if out, err := runInstallSh(t, home, good, "--no-modify-path"); err != nil {
		t.Fatalf("good install failed: %v\n%s", err, out)
	}
	goodHelp := exec.Command(filepath.Join(installDir, "aixfy"), "--help")
	goodOut, err := goodHelp.Output()
	if err != nil {
		t.Fatalf("good install's binary does not run --help: %v", err)
	}
	if !strings.Contains(string(goodOut), "aixfy test binary") {
		t.Fatalf("good install's binary --help is not the fake CLI:\n%s", goodOut)
	}

	foreign := fakeDist(t)
	trueBin, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, "aixfy"), trueBin, 0755); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallShDir(t, home, foreign, installDir, "--no-modify-path")
	if err == nil {
		t.Fatalf("foreign-binary install over a good install succeeded, want refusal at the final check:\n%s", out)
	}
	if !strings.Contains(out, "does not look like the aixfy CLI") {
		t.Errorf("foreign-binary refusal does not name the failed final check:\n%s (C8R8-01)", out)
	}
	// The previous working install must be back, not the foreign
	// binary — and no rollback backup left behind.
	restoredHelp := exec.Command(filepath.Join(installDir, "aixfy"), "--help")
	restoredOut, err := restoredHelp.Output()
	if err != nil {
		t.Fatalf("restored binary does not run --help: %v", err)
	}
	if string(restoredOut) != string(goodOut) {
		t.Errorf("final-check refusal did not restore the previous binary: --help is now %q, want %q (C8R8-01)", restoredOut, goodOut)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy.old")); !os.IsNotExist(err) {
		t.Error("final-check refusal left aixfy.old behind instead of restoring from it (C8R8-01)")
	}
	for _, sub := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
		if _, err := os.Stat(filepath.Join(installDir, sub+".old")); !os.IsNotExist(err) {
			t.Errorf("final-check refusal left %s.old behind instead of restoring from it (C8R8-01)", sub)
		}
	}
	// The restored tool tree is the good one, not the foreign
	// dist's: the processor jar is the good dist's valid zip.
	restoredJar, err := os.ReadFile(filepath.Join(installDir, "tools", "aixfy-processor.jar"))
	if err != nil {
		t.Fatalf("restored install has no processor jar: %v", err)
	}
	if string(restoredJar) != string(minimalZip) {
		t.Errorf("restored processor jar is not the good dist's jar (C8R8-01)")
	}
}

// TestInstallPs1C8R8GateR22AndRollback (C8R8-01 + C8R8-02, text
// pins): no PowerShell in this sandbox, so these guard the
// script text (the live check is the CI windows-latest installer
// job) — the same pattern as
// TestInstallPs1C8R7FromDirGateAndFinalCheck. The --from-dir gate
// must validity-check every smoke-test jar, the R-22 gate must
// refuse on doctor's invalid-jar lines, and the .old backups
// must only be deleted after the final verification passes.
func TestInstallPs1C8R8GateR22AndRollback(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// C8R8-02 gate: the validity helper exists and the gate uses
	// it on the fixed list and on every glob-matched jar.
	for _, want := range []string{
		"function Test-ValidJarFile {",
		"if (-not $item -or $item.Length -eq 0) { return $false }",
		"$bytes[0] -eq 0x50 -and $bytes[1] -eq 0x4B",
		"$invalidJars = @()",
		"elseif (-not (Test-ValidJarFile $full)) { $invalidJars += \"$jar (not a valid jar file)\" }",
		"elseif (-not (Test-ValidJarFile $j.FullName)) { $invalidJars += \"runtime/$($j.Name) (not a valid jar file)\" }",
		`throw "Tool jars under $FromDir are not valid jar files:`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 --from-dir jar-validity gate (C8R8-02) is missing %q", want)
		}
	}
	// The gate sits before the copy, so a corrupt jar is refused
	// before anything lands.
	fromDirIdx := strings.Index(text, "if ($FromDir) {")
	if fromDirIdx < 0 {
		t.Fatal("install.ps1 has no if ($FromDir) block")
	}
	fromDirEnd := strings.Index(text[fromDirIdx:], "} else {")
	if fromDirEnd < 0 {
		t.Fatal("install.ps1 FromDir block has no closing else")
	}
	fromDir := text[fromDirIdx : fromDirIdx+fromDirEnd]
	gateIdx := strings.Index(fromDir, "$invalidJars = @()")
	copyIdx := strings.Index(fromDir, "Copy-Item -LiteralPath $exe")
	if gateIdx < 0 || copyIdx < 0 || gateIdx > copyIdx {
		t.Error("install.ps1 --from-dir jar-validity gate must sit before the copy (C8R8-02)")
	}

	// C8R8-02 R-22 gate: doctor's invalid-jar fail lines refuse
	// the install with a rollback, scoped to that phrase (not a
	// blanket refuse-on-any-fail, which would break the
	// no-JDK-yet install).
	for _, want := range []string{
		`$failedInvalidJar = ($doctorOut -split "` + "`n" + `") | Where-Object { ($_ -match $failMark) -and ($_ -match "is not a valid jar") }`,
		`throw "The installed tool tree contains a jar that is not a valid jar file:`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 R-22 invalid-jar filter (C8R8-02) is missing %q", want)
		}
	}
	r22Idx := strings.Index(text, "$failedInvalidJar = ")
	if r22Idx < 0 {
		t.Fatal("install.ps1 has no $failedInvalidJar filter")
	}
	if !strings.Contains(text[r22Idx:r22Idx+600], "Restore-Install") {
		t.Error("install.ps1 R-22 invalid-jar refusal (C8R8-02) must call Restore-Install")
	}

	// C8R8-01: the .old backups are deleted only after the final
	// verification passes — the deletion must sit after the
	// "Verified: runs" line, not right after the R-22 gate.
	verifyIdx := strings.Index(text, `Write-Host "Verified: $exePath runs."`)
	if verifyIdx < 0 {
		t.Fatal("install.ps1 has no final-verification success line")
	}
	deleteIdx := strings.Index(text, `Remove-Item -LiteralPath (Join-Path $InstallDir "aixfy.exe.old")`)
	if deleteIdx < 0 {
		t.Fatal("install.ps1 has no aixfy.exe.old deletion")
	}
	if deleteIdx < verifyIdx {
		t.Error("install.ps1 deletes the .old backups before the final verification (C8R8-01) — a final-check refusal would destroy the previous install")
	}
	// And the file-level trap still restores on a final-check
	// throw, now that the backups survive to that point.
	trapIdx := strings.Index(text, "trap {")
	if trapIdx < 0 {
		t.Fatal("install.ps1 has no file-level trap")
	}
	trapEnd := strings.Index(text[trapIdx:], "}\n")
	if trapEnd < 0 {
		t.Fatal("install.ps1 trap block has no end")
	}
	if !strings.Contains(text[trapIdx:trapIdx+trapEnd], "Restore-Install") {
		t.Error("install.ps1 file-level trap (C8R8-01) must call Restore-Install so a final-check throw rolls back")
	}
}
