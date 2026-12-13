package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Review cycle 8, round 9, area C: installer / uninstall / upgrade
// / release scripts + jar security. Each test pins one C8R9
// finding; see
// ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-r9-c.md
// and matrix-cycle-8-r9.md (M8R9-07).

// ---------------------------------------------------------------------------
// C8R9-01: doctor still validity-checks no runtime/ jar — a
// header-intact but body-corrupt runtime jar installs with exit 0
// (the --from-dir gate checks only the 2-byte "PK" prefix; doctor
// never looks).
// ---------------------------------------------------------------------------

// TestDoctorRuntimeJarsCorruptFails (C8R9-01, unit): a runtime
// jar with an intact "PK" header but a garbage body must fail
// doctor's Runtime jars check — the deep zip validation catches
// what the gate's 2-byte check passes.
func TestDoctorRuntimeJarsCorruptFails(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "runtime", "AndroidRuntime.jar"), "com/example/Runtime.class")
	if err := os.WriteFile(filepath.Join(root, "runtime", "kawa.jar"), []byte("PK\x03\x04GARBAGEGARBAGE"), 0644); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "Runtime jars")
	if got.status != "fail" {
		t.Fatalf("PK-garbage runtime jar: status = %q, want fail: %+v", got.status, got)
	}
	if !strings.Contains(got.detail, "kawa.jar is not a valid jar file") {
		t.Fatalf("corrupt runtime jar detail = %q, want it to name kawa.jar as not a valid jar file: %+v", got.detail, got)
	}
}

// TestDoctorRuntimeJarsValidOk (C8R9-01, unit control): valid
// runtime jars pass, and the check reports the count.
func TestDoctorRuntimeJarsValidOk(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "runtime", "AndroidRuntime.jar"), "com/example/Runtime.class")
	makeTestJar(t, filepath.Join(root, "runtime", "kawa.jar"), "gnu/mapping/Procedure.class")
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "Runtime jars")
	if got.status != "ok" {
		t.Fatalf("valid runtime jars: status = %q, want ok: %+v", got.status, got)
	}
	if got.detail != "2 jar(s)" {
		t.Fatalf("valid runtime jars detail = %q, want %q", got.detail, "2 jar(s)")
	}
}

// TestDoctorRuntimeJarsNoneFoundFails (C8R9-01, unit): an empty
// runtime/ dir fails — every build needs these jars.
func TestDoctorRuntimeJarsNoneFoundFails(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "runtime"), 0755); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "Runtime jars")
	if got.status != "fail" {
		t.Fatalf("empty runtime/ dir: status = %q, want fail: %+v", got.status, got)
	}
	if got.detail != "none found" {
		t.Fatalf("empty runtime/ dir detail = %q, want %q", got.detail, "none found")
	}
}

