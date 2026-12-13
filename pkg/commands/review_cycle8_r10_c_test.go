package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Review cycle 8, round 10, area C: installer / uninstall / upgrade
// / release scripts + jar security. Each test pins one C8R10
// finding; see
// ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-r10-c.md.

// ---------------------------------------------------------------------------
// C8R10-01: tools/asm-9.11.1.jar and tools/rt.jar are gate-listed
// to 2-byte depth only and never deep-checked by doctor — a
// PK-header garbage body in either installs exit 0 with doctor
// exit 0 clean.
// ---------------------------------------------------------------------------

// TestDoctorAsmJarCorruptFails (C8R10-01, unit): an asm jar with
// an intact "PK" header but a garbage body must fail doctor's
// ASM jar check — the deep zip validation catches what the
// gate's 2-byte check passes.
func TestDoctorAsmJarCorruptFails(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "tools", "rt.jar"), "java/lang/Object.class")
	if err := os.WriteFile(filepath.Join(root, "tools", "asm-9.11.1.jar"), []byte("PK\x03\x04GARBAGEGARBAGE"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "ASM jar")
	if got.status != "fail" {
		t.Fatalf("PK-garbage asm jar: status = %q, want fail: %+v", got.status, got)
	}
	if !strings.Contains(got.detail, "asm-9.11.1.jar is not a valid jar file") {
		t.Fatalf("corrupt asm jar detail = %q, want it to name asm-9.11.1.jar as not a valid jar file: %+v", got.detail, got)
	}
}

// TestDoctorRtJarCorruptFails (C8R10-01, unit): the same shape
// for tools/rt.jar — dormant on JDK 17, but a corrupt one must
// still fail doctor rather than wait for desugar on a legacy JDK.
func TestDoctorRtJarCorruptFails(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "tools", "asm-9.11.1.jar"), "org/objectweb/asm/ClassReader.class")
	if err := os.WriteFile(filepath.Join(root, "tools", "rt.jar"), []byte("PK\x03\x04GARBAGEGARBAGE"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "rt.jar")
	if got.status != "fail" {
		t.Fatalf("PK-garbage rt.jar: status = %q, want fail: %+v", got.status, got)
	}
	if !strings.Contains(got.detail, "rt.jar is not a valid jar file") {
		t.Fatalf("corrupt rt.jar detail = %q, want it to name rt.jar as not a valid jar file: %+v", got.detail, got)
	}
}

// TestDoctorAsmRtJarsValidOk (C8R10-01, unit control): valid asm
// and rt jars pass.
func TestDoctorAsmRtJarsValidOk(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "tools", "asm-9.11.1.jar"), "org/objectweb/asm/ClassReader.class")
	makeTestJar(t, filepath.Join(root, "tools", "rt.jar"), "java/lang/Object.class")
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	for _, name := range []string{"ASM jar", "rt.jar"} {
		got := findDoctorCheck(t, d.checkToolJars(), name)
		if got.status != "ok" {
			t.Fatalf("valid %s: status = %q, want ok: %+v", name, got.status, got)
		}
	}
}

// TestDoctorAsmJarMissingFails (C8R10-01, unit): a missing asm
// jar fails — every --r8 build needs it for the strip step.
func TestDoctorAsmJarMissingFails(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "tools", "rt.jar"), "java/lang/Object.class")
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "ASM jar")
	if got.status != "fail" {
		t.Fatalf("missing asm jar: status = %q, want fail: %+v", got.status, got)
	}
	if !strings.Contains(got.detail, "missing:") {
		t.Fatalf("missing asm jar detail = %q, want it to say missing: %+v", got.detail, got)
	}
}

// TestDoctorRtJarMissingFails (C8R10-01, unit): a missing rt.jar
// fails too — the gate already requires it in a dist, so a tree
// without one is broken.
func TestDoctorRtJarMissingFails(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "tools", "asm-9.11.1.jar"), "org/objectweb/asm/ClassReader.class")
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "rt.jar")
	if got.status != "fail" {
		t.Fatalf("missing rt.jar: status = %q, want fail: %+v", got.status, got)
	}
	if !strings.Contains(got.detail, "missing:") {
		t.Fatalf("missing rt.jar detail = %q, want it to say missing: %+v", got.detail, got)
	}
}

