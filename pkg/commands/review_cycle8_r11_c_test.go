package commands

import (
	"archive/zip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Review cycle 8, round 11, area C: installer / uninstall / upgrade
// / release scripts + jar security. Each test pins one C8R11 /
// D8R11 finding; see
// ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-r11-c.md
// and findings-cycle-8-r11-d.md.

// ---------------------------------------------------------------------------
// C8R11-01: doctor never verifies jar entry *contents*, and the
// --from-dir gate deep-checks only asm/rt — a CRC-corrupt
// processor, runtime, or bundled-AAR jar installs with exit 0
// and doctor reports a clean bill of health.
// ---------------------------------------------------------------------------

// crcCorruptJar flips bytes inside the compressed stream of the
// first entry of the zip at path, leaving the file size and the
// central directory intact — the in-place content-corruption
// shape: a jar that passes every header+bounds check but fails an
// entry CRC. It fails the test if the flip does not actually break
// the jar, so a corrupt fixture that still verifies cannot make a
// pin test pass vacuously.
func crcCorruptJar(t *testing.T, path string) {
	t.Helper()
	// Locate the first entry's compressed stream through the
	// zip reader itself (DataOffset reads the local header):
	// Go's zip writer leaves the compressed size as 0 in the
	// local header (data descriptor), so parsing the header by
	// hand finds nothing to corrupt.
	r, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.File) == 0 {
		r.Close()
		t.Fatalf("crcCorruptJar: %s has no entries to corrupt", path)
	}
	f := r.File[0]
	dataOff, err := f.DataOffset()
	if err != nil {
		r.Close()
		t.Fatal(err)
	}
	compSize := f.CompressedSize64
	off := uint64(dataOff)
	r.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if compSize < 8 || off+compSize > uint64(len(data)) {
		t.Fatalf("crcCorruptJar: %s has no corruptible entry (compressed size %d)", path, compSize)
	}
	// Flip eight bytes inside the entry's compressed stream: the
	// entry no longer decompresses to its recorded CRC (or no
	// longer decompresses at all).
	start := off + compSize/3
	for i := uint64(0); i < 8 && start+i < off+compSize; i++ {
		data[start+i] ^= 0xFF
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	// Self-check: the corrupted jar must now fail a full read.
	r, err = zip.OpenReader(path)
	if err != nil {
		return // the central directory itself broke: still corrupt
	}
	defer r.Close()
	for _, f := range r.File {
		rc, err := f.Open()
		if err != nil {
			return
		}
		_, copyErr := io.Copy(io.Discard, rc)
		rc.Close()
		if copyErr != nil {
			return
		}
	}
	t.Fatalf("crcCorruptJar: flipping bytes in %s did not break the jar — the pin test would pass vacuously", path)
}

// TestDeepValidJarFile (C8R11-01, unit): the deep check itself —
// a valid jar passes, a valid empty zip passes (there is nothing
// to verify, and a legal jar shape must not be refused), and both
// a PK-garbage body and a CRC-corrupt entry fail.
func TestDeepValidJarFile(t *testing.T) {
	root := t.TempDir()
	valid := filepath.Join(root, "valid.jar")
	makeTestJar(t, valid, "com/example/Valid.class")
	if !isDeepValidJarFile(valid) {
		t.Error("valid jar fails the deep check")
	}
	empty := filepath.Join(root, "empty.jar")
	if err := os.WriteFile(empty, minimalZip, 0644); err != nil {
		t.Fatal(err)
	}
	if !isDeepValidJarFile(empty) {
		t.Error("valid empty zip fails the deep check — an empty jar is a legal jar shape")
	}
	garbage := filepath.Join(root, "garbage.jar")
	if err := os.WriteFile(garbage, []byte("PK\x03\x04GARBAGEGARBAGE"), 0644); err != nil {
		t.Fatal(err)
	}
	if isDeepValidJarFile(garbage) {
		t.Error("PK-garbage jar passes the deep check")
	}
	corrupt := filepath.Join(root, "corrupt.jar")
	makeTestJar(t, corrupt, "com/example/Corrupt.class")
	crcCorruptJar(t, corrupt)
	if isDeepValidJarFile(corrupt) {
		t.Error("CRC-corrupt jar passes the deep check")
	}
}

// TestDoctorProcessorJarCrcCorruptFails (C8R11-01, unit): a
// processor jar whose entry bytes were corrupted in place must
// fail doctor's Annotation processor jar check — the deep CRC
// check catches what the header+bounds check passes.
func TestDoctorProcessorJarCrcCorruptFails(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "tools", "aixfy-processor.jar"), "com/example/Processor.class")
	crcCorruptJar(t, filepath.Join(root, "tools", "aixfy-processor.jar"))
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "Annotation processor jar")
	if got.status != "fail" {
		t.Fatalf("CRC-corrupt processor jar: status = %q, want fail: %+v", got.status, got)
	}
	if !strings.Contains(got.detail, "aixfy-processor.jar is not a valid jar file") {
		t.Fatalf("corrupt processor jar detail = %q, want it to name aixfy-processor.jar as not a valid jar file: %+v", got.detail, got)
	}
}