// TestInstallShC8R9PkgGarbageRuntimeJarRefusedByR22Gate
// (C8R9-01, live sh): a dist whose runtime/kawa.jar has an
// intact "PK" header but a garbage body must be refused —
// originally by the R-22 gate, since the --from-dir gate's
// 2-byte check passed it. (C8R11-01 generalized the gate's deep
// check to every gate jar, so the gate refuses it now, before any
// copy happens; the R-22 backstop for a jar the gate does not
// list is pinned by TestInstallShC8R11CrcCorruptCategoryCheck-
// RefusedByR22Gate.) A fresh install refused there must leave
// nothing behind and must not claim a previous install was
// restored (M8R9-07).
func TestInstallShC8R9PkgGarbageRuntimeJarRefusedByR22Gate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	if err := os.WriteFile(filepath.Join(dist, "runtime", "kawa.jar"), []byte("PK\x03\x04GARBAGEGARBAGE"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a PK-garbage-runtime-jar dist succeeded, want refusal:\n%s", out)
	}
	// The refusal comes from the --from-dir gate now (C8R11-01):
	// the deep check fails on the garbage body before any copy.
	if !strings.Contains(out, "has tool jars that are not valid jar files") || !strings.Contains(out, "runtime/kawa.jar") {
		t.Errorf("PK-garbage runtime jar was not refused by the --from-dir gate naming it:\n%s (C8R9-01 / C8R11-01)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("PK-garbage runtime-jar install still claims Verified:\n%s (C8R9-01)", out)
	}
	// Fresh install: nothing was ever installed, so nothing may
	// be left behind and the message must not claim a restore
	// (M8R9-07). (A pre-swap gate refusal prints no refusal
	// tail — there is nothing to restore — so only the absence
	// of a restore claim is asserted here.)
	if strings.Contains(out, "previous install has been restored") {
		t.Errorf("fresh-install refusal claims a previous install was restored:\n%s (M8R9-07)", out)
	}
	assertInstallTreeGone(t, installDir)
}

// assertInstallTreeGone fails when a refused fresh install left
// any of the installed tree behind: the binary, the five tool
// dirs, the shipped icon, or a rollback backup.
func assertInstallTreeGone(t *testing.T, installDir string) {
	t.Helper()
	for _, name := range []string{"aixfy", "platform", "runtime", "compilers", "optimizers", "tools", "icon.png", "aixfy.old", ".aixfy-tools-manifest.json", ".aixfy-tools-manifest.json.sig"} {
		if _, err := os.Stat(filepath.Join(installDir, name)); !os.IsNotExist(err) {
			t.Errorf("refused fresh install left %s behind (M8R9-07)", name)
		}
	}
}

// ---------------------------------------------------------------------------
// C8R9-02: tools/apk-aars/*.aar is checked by neither the
// --from-dir gate nor doctor — a corrupt bundled AAR installs
// with exit 0 and fails only later, loudly, at `aixfy apk` time.
// ---------------------------------------------------------------------------

// TestDoctorBundledAarsCorruptFails (C8R9-02, unit): a bundled
// AAR with an intact "PK" header but a garbage body must fail
// doctor's Bundled AARs check.
func TestDoctorBundledAarsCorruptFails(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "tools", "apk-aars", "appcompat-1.6.1.aar"), "AndroidManifest.xml")
	if err := os.WriteFile(filepath.Join(root, "tools", "apk-aars", "core-1.9.0.aar"), []byte("PK\x03\x04GARBAGEGARBAGE"), 0644); err != nil {
		t.Fatal(err)
	}
	// A bare tools/ dir alone does not mark root as a tool tree.
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "Bundled AARs")
	if got.status != "fail" {
		t.Fatalf("PK-garbage bundled AAR: status = %q, want fail: %+v", got.status, got)
	}
	if !strings.Contains(got.detail, "core-1.9.0.aar is not a valid jar file") {
		t.Fatalf("corrupt bundled AAR detail = %q, want it to name core-1.9.0.aar as not a valid jar file: %+v", got.detail, got)
	}
}

// TestDoctorBundledAarsValidOk (C8R9-02, unit control): valid
// bundled AARs pass, and the check reports the count.
func TestDoctorBundledAarsValidOk(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "tools", "apk-aars", "core-1.9.0.aar"), "AndroidManifest.xml")
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "Bundled AARs")
	if got.status != "ok" {
		t.Fatalf("valid bundled AARs: status = %q, want ok: %+v", got.status, got)
	}
	if got.detail != "1 AAR(s)" {
		t.Fatalf("valid bundled AARs detail = %q, want %q", got.detail, "1 AAR(s)")
	}
}

// TestDoctorBundledAarsMissingWarns (C8R9-02, unit): a missing
// apk-aars/ dir only warns — extension builds never touch these
// files, so a missing AAR must not fail doctor the way a missing
// runtime jar does.
func TestDoctorBundledAarsMissingWarns(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "Bundled AARs")
	if got.status != "warn" {
		t.Fatalf("missing apk-aars/ dir: status = %q, want warn: %+v", got.status, got)
	}
}

// TestInstallShC8R9ZeroByteBundledAarRefused (C8R9-02, live sh):
// a dist whose bundled AAR is zero bytes must be refused by the
// --from-dir gate — the gate validity-checks every AAR the
// directory holds. Nothing must be installed.
func TestInstallShC8R9ZeroByteBundledAarRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	if err := os.WriteFile(filepath.Join(dist, "tools", "apk-aars", "core-1.9.0.aar"), []byte{}, 0644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a zero-byte-AAR dist succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "not valid jar") || !strings.Contains(out, "tools/apk-aars/core-1.9.0.aar") {
		t.Errorf("zero-byte-AAR refusal does not name the invalid AAR:\n%s (C8R9-02)", out)
	}
	if strings.Contains(out, "Installed AIXFY") || strings.Contains(out, "Verified:") {
		t.Errorf("zero-byte-AAR refusal still claims success:\n%s (C8R9-02)", out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); !os.IsNotExist(err) {
		t.Error("zero-byte-AAR install left a binary behind (C8R9-02)")
	}
}