// TestInstallShC8R10GarbageAsmJarRefusedAtGate (C8R10-01, live
// sh): a dist whose tools/asm-9.11.1.jar has an intact "PK"
// header but a garbage body must be refused by the --from-dir
// gate's deep check, before any copy happens.
func TestInstallShC8R10GarbageAsmJarRefusedAtGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	if err := os.WriteFile(filepath.Join(dist, "tools", "asm-9.11.1.jar"), []byte("PK\x03\x04GARBAGEGARBAGE"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a PK-garbage-asm-jar dist succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "has tool jars that are not valid jar files") || !strings.Contains(out, "tools/asm-9.11.1.jar") {
		t.Errorf("PK-garbage asm jar was not refused by the --from-dir gate naming it:\n%s (C8R10-01)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("PK-garbage asm-jar install still claims Verified:\n%s (C8R10-01)", out)
	}
	assertInstallTreeGone(t, installDir)
}

// TestInstallShC8R10GarbageRtJarRefusedAtGate (C8R10-01, live
// sh): the same shape for tools/rt.jar.
func TestInstallShC8R10GarbageRtJarRefusedAtGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	if err := os.WriteFile(filepath.Join(dist, "tools", "rt.jar"), []byte("PK\x03\x04GARBAGEGARBAGE"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a PK-garbage-rt.jar dist succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "has tool jars that are not valid jar files") || !strings.Contains(out, "tools/rt.jar") {
		t.Errorf("PK-garbage rt.jar was not refused by the --from-dir gate naming it:\n%s (C8R10-01)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("PK-garbage rt.jar install still claims Verified:\n%s (C8R10-01)", out)
	}
	assertInstallTreeGone(t, installDir)
}

// ---------------------------------------------------------------------------
// C8R10-02: M8R9-07's single PREVIOUS_INSTALL boolean fails on
// mixed-state install dirs — a refusal over tool-dirs-without-a-
// binary leaves the foreign binary + new icon installed, and
// over a binary-without-tool-dirs leaves the corrupt new tool
// tree under the restored binary, both times claiming "The
// previous install has been restored".
// ---------------------------------------------------------------------------

// TestInstallShC8R10MixedToolDirsOnlyRefusalRemovesBinary
// (C8R10-02 M1, live sh): an install dir holding the five tool
// dirs but no binary, installed over with a foreign-binary
// dist, must refuse at the final check AND remove the
// just-installed binary and icon — and its message must say the
// previous tool dirs were restored and the just-installed binary
// was removed, never that the previous install was restored.
func TestInstallShC8R10MixedToolDirsOnlyRefusalRemovesBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	// Seed the mixed state: the five tool dirs with markers, no
	// binary, no icon.
	for _, sub := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
		if err := os.MkdirAll(filepath.Join(installDir, sub), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(installDir, sub, "OLD-MARKER"), []byte("old"), 0644); err != nil {
			t.Fatal(err)
		}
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
		t.Fatalf("foreign-binary install over tool-dirs-only dir succeeded, want refusal at the final check:\n%s", out)
	}
	if !strings.Contains(out, "does not look like the aixfy CLI") {
		t.Errorf("foreign-binary refusal does not name the failed final check:\n%s (C8R10-02)", out)
	}
	if strings.Contains(out, "The previous install has been restored") {
		t.Errorf("mixed-state refusal claims the previous install was restored:\n%s (C8R10-02)", out)
	}
	if !strings.Contains(out, "previous tool dirs were restored") {
		t.Errorf("mixed-state refusal does not say the previous tool dirs were restored:\n%s (C8R10-02)", out)
	}
	if !strings.Contains(out, "just-installed binary was removed") {
		t.Errorf("mixed-state refusal does not say the just-installed binary was removed:\n%s (C8R10-02)", out)
	}
	// The foreign binary and the new icon must be gone; the old
	// tool dirs must be back with their markers, and no .old
	// debris may remain.
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); !os.IsNotExist(err) {
		t.Error("tool-dirs-only refusal left the foreign binary behind (C8R10-02)")
	}
	if _, err := os.Stat(filepath.Join(installDir, "icon.png")); !os.IsNotExist(err) {
		t.Error("tool-dirs-only refusal left the just-installed icon behind (C8R10-02)")
	}
	for _, sub := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
		if _, err := os.Stat(filepath.Join(installDir, sub, "OLD-MARKER")); err != nil {
			t.Errorf("tool-dirs-only refusal did not restore %s/ (OLD-MARKER missing): %v (C8R10-02)", sub, err)
		}
		if _, err := os.Stat(filepath.Join(installDir, sub+".old")); !os.IsNotExist(err) {
			t.Errorf("tool-dirs-only refusal left %s.old behind (C8R10-02)", sub)
		}
	}
}