// TestDoctorRuntimeJarCrcCorruptFails (C8R11-01, unit): the same
// shape for a runtime jar — kawa.jar breaks every build that
// dexes the runtime, so doctor must fail it, not report the
// aggregate as clean.
func TestDoctorRuntimeJarCrcCorruptFails(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "runtime", "AndroidRuntime.jar"), "com/example/Runtime.class")
	makeTestJar(t, filepath.Join(root, "runtime", "kawa.jar"), "gnu/mapping/Procedure.class")
	crcCorruptJar(t, filepath.Join(root, "runtime", "kawa.jar"))
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "Runtime jars")
	if got.status != "fail" {
		t.Fatalf("CRC-corrupt runtime jar: status = %q, want fail: %+v", got.status, got)
	}
	if !strings.Contains(got.detail, "kawa.jar is not a valid jar file") {
		t.Fatalf("corrupt runtime jar detail = %q, want it to name kawa.jar as not a valid jar file: %+v", got.detail, got)
	}
}

// TestDoctorBundledAarCrcCorruptFails (C8R11-01, unit): the same
// shape for a bundled AAR — a corrupt one breaks `aixfy apk` at
// the explode step, so doctor must fail it.
func TestDoctorBundledAarCrcCorruptFails(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "tools", "apk-aars", "appcompat-1.6.1.aar"), "AndroidManifest.xml")
	makeTestJar(t, filepath.Join(root, "tools", "apk-aars", "core-1.9.0.aar"), "AndroidManifest.xml")
	crcCorruptJar(t, filepath.Join(root, "tools", "apk-aars", "core-1.9.0.aar"))
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "Bundled AARs")
	if got.status != "fail" {
		t.Fatalf("CRC-corrupt bundled AAR: status = %q, want fail: %+v", got.status, got)
	}
	if !strings.Contains(got.detail, "core-1.9.0.aar is not a valid jar file") {
		t.Fatalf("corrupt bundled AAR detail = %q, want it to name core-1.9.0.aar as not a valid jar file: %+v", got.detail, got)
	}
}

// TestDoctorCategoryCheckJarCrcCorruptFails (C8R11-01, unit): the
// category-check jar is the one jar the --from-dir gate does not
// list, so doctor's deep check is its only install-time catch —
// a CRC-corrupt one must fail here, so the R-22 invalid-jar
// filter refuses it.
func TestDoctorCategoryCheckJarCrcCorruptFails(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "tools", "aixfy-category-check.jar"), "com/example/Check.class")
	crcCorruptJar(t, filepath.Join(root, "tools", "aixfy-category-check.jar"))
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "Category-check jar")
	if got.status != "fail" {
		t.Fatalf("CRC-corrupt category-check jar: status = %q, want fail: %+v", got.status, got)
	}
	if !strings.Contains(got.detail, "aixfy-category-check.jar is not a valid jar file") {
		t.Fatalf("corrupt category-check jar detail = %q, want it to name aixfy-category-check.jar as not a valid jar file: %+v", got.detail, got)
	}
}

