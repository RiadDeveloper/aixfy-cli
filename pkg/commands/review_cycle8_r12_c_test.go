package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Review cycle 8, round 12, area C: installer / uninstall / upgrade
// / release scripts + jar security. Each test pins one C8R12
// finding; see
// ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-r12-c.md
// and findings-cycle-8-r12-d.md ("Note for routing" paragraph).

// ---------------------------------------------------------------------------
// C8R12-01: an LFS-pointer jar installs with exit 0 when it is one
// of the three jars the --from-dir gate does not list — doctor
// fails it, but the fail line matches neither R-22 filter.
// ---------------------------------------------------------------------------

// lfsPointerBytes is a real Git LFS pointer file: the 3-line text
// git-lfs writes in place of the real file ("version
// https://git-lfs.github.com/spec/v1" + oid + size). The real
// doctor's isLFSpointerFile matches on the first line, so this is
// the shape the R-22 LFS-pointer filter must refuse on.
func lfsPointerBytes() []byte {
	return []byte("version https://git-lfs.github.com/spec/v1\n" +
		"oid sha256:4d7a214614ab2935c943f9e0ff69d22eadbb8f7f8be3a526c8e78f42c9f4c0c0\n" +
		"size 12345\n")
}

// lfsPointerDist returns a fake dist with exactly one jar replaced
// by an LFS pointer file. The pointer is not a zip at all, so the
// --from-dir gate (which never lists these three jars) passes it
// and only the R-22 gate can refuse it — on the fake doctor's
// LFS-pointer line, which mirrors the real doctor's checkJarFile
// (pointer checked first, before the zip check).
func lfsPointerDist(t *testing.T, jar string) string {
	t.Helper()
	dist := fakeDist(t)
	p := filepath.Join(dist, filepath.FromSlash(jar))
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, lfsPointerBytes(), 0644); err != nil {
		t.Fatal(err)
	}
	return dist
}

// TestInstallShC8R12LfsPointerCategoryCheckRefusedByR22Gate
// (C8R12-01, live sh): a dist whose tools/aixfy-category-check.jar
// is an LFS pointer must be refused by the R-22 gate on doctor's
// LFS-pointer line — not installed with exit 0, and not refused
// by the --from-dir gate either (the gate does not list the jar,
// so the R-22 filter is the catcher being pinned here).
func TestInstallShC8R12LfsPointerCategoryCheckRefusedByR22Gate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()

	dist := lfsPointerDist(t, "tools/aixfy-category-check.jar")
	installDir := filepath.Join(home, ".aixfy")
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from an LFS-pointer-category-check-jar dist succeeded, want refusal:\n%s", out)
	}
	if strings.Contains(out, "has tool jars that are not valid jar files") {
		t.Errorf("LFS-pointer category-check jar was refused by the --from-dir gate, want the R-22 gate to catch it:\n%s (C8R12-01)", out)
	}
	if !strings.Contains(out, "aixfy-category-check.jar is a Git LFS pointer") {
		t.Errorf("R-22 refusal does not show doctor's LFS-pointer category-check-jar line:\n%s (C8R12-01)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("LFS-pointer category-check-jar install still claims Verified:\n%s (C8R12-01)", out)
	}
	if !strings.Contains(out, "no previous install to restore") {
		t.Errorf("fresh-install refusal does not say there was nothing to restore:\n%s (M8R9-07)", out)
	}
	assertInstallTreeGone(t, installDir)
}

// TestInstallShC8R12LfsPointerDesugarLibsRefusedByR22Gate
// (C8R12-01, live sh): the same shape for
// tools/desugar_jdk_libs-2.1.5.jar.
func TestInstallShC8R12LfsPointerDesugarLibsRefusedByR22Gate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()

	dist := lfsPointerDist(t, "tools/desugar_jdk_libs-2.1.5.jar")
	installDir := filepath.Join(home, ".aixfy")
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from an LFS-pointer-desugar-libs-jar dist succeeded, want refusal:\n%s", out)
	}
	if strings.Contains(out, "has tool jars that are not valid jar files") {
		t.Errorf("LFS-pointer desugar-libs jar was refused by the --from-dir gate, want the R-22 gate to catch it:\n%s (C8R12-01)", out)
	}
	if !strings.Contains(out, "desugar_jdk_libs-2.1.5.jar is a Git LFS pointer") {
		t.Errorf("R-22 refusal does not show doctor's LFS-pointer desugar-libs-jar line:\n%s (C8R12-01)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("LFS-pointer desugar-libs-jar install still claims Verified:\n%s (C8R12-01)", out)
	}
	assertInstallTreeGone(t, installDir)
}