// TestInstallShC8R10MixedBinaryOnlyRefusalRemovesToolTree
// (C8R10-02 M2, live sh): an install dir holding only the binary,
// installed over with a PK-garbage-category-check-jar dist, must
// refuse at the R-22 gate AND remove the just-installed tool tree
// and icon — and its message must say the previous binary was
// restored and the just-installed tool dirs were removed, never
// that the previous install was restored. (C8R11-01 moved the
// runtime-jar refusal to the --from-dir gate, so M2 uses the
// category-check jar — the one jar the gate does not list — to
// still reach the R-22 gate.)
func TestInstallShC8R10MixedBinaryOnlyRefusalRemovesToolTree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	// A good install first, then strip the tree down to just
	// the binary (plus removing the icon, like the M2 repro).
	good := fakeDist(t)
	out, err := runInstallShDir(t, home, good, installDir, "--no-modify-path")
	if err != nil {
		t.Fatalf("good install failed, cannot seed the mixed state:\n%s", out)
	}
	for _, sub := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
		if err := os.RemoveAll(filepath.Join(installDir, sub)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(installDir, "icon.png")); err != nil {
		t.Fatal(err)
	}
	bad := fakeDist(t)
	if err := os.WriteFile(filepath.Join(bad, "tools", "aixfy-category-check.jar"), []byte("PK\x03\x04GARBAGEGARBAGE"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err = runInstallShDir(t, home, bad, installDir, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a PK-garbage-category-check-jar dist over a binary-only dir succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "aixfy-category-check.jar is not a valid jar file") {
		t.Errorf("R-22 refusal does not show doctor's invalid category-check-jar line:\n%s (C8R10-02)", out)
	}
	if strings.Contains(out, "The previous install has been restored") {
		t.Errorf("mixed-state refusal claims the previous install was restored:\n%s (C8R10-02)", out)
	}
	if !strings.Contains(out, "previous binary was restored") {
		t.Errorf("mixed-state refusal does not say the previous binary was restored:\n%s (C8R10-02)", out)
	}
	if !strings.Contains(out, "just-installed tool dirs were removed") {
		t.Errorf("mixed-state refusal does not say the just-installed tool dirs were removed:\n%s (C8R10-02)", out)
	}
	// The old binary must be back and running, and none of the
	// refused run's tree may remain.
	helpOut, helpErr := exec.Command(filepath.Join(installDir, "aixfy"), "--help").CombinedOutput()
	if helpErr != nil || !strings.Contains(string(helpOut), "aixfy test binary") {
		t.Errorf("binary-only refusal did not restore the old binary (--help out %q, err %v) (C8R10-02)", helpOut, helpErr)
	}
	for _, sub := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
		if _, err := os.Stat(filepath.Join(installDir, sub)); !os.IsNotExist(err) {
			t.Errorf("binary-only refusal left %s/ behind (C8R10-02)", sub)
		}
		if _, err := os.Stat(filepath.Join(installDir, sub+".old")); !os.IsNotExist(err) {
			t.Errorf("binary-only refusal left %s.old behind (C8R10-02)", sub)
		}
	}
	if _, err := os.Stat(filepath.Join(installDir, "icon.png")); !os.IsNotExist(err) {
		t.Error("binary-only refusal left the just-installed icon behind (C8R10-02)")
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy.old")); !os.IsNotExist(err) {
		t.Error("binary-only refusal left aixfy.old behind (C8R10-02)")
	}
}