// TestInstallShC8R11CrcCorruptProcessorRefusedAtGate (C8R11-01,
// live sh): a dist whose tools/aixfy-processor.jar is CRC-corrupt
// must be refused by the --from-dir gate's deep check, before any
// copy happens.
func TestInstallShC8R11CrcCorruptProcessorRefusedAtGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	makeTestJar(t, filepath.Join(dist, "tools", "aixfy-processor.jar"), "com/example/Processor.class")
	crcCorruptJar(t, filepath.Join(dist, "tools", "aixfy-processor.jar"))
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a CRC-corrupt-processor-jar dist succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "has tool jars that are not valid jar files") || !strings.Contains(out, "tools/aixfy-processor.jar") {
		t.Errorf("CRC-corrupt processor jar was not refused by the --from-dir gate naming it:\n%s (C8R11-01)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("CRC-corrupt processor-jar install still claims Verified:\n%s (C8R11-01)", out)
	}
	assertInstallTreeGone(t, installDir)
}

// TestInstallShC8R11CrcCorruptRuntimeKawaRefusedAtGate (C8R11-01,
// live sh): the same shape for runtime/kawa.jar.
func TestInstallShC8R11CrcCorruptRuntimeKawaRefusedAtGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	makeTestJar(t, filepath.Join(dist, "runtime", "kawa.jar"), "gnu/mapping/Procedure.class")
	crcCorruptJar(t, filepath.Join(dist, "runtime", "kawa.jar"))
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a CRC-corrupt-runtime-jar dist succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "has tool jars that are not valid jar files") || !strings.Contains(out, "runtime/kawa.jar") {
		t.Errorf("CRC-corrupt runtime jar was not refused by the --from-dir gate naming it:\n%s (C8R11-01)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("CRC-corrupt runtime-jar install still claims Verified:\n%s (C8R11-01)", out)
	}
	assertInstallTreeGone(t, installDir)
}

// TestInstallShC8R11CrcCorruptBundledAarRefusedAtGate (C8R11-01,
// live sh): the same shape for a bundled AAR.
func TestInstallShC8R11CrcCorruptBundledAarRefusedAtGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	makeTestJar(t, filepath.Join(dist, "tools", "apk-aars", "core-1.9.0.aar"), "AndroidManifest.xml")
	crcCorruptJar(t, filepath.Join(dist, "tools", "apk-aars", "core-1.9.0.aar"))
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a CRC-corrupt-bundled-AAR dist succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "has tool jars that are not valid jar files") || !strings.Contains(out, "tools/apk-aars/core-1.9.0.aar") {
		t.Errorf("CRC-corrupt bundled AAR was not refused by the --from-dir gate naming it:\n%s (C8R11-01)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("CRC-corrupt bundled-AAR install still claims Verified:\n%s (C8R11-01)", out)
	}
	assertInstallTreeGone(t, installDir)
}