// TestInstallShC8R12LfsPointerDesugarConfigRefusedByR22Gate
// (C8R12-01, live sh): the same shape for
// tools/desugar_jdk_libs_configuration-2.1.5.jar.
func TestInstallShC8R12LfsPointerDesugarConfigRefusedByR22Gate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()

	dist := lfsPointerDist(t, "tools/desugar_jdk_libs_configuration-2.1.5.jar")
	installDir := filepath.Join(home, ".aixfy")
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from an LFS-pointer-desugar-config-jar dist succeeded, want refusal:\n%s", out)
	}
	if strings.Contains(out, "has tool jars that are not valid jar files") {
		t.Errorf("LFS-pointer desugar-config jar was refused by the --from-dir gate, want the R-22 gate to catch it:\n%s (C8R12-01)", out)
	}
	if !strings.Contains(out, "desugar_jdk_libs_configuration-2.1.5.jar is a Git LFS pointer") {
		t.Errorf("R-22 refusal does not show doctor's LFS-pointer desugar-config-jar line:\n%s (C8R12-01)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("LFS-pointer desugar-config-jar install still claims Verified:\n%s (C8R12-01)", out)
	}
	assertInstallTreeGone(t, installDir)
}

// TestInstallShC8R12ValidCategoryCheckAndDesugarJarsInstall
// (C8R12-01, live sh, control): the three jars as valid zips must
// still install with exit 0 — the new LFS-pointer filter must not
// false-positive on real jars.
func TestInstallShC8R12ValidCategoryCheckAndDesugarJarsInstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()

	dist := fakeDist(t)
	for _, jar := range []string{
		"tools/aixfy-category-check.jar",
		"tools/desugar_jdk_libs-2.1.5.jar",
		"tools/desugar_jdk_libs_configuration-2.1.5.jar",
	} {
		p := filepath.Join(dist, filepath.FromSlash(jar))
		if err := os.WriteFile(p, minimalZip, 0644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err != nil {
		t.Fatalf("install from a valid-category-check-and-desugar-jar dist failed, want success:\n%s", out)
	}
	if !strings.Contains(out, "Verified") {
		t.Errorf("valid-jar install has no verification line:\n%s (C8R12-01)", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".aixfy", "aixfy")); err != nil {
		t.Errorf("binary was not installed from a valid-jar dist: %v (C8R12-01)", err)
	}
}

// ---------------------------------------------------------------------------
// C8R12-02: the ps1 tool-dir swap-failure rethrows the raw
// Move-Item error without naming the rollback outcome, while the
// sh half names it via _rollback_action — Get-RollbackPhrase
// exists in ps1 but is used only at the manifest swap failure.
// ---------------------------------------------------------------------------

// TestInstallPs1C8R12LfsPointerFilterAndSwapRollbackPhrase
// (C8R12-01 + C8R12-02, text pins): no PowerShell in this sandbox,
// so these guard the script text (the live check is the CI
// windows-latest installer job) — the same pattern as
// TestInstallPs1C8R11DeepGateAndSwapRollback. The R-22 gate must
// refuse on a fail-mark "is a Git LFS pointer" doctor line, and
// the tool-dir swap failure must throw with Get-RollbackPhrase
// naming the rollback outcome, like the sh half's
// _rollback_action message.
func TestInstallPs1C8R12LfsPointerFilterAndSwapRollbackPhrase(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// C8R12-01 R-22 LFS-pointer filter: a fail-mark line reading
	// "is a Git LFS pointer" refuses with a rollback, the same
	// shape as the invalid-jar filter above it.
	for _, want := range []string{
		`$failedLfsPointer = ($doctorOut -split "` + "`n" + `") | Where-Object { ($_ -match $failMark) -and ($_ -match "is a Git LFS pointer") }`,
		"if ($failedLfsPointer) {",
		`throw "The installed tool tree contains a jar that is a Git LFS pointer, not the real jar:`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 R-22 LFS-pointer filter (C8R12-01) is missing %q", want)
		}
	}
	lfsIdx := strings.Index(text, "$failedLfsPointer = ")
	if lfsIdx < 0 {
		t.Fatal("install.ps1 has no $failedLfsPointer filter")
	}
	if !strings.Contains(text[lfsIdx:lfsIdx+600], "Restore-Install") {
		t.Error("install.ps1 R-22 LFS-pointer refusal (C8R12-01) must call Restore-Install")
	}
	// The filter sits after the invalid-jar filter and before the
	// warn-mark jar-security filter, so a pointer line cannot fall
	// through to the manifest check below.
	invalidIdx := strings.Index(text, "$failedInvalidJar = ")
	warnIdx := strings.Index(text, "$warnManifest = ")
	if invalidIdx < 0 || warnIdx < 0 || !(invalidIdx < lfsIdx && lfsIdx < warnIdx) {
		t.Error("install.ps1 R-22 LFS-pointer filter (C8R12-01) must sit between the invalid-jar filter and the warn-mark filter")
	}

	// C8R12-02 tool-dir swap failure: the Move-Item $newTarget
	// $target catch must throw with Get-RollbackPhrase, not
	// rethrow the raw Move-Item error.
	swapIdx := strings.Index(text, "Move-Item -LiteralPath $newTarget $target")
	if swapIdx < 0 {
		t.Fatal("install.ps1 has no tool-dir swap Move-Item")
	}
	swappedIdx := strings.Index(text[swapIdx:], "$script:SwappedToolDirs += $sub")
	if swappedIdx < 0 {
		t.Fatal("install.ps1 tool-dir swap block has no SwappedToolDirs record")
	}
	swapCatch := text[swapIdx : swapIdx+swappedIdx]
	if !strings.Contains(swapCatch, "$(Get-RollbackPhrase)") {
		t.Error("install.ps1 tool-dir swap failure (C8R12-02) does not use Get-RollbackPhrase")
	}
	if !strings.Contains(swapCatch, `throw "Failed to install $sub/ -- $(Get-RollbackPhrase). ($($_.Exception.Message))"`) {
		t.Error("install.ps1 tool-dir swap failure (C8R12-02) does not throw the rollback outcome with the Move-Item error")
	}
	if strings.Contains(swapCatch, "\n            throw\n") {
		t.Error("install.ps1 tool-dir swap failure (C8R12-02) still rethrows the raw Move-Item error")
	}

	// The fake doctor half lives in installer_test.go: it must
	// emit the LFS-pointer line for a pointer category-check /
	// desugar jar, and must check the pointer BEFORE the zip
	// check, the way the real doctor's checkJarFile does — or
	// the live sh pins above would pass vacuously on the
	// invalid-jar line.
	fake, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "pkg", "commands", "installer_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	fakeText := string(fake)
	for _, want := range []string{
		"aixfy-category-check.jar is a Git LFS pointer, not the real jar",
		"desugar_jdk_libs-2.1.5.jar is a Git LFS pointer, not the real jar",
		"desugar_jdk_libs_configuration-2.1.5.jar is a Git LFS pointer, not the real jar",
		"version https://git-lfs.github.com/spec/v1",
	} {
		if !strings.Contains(fakeText, want) {
			t.Errorf("fake doctor LFS-pointer line (C8R12-01) is missing %q", want)
		}
	}
	lfsFakeIdx := strings.Index(fakeText, "is a Git LFS pointer, not the real jar")
	invalidFakeIdx := strings.Index(fakeText, "aixfy-category-check.jar is not a valid jar file")
	if lfsFakeIdx < 0 || invalidFakeIdx < 0 || lfsFakeIdx > invalidFakeIdx {
		t.Error("fake doctor must check the LFS pointer before the invalid-jar check (C8R12-01)")
	}
}