// TestInstallPs1C8R10GateAsmRtAndMixedRollback (C8R10-01 +
// C8R10-02, text pins): no PowerShell in this sandbox, so these
// guard the script text (the live check is the CI windows-latest
// installer job) — the same pattern as
// TestInstallPs1C8R9GateAarsAndFreshRollback. The --from-dir gate
// must deep-check tools/asm-9.11.1.jar and tools/rt.jar, and a
// refused install over a mixed-state dir must restore per
// component and say so honestly.
func TestInstallPs1C8R10GateAsmRtAndMixedRollback(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// C8R10-01 gate: the two jars get a full zip-validity check
	// on top of the 2-byte check, before any copy happens.
	// (C8R11-01 generalized this: every gate jar is deep-checked
	// now, so the asm/rt-only loop is gone — the fixed-list deep
	// branch below is its successor.)
	for _, want := range []string{
		"function Test-DeepValidJarFile {",
		`elseif (-not (Test-DeepValidJarFile $full)) { $invalidJars += "$jar (not a valid jar file)" }`,
		"$zip = [IO.Compression.ZipFile]::OpenRead($Path)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 deep jar gate (C8R10-01) is missing %q", want)
		}
	}
	fromDirIdx := strings.Index(text, "if ($FromDir) {")
	if fromDirIdx < 0 {
		t.Fatal("install.ps1 has no if ($FromDir) block")
	}
	fromDirEnd := strings.Index(text[fromDirIdx:], "} else {")
	if fromDirEnd < 0 {
		t.Fatal("install.ps1 FromDir block has no closing else")
	}
	fromDir := text[fromDirIdx : fromDirIdx+fromDirEnd]
	deepIdx := strings.Index(fromDir, "Test-DeepValidJarFile $full")
	copyIdx := strings.Index(fromDir, "Copy-Item -LiteralPath $exe")
	if deepIdx < 0 || copyIdx < 0 || deepIdx > copyIdx {
		t.Error("install.ps1 --from-dir deep gate must sit before the copy (C8R10-01)")
	}

	// C8R10-02 rollback: Restore-Install restores or removes
	// per component, decided by the swap-time flags (not the
	// .old files), so the trap's second call cannot mistake the
	// restored install for a fresh one. (C8R11-02: a dir counts
	// as this run's when it is in either list, so a dir whose
	// swap failed is restored from .old instead of stranded.)
	for _, want := range []string{
		"if (($script:SwappedToolDirs -notcontains $sub) -and ($script:BackedUpToolDirs -notcontains $sub)) { continue }",
		"if ($script:BackedUpToolDirs -contains $sub) {",
		"if ($script:PreviousBinary) {",
		"elseif ($script:SwapStarted) {",
		"$script:PreviousBinary = $true",
		"$script:PreviousToolDirs = $true",
		"$script:SwappedToolDirs += $sub",
		"$script:BackedUpToolDirs += $sub",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 mixed-state rollback (C8R10-02) is missing %q", want)
		}
	}
	if strings.Contains(text, "Remove-FreshInstall") || strings.Contains(text, "PreviousInstall") {
		t.Error("install.ps1 still references the removed single-flag rollback (C8R10-02)")
	}

	// C8R10-02 messages: the refusal wording names the
	// per-component outcome in all four states.
	for _, want := range []string{
		`return "The previous install has been restored; $NextSteps"`,
		`return "There was no previous install to restore; the incomplete install has been removed. $NextSteps"`,
		`return "The previous binary was restored and the just-installed tool dirs were removed; $NextSteps"`,
		`return "The previous tool dirs were restored and the just-installed binary was removed; $NextSteps"`,
		`if ($script:PreviousBinary) { return "the previous binary was restored and the just-installed tool dirs were removed" }`,
		`return "the previous tool dirs were restored and the just-installed binary was removed"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 mixed-state refusal wording (C8R10-02) is missing %q", want)
		}
	}

	// The doctor side of C8R10-01 is the same Go binary on every
	// OS, so its pins are the checkToolJars unit tests above --
	// no .ps1 text pins for them.
}