// TestInstallShC8R11CrcCorruptCategoryCheckRefusedByR22Gate
// (C8R11-01, live sh): the category-check jar is the one jar the
// --from-dir gate does not list, so a CRC-corrupt one must be
// refused by the R-22 gate on doctor's deep-check line — the
// backstop the no-python3 gate fallback relies on. A fresh
// install refused there must also leave nothing behind and must
// not claim a previous install was restored (M8R9-07).
func TestInstallShC8R11CrcCorruptCategoryCheckRefusedByR22Gate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := fakeDist(t)
	makeTestJar(t, filepath.Join(dist, "tools", "aixfy-category-check.jar"), "com/example/Check.class")
	crcCorruptJar(t, filepath.Join(dist, "tools", "aixfy-category-check.jar"))
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("install from a CRC-corrupt-category-check-jar dist succeeded, want refusal:\n%s", out)
	}
	if strings.Contains(out, "has tool jars that are not valid jar files") {
		t.Errorf("CRC-corrupt category-check jar was refused by the --from-dir gate, want the R-22 gate to catch it:\n%s (C8R11-01)", out)
	}
	if !strings.Contains(out, "Category-check jar") || !strings.Contains(out, "aixfy-category-check.jar is not a valid jar file") {
		t.Errorf("R-22 refusal does not show doctor's invalid category-check-jar line:\n%s (C8R11-01)", out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("CRC-corrupt category-check-jar install still claims Verified:\n%s (C8R11-01)", out)
	}
	if strings.Contains(out, "previous install has been restored") {
		t.Errorf("fresh-install refusal claims a previous install was restored:\n%s (M8R9-07)", out)
	}
	if !strings.Contains(out, "no previous install to restore") {
		t.Errorf("fresh-install refusal does not say there was nothing to restore:\n%s (M8R9-07)", out)
	}
	assertInstallTreeGone(t, installDir)
}

// TestInstallShC8R11ValidEmptyZipJarsInstall (C8R11-01, live sh):
// the deep check must not refuse a valid empty zip — it is a
// legal jar shape (python3 testzip accepts it; `unzip -t` does
// not, which is why the gate never uses it). A dist of valid
// empty-zip jars installs with exit 0.
func TestInstallShC8R11ValidEmptyZipJarsInstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()

	dist := fakeDist(t)
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err != nil {
		t.Fatalf("install from a valid-empty-zip-jar dist failed, want success:\n%s", out)
	}
	if !strings.Contains(out, "Verified") {
		t.Errorf("valid-empty-zip-jar install has no verification line:\n%s (C8R11-01)", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".aixfy", "aixfy")); err != nil {
		t.Errorf("binary was not installed from a valid-empty-zip-jar dist: %v (C8R11-01)", err)
	}
}

// ---------------------------------------------------------------------------
// C8R11-02: a swap-mv failure strands the backed-up tool dir in
// .old — BACKED_UP is set before the swap rename, SWAPPED only
// after it, and the rollback skips any dir not in SWAPPED.
// ---------------------------------------------------------------------------