// TestInstallShC8R9PkgGarbageBundledAarRefusedByR22Gate
// (C8R9-02, live sh): a dist whose bundled AAR has an intact
// "PK" header but a garbage body must be refused — originally by
// the R-22 gate, since the --from-dir gate's 2-byte check passed
// it. (C8R11-01 generalized the gate's deep check to every gate
// jar, so the gate refuses it now, before any copy happens.)
func TestInstallShC8R9PkgGarbageBundledAarRefusedByR22Gate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	if err := os.WriteFile(filepath.Join(dist, "tools", "apk-aars", "core-1.9.0.aar"), []byte("PK\x03\x04GARBAGEGARBAGE"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a PK-garbage-AAR dist succeeded, want refusal:\n%s", out)
	}
	// The refusal comes from the --from-dir gate now (C8R11-01):
	// the deep check fails on the garbage body before any copy.
	if !strings.Contains(out, "has tool jars that are not valid jar files") || !strings.Contains(out, "tools/apk-aars/core-1.9.0.aar") {
		t.Errorf("PK-garbage AAR was not refused by the --from-dir gate naming it:\n%s (C8R9-02 / C8R11-01)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("PK-garbage-AAR install still claims Verified:\n%s (C8R9-02)", out)
	}
	assertInstallTreeGone(t, installDir)
}

// ---------------------------------------------------------------------------
// M8R9-07: a final-check refusal on a FRESH install leaves the
// broken tree in place while claiming "the previous install has
// been restored" — the fresh-install residual of C8R8-01.
// ---------------------------------------------------------------------------

// TestInstallShC8R9ForeignBinaryFreshInstallRemovesTree
// (M8R9-07, live sh): a foreign-binary (/usr/bin/true) install into
// a fresh dir must refuse at the final check AND remove the
// just-installed tree — and its message must not claim a
// previous install was restored, because there was none.
func TestInstallShC8R9ForeignBinaryFreshInstallRemovesTree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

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
		t.Fatalf("foreign-binary fresh install succeeded, want refusal at the final check:\n%s", out)
	}
	if !strings.Contains(out, "does not look like the aixfy CLI") {
		t.Errorf("foreign-binary refusal does not name the failed final check:\n%s (M8R9-07)", out)
	}
	if strings.Contains(out, "previous install has been restored") {
		t.Errorf("fresh-install refusal claims a previous install was restored:\n%s (M8R9-07)", out)
	}
	if !strings.Contains(out, "no previous install to restore") {
		t.Errorf("fresh-install refusal does not say there was nothing to restore:\n%s (M8R9-07)", out)
	}
	if !strings.Contains(out, "incomplete install has been removed") {
		t.Errorf("fresh-install refusal does not say the incomplete install was removed:\n%s (M8R9-07)", out)
	}
	// The foreign binary and the whole tree must be gone — the
	// dir itself may remain, empty.
	assertInstallTreeGone(t, installDir)
	for _, sub := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
		if _, err := os.Stat(filepath.Join(installDir, sub+".old")); !os.IsNotExist(err) {
			t.Errorf("fresh-install refusal left %s.old behind (M8R9-07)", sub)
		}
	}
}