// TestInstallShC8R11SwapMvFailureRestoresBackedUpDir (C8R11-02,
// live sh, fault injection): a good install, then a reinstall of
// the same good dist with a PATH-shim `mv` that fails only the
// single call `mv <dir>/tools.new <dir>/tools` and delegates
// everything else to /bin/mv, must exit 1 AND restore the old
// tools/ tree with no .old left — and the next plain reinstall
// must succeed (no FIMP-20 refusal on a leftover .old).
func TestInstallShC8R11SwapMvFailureRestoresBackedUpDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	good := fakeDist(t)
	distProcessor(t, good, "good-processor-jar")
	out, err := runInstallSh(t, home, good, "--no-modify-path")
	if err != nil {
		t.Fatalf("good install failed, cannot seed the fault-injection case:\n%s", out)
	}

	// A `mv` that fails only the tools swap rename.
	shimDir := t.TempDir()
	faultSrc := filepath.Join(installDir, "tools.new")
	faultDst := filepath.Join(installDir, "tools")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"$FAULT_MV_SRC\" ] && [ \"$2\" = \"$FAULT_MV_DST\" ]; then exit 1; fi\n" +
		"exec /bin/mv \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shimDir, "mv"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	bad := fakeDist(t)
	distProcessor(t, bad, "good-processor-jar")
	out, err = runInstallShDirEnv(t, home, bad, installDir, []string{
		"PATH=" + shimDir + ":/usr/local/bin:/usr/bin:/bin",
		"FAULT_MV_SRC=" + faultSrc,
		"FAULT_MV_DST=" + faultDst,
	}, "--no-modify-path")
	if err == nil {
		t.Fatalf("reinstall with a faulted tools swap succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "failed to install tools/") {
		t.Errorf("faulted-swap refusal does not name the failed tools install:\n%s (C8R11-02)", out)
	}
	if !strings.Contains(out, "restoring the previous install") {
		t.Errorf("faulted-swap refusal does not say the previous install is being restored:\n%s (C8R11-02)", out)
	}
	// The old tree is back: every tool dir present with its
	// smoke-test jar, no .old (and no .new) debris anywhere.
	for _, jar := range []string{
		"platform/android-36/android.jar",
		"runtime/AndroidRuntime.jar",
		"compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar",
		"optimizers/r8/d8.jar",
		"tools/dummy.jar",
	} {
		if _, err := os.Stat(filepath.Join(installDir, jar)); err != nil {
			t.Errorf("faulted-swap refusal did not restore %s: %v (C8R11-02)", jar, err)
		}
	}
	for _, sub := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
		if _, err := os.Stat(filepath.Join(installDir, sub+".old")); !os.IsNotExist(err) {
			t.Errorf("faulted-swap refusal left %s.old behind (C8R11-02)", sub)
		}
		if _, err := os.Stat(filepath.Join(installDir, sub+".new")); !os.IsNotExist(err) {
			t.Errorf("faulted-swap refusal left %s.new behind (C8R11-02)", sub)
		}
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy.old")); !os.IsNotExist(err) {
		t.Error("faulted-swap refusal left aixfy.old behind (C8R11-02)")
	}
	helpOut, helpErr := exec.Command(filepath.Join(installDir, "aixfy"), "--help").CombinedOutput()
	if helpErr != nil || !strings.Contains(string(helpOut), "aixfy test binary") {
		t.Errorf("faulted-swap refusal did not restore the old binary (--help out %q, err %v) (C8R11-02)", helpOut, helpErr)
	}
	// And the next plain reinstall succeeds: no FIMP-20 refusal
	// on a leftover .old.
	out, err = runInstallSh(t, home, bad, "--no-modify-path")
	if err != nil {
		t.Fatalf("reinstall after the faulted swap failed, want success:\n%s", out)
	}
	if strings.Contains(out, "left") && strings.Contains(out, ".old behind") {
		t.Errorf("reinstall after the faulted swap still hits the leftover-.old refusal:\n%s (C8R11-02)", out)
	}
}

// ---------------------------------------------------------------------------
// D8R11-02: no installer-level pin test covers the C1-M1 warn-mark
// jar-security refusal branch in either installer; the fake doctor
// never emits a warn-mark jar-security line.
// ---------------------------------------------------------------------------

// TestInstallShC8R11TamperedGradleLauncherRefusedByR22Gate
// (D8R11-02, live sh): a dist whose Gradle launcher jar is
// tampered (a valid zip carrying the "tampered" marker, so the
// --from-dir gate passes it) must be refused by the R-22 gate on
// the fake doctor's warn-mark jar-security line — the C1-M1
// branch — and the refusal must restore the previous install.
func TestInstallShC8R11TamperedGradleLauncherRefusedByR22Gate(t *testing.T) {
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

	// Tampered launcher reinstall: tampered Gradle launcher jar,
	// NO manifest — the fake doctor prints the warn-mark
	// jar-security line and exits 0 (a warn-only doctor run).
	bad := fakeDist(t)
	distProcessor(t, bad, "good-processor-jar")
	if err := os.WriteFile(filepath.Join(bad, "tools", "aixfy-gradle-9.9.4.jar"), distProcessorBytes(t, "tampered-gradle-launcher"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, bad, "--no-modify-path")
	if err == nil {
		t.Fatalf("tampered-launcher install succeeded, want refusal:\n%s", out)
	}
	if strings.Contains(out, "has tool jars that are not valid jar files") {
		t.Errorf("tampered launcher was refused by the --from-dir gate, want the R-22 gate to catch it:\n%s (D8R11-02)", out)
	}
	if !strings.Contains(out, "Gradle launcher jar") || !strings.Contains(out, "jar security:") {
		t.Errorf("R-22 refusal does not show the warn-mark jar-security launcher line:\n%s (D8R11-02)", out)
	}
	if !strings.Contains(out, "Refusing to install") {
		t.Errorf("refused install does not say so:\n%s (D8R11-02)", out)
	}
	// The old tool tree is intact: the good processor jar and
	// launcher jar are back, and no rollback backup is left.
	if got, _ := os.ReadFile(filepath.Join(installDir, "tools", "aixfy-processor.jar")); string(got) != string(distProcessorBytes(t, "good-processor-jar")) {
		t.Errorf("processor jar after refused install is %q, want the good jar back", got)
	}
	if got, _ := os.ReadFile(filepath.Join(installDir, "tools", "aixfy-gradle-9.9.4.jar")); string(got) != string(minimalZip) {
		t.Errorf("launcher jar after refused install is not the good jar back (D8R11-02)")
	}
	for _, name := range []string{"platform.old", "runtime.old", "compilers.old", "optimizers.old", "tools.old", "aixfy.old"} {
		if _, err := os.Stat(filepath.Join(installDir, name)); !os.IsNotExist(err) {
			t.Errorf("rollback backup %s left behind after refused install (D8R11-02)", name)
		}
	}
	doctorOut, err := exec.Command(filepath.Join(installDir, "aixfy"), "doctor").CombinedOutput()
	if err != nil {
		t.Errorf("doctor on the restored install failed: %v\n%s (D8R11-02)", err, doctorOut)
	}
	if !strings.Contains(string(doctorOut), "Signed tools manifest") {
		t.Errorf("doctor on the restored install reports no manifest check:\n%s (D8R11-02)", doctorOut)
	}
}

// TestInstallPs1C8R11DeepGateAndSwapRollback (C8R11-01 + C8R11-02,
// text pins): no PowerShell in this sandbox, so these guard the
// script text (the live check is the CI windows-latest installer
// job) — the same pattern as
// TestInstallPs1C8R10GateAsmRtAndMixedRollback. Every --from-dir
// gate jar gets the deep check (not just asm/rt), and
// Restore-Install restores a backed-up dir even when its swap
// rename failed.
func TestInstallPs1C8R11DeepGateAndSwapRollback(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// C8R11-01 gate: the fixed list and every glob get the deep
	// check on top of the 2-byte check, before any copy happens.
	for _, want := range []string{
		"function Test-DeepValidJarFile {",
		`elseif (-not (Test-DeepValidJarFile $full)) { $invalidJars += "$jar (not a valid jar file)" }`,
		`elseif (-not (Test-DeepValidJarFile $j.FullName)) { $invalidJars += "compilers/kotlin-compiler/$($j.Name) (not a valid jar file)" }`,
		`elseif (-not (Test-DeepValidJarFile $j.FullName)) { $invalidJars += "compilers/xtend-compiler/$($j.Name) (not a valid jar file)" }`,
		`elseif (-not (Test-DeepValidJarFile $j.FullName)) { $invalidJars += "runtime/$($j.Name) (not a valid jar file)" }`,
		`elseif (-not (Test-DeepValidJarFile $j.FullName)) { $invalidJars += "tools/apk-aars/$($j.Name) (not a valid jar file)" }`,
		"$zip = [IO.Compression.ZipFile]::OpenRead($Path)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 deep jar gate (C8R11-01) is missing %q", want)
		}
	}
	// The asm/rt-only deep loop is gone: the deep check is
	// general now, not scoped to two jars.
	if strings.Contains(text, `foreach ($jar in @("tools/asm-9.11.1.jar", "tools/rt.jar")) {`) {
		t.Error("install.ps1 still has the asm/rt-only deep-check loop (C8R11-01)")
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
		t.Error("install.ps1 --from-dir deep gate must sit before the copy (C8R11-01)")
	}
	// The no-reader fallback comment now says what doctor
	// actually verifies (C8R11-01): the old "backstop, so a
	// corrupt jar is still refused" assurance is gone.
	if !strings.Contains(text, "(C8R11-01) -- doctor deep-checks the") {
		t.Error("install.ps1 deep-check fallback comment does not name doctor's deep check (C8R11-01)")
	}
	if strings.Contains(text, "is the backstop, so a corrupt jar is still refused,") {
		t.Error("install.ps1 still carries the old fallback assurance (C8R11-01)")
	}

	// C8R11-02 rollback: Restore-Install counts a dir as this
	// run's when it is in either list, so a dir whose swap
	// Move-Item failed (in BackedUpToolDirs, not SwappedToolDirs)
	// is restored from .old instead of stranded.
	for _, want := range []string{
		"if (($script:SwappedToolDirs -notcontains $sub) -and ($script:BackedUpToolDirs -notcontains $sub)) { continue }",
		"if ($script:BackedUpToolDirs -contains $sub) {",
		"$script:SwappedToolDirs += $sub",
		"$script:BackedUpToolDirs += $sub",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 swap-failure rollback (C8R11-02) is missing %q", want)
		}
	}
	if strings.Contains(text, "if ($script:SwappedToolDirs -notcontains $sub) { continue }") {
		t.Error("install.ps1 Restore-Install still skips dirs that are only in BackedUpToolDirs (C8R11-02)")
	}
}