// TestInstallPs1C8R9GateAarsAndFreshRollback (C8R9-02 + M8R9-07,
// text pins): no PowerShell in this sandbox, so these guard the
// script text (the live check is the CI windows-latest installer
// job) — the same pattern as
// TestInstallPs1C8R8GateR22AndRollback. The --from-dir gate must
// validity-check every bundled AAR, and a refused fresh install
// must remove the just-installed tree instead of claiming a
// restore.
func TestInstallPs1C8R9GateAarsAndFreshRollback(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// C8R9-02 gate: the apk-aars glob is required and every AAR
	// it matches is validity-checked, like the runtime/ glob.
	for _, want := range []string{
		`$aarFiles = @(Get-ChildItem -LiteralPath (Join-Path $FromDir "tools/apk-aars") -Filter "*.aar" -File -ErrorAction SilentlyContinue)`,
		`if (-not $aarFiles) { $missingJars += "tools/apk-aars/*.aar" }`,
		`elseif (-not (Test-ValidJarFile $j.FullName)) { $invalidJars += "tools/apk-aars/$($j.Name) (not a valid jar file)" }`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 --from-dir AAR gate (C8R9-02) is missing %q", want)
		}
	}
	// The gate sits before the copy, so a corrupt AAR is refused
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
	aarIdx := strings.Index(fromDir, "$aarFiles = @(")
	copyIdx := strings.Index(fromDir, "Copy-Item -LiteralPath $exe")
	if aarIdx < 0 || copyIdx < 0 || aarIdx > copyIdx {
		t.Error("install.ps1 --from-dir AAR gate must sit before the copy (C8R9-02)")
	}

	// M8R9-07 rollback: Restore-Install removes the just-installed
	// components when no previous install was displaced, and only
	// those -- the per-component flags (not the .old files)
	// decide, so the trap's second Restore-Install call on a
	// rethrown swap failure cannot mistake the restored install
	// for a fresh one. (C8R10-02: the single PreviousInstall flag
	// is now the separate PreviousBinary / PreviousToolDirs
	// flags, and Restore-Install removes per component instead
	// of calling Remove-FreshInstall. C8R11-02: a dir counts as
	// this run's when it is in either list, so a dir whose swap
	// failed is restored from .old instead of stranded.)
	for _, want := range []string{
		"if (($script:SwappedToolDirs -notcontains $sub) -and ($script:BackedUpToolDirs -notcontains $sub)) { continue }",
		"if ($script:BackedUpToolDirs -contains $sub) {",
		"if ($script:PreviousBinary) {",
		"$script:PreviousBinary = $true",
		"$script:PreviousToolDirs = $true",
		"$script:SwappedToolDirs += $sub",
		"$script:BackedUpToolDirs += $sub",
		"$script:SwapStarted = $true",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 fresh-install rollback (M8R9-07) is missing %q", want)
		}
	}
	if strings.Contains(text, "Remove-FreshInstall") || strings.Contains(text, "PreviousInstall") {
		t.Error("install.ps1 still references the removed single-flag fresh-install rollback (M8R9-07 / C8R10-02)")
	}
	restoreIdx := strings.Index(text, "function Restore-Install {")
	if restoreIdx < 0 {
		t.Fatal("install.ps1 has no Restore-Install")
	}
	restoreEnd := strings.Index(text[restoreIdx:], "\n}\n")
	if restoreEnd < 0 {
		t.Fatal("install.ps1 Restore-Install has no end")
	}
	restoreBody := text[restoreIdx : restoreIdx+restoreEnd]
	if !strings.Contains(restoreBody, "Restore-ManifestBackup") || !strings.Contains(restoreBody, "Restore-Exe") {
		t.Error("install.ps1 Restore-Install (M8R9-07) must restore the manifest backup and the previous exe")
	}

	// M8R9-07 messages: the refusal wording is conditional —
	// the R-22 throws go through Get-RefusalTail, which says
	// the previous install was restored only when one was
	// displaced, and says there was nothing to restore on a
	// fresh install.
	for _, want := range []string{
		"function Get-RefusalTail {",
		`return "The previous install has been restored; $NextSteps"`,
		`return "There was no previous install to restore; the incomplete install has been removed. $NextSteps"`,
		`$(Get-RefusalTail 'fix the release files and re-run the installer.')`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 refusal wording (M8R9-07) is missing %q", want)
		}
	}
	// The R-22 invalid-jar throw must not hardcode the restore
	// claim any more — the wording comes from Get-RefusalTail.
	invalidIdx := strings.Index(text, `$failedInvalidJar = `)
	if invalidIdx < 0 {
		t.Fatal("install.ps1 has no $failedInvalidJar filter")
	}
	invalidThrow := text[invalidIdx : invalidIdx+800]
	if !strings.Contains(invalidThrow, "Get-RefusalTail") {
		t.Error("install.ps1 R-22 invalid-jar refusal (M8R9-07) must go through Get-RefusalTail")
	}
	if strings.Contains(invalidThrow, "The previous install has been restored") {
		t.Error("install.ps1 R-22 invalid-jar refusal (M8R9-07) still hardcodes the restore claim")
	}

	// The doctor side of both findings is the same Go binary on
	// every OS, so its pins are the checkToolJars unit tests
	// above — no .ps1 text pins for them.
}