// TestInstallPs1C8R11JarSecurityWarnRefusal (D8R11-02, text pin):
// no PowerShell in this sandbox, so this guards the script text
// plus the fake doctor (the live check is the CI windows-latest
// installer job). The $warnManifest filter must refuse on a
// warn-mark jar-security line, and the fake doctor must emit one
// for a tampered Gradle launcher — without exiting 1, the way the
// real doctor returns 0 for a warn-only run.
func TestInstallPs1C8R11JarSecurityWarnRefusal(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"$warnManifest = ($doctorOut -split \"`n\") | Where-Object { ($_ -match $warnMark) -and ($_ -match \"jar security:\") -and ($_ -notmatch \"Signed tools manifest\") -and ($_ -notmatch \"no signed tools manifest\") -and ($_ -notmatch \"has no signature file\") }",
		"if ($warnManifest) {",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 warn-mark jar-security filter (D8R11-02) is missing %q", want)
		}
	}

	// The fake doctor half lives in installer_test.go: it must
	// emit the warn-mark jar-security line for a tampered
	// launcher, and must not exit 1 on it.
	fake, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "pkg", "commands", "installer_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	fakeText := string(fake)
	for _, want := range []string{
		"Gradle launcher jar",
		"failed the signed-manifest hash check: jar security:",
		"failed manifest hash check",
	} {
		if !strings.Contains(fakeText, want) {
			t.Errorf("fake doctor warn-mark jar-security line (D8R11-02) is missing %q", want)
		}
	}
	launcherLine := ""
	for _, line := range strings.Split(fakeText, "\n") {
		if strings.Contains(line, "grep -q tampered") && strings.Contains(line, "aixfy-gradle-9.9.4.jar") {
			launcherLine = line
			break
		}
	}
	if launcherLine == "" {
		t.Fatal("fake doctor has no tampered-launcher check (D8R11-02)")
	}
	if strings.Contains(launcherLine, "exit 1") {
		t.Error("fake doctor exits 1 on the tampered launcher line — the real doctor returns 0 for a warn-only run (D8R11-02)")
	}
}
