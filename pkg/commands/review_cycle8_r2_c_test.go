package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Review cycle 8, round 2, area C: installer / release scripts +
// jar security. Each test pins one C8R2 finding; see
// ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-r2-c.md.

// c8r2Ed25519OnlyKeyDir creates a scratch jar-security key dir
// holding ONLY the Ed25519 keypair — no HMAC files, no jarsigner
// keystore — mirroring a fresh clone where the keystore is
// gitignored and hand-copied separately from the keys. Throwaway
// keys only, never the real signing keys.
func c8r2Ed25519OnlyKeyDir(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not on PATH")
	}
	keyDir := filepath.Join(t.TempDir(), "keys")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	run("openssl", "genpkey", "-algorithm", "Ed25519", "-out", filepath.Join(keyDir, "ed25519-private.pem"))
	run("openssl", "pkey", "-in", filepath.Join(keyDir, "ed25519-private.pem"), "-pubout", "-out", filepath.Join(keyDir, "ed25519-public.pem"))
	return keyDir
}

// c8r2MissingKeystoreEnv returns the env for a machine with
// Ed25519 keys but no jarsigner keystore: the keystore/passfile
// vars point at paths that do not exist.
func c8r2MissingKeystoreEnv(t *testing.T, keyDir string) []string {
	t.Helper()
	return append(os.Environ(),
		"AIXFY_KEY_DIR="+keyDir,
		"AIXFY_JARSIGNER_KEYSTORE="+filepath.Join(t.TempDir(), "no-such-keystore.p12"),
		"AIXFY_JARSIGNER_PASSFILE="+filepath.Join(t.TempDir(), "no-such-pass"),
	)
}

// TestInstallShC8R2BlindDoctorPrintsMissingProcessorJar (C8R2-01,
// live sh): C8-06's blind-gate refusal misdiagnosed the
// missing-processor-jar case — doctor DID report the cause (a
// fail line with a "missing:" detail, no "jar security:" prefix),
// but the installer hid it behind "doctor reported no manifest
// check" and told the operator to "fix the release files". With a
// staged manifest, no processor jar, and a doctor that reports
// exactly that line, the refusal must name the missing jar, and
// the previous install must be rolled back intact. Mirrors
// TestInstallShC8BlindDoctorRefusesWhenManifestInstalled, with
// the reviewer's live repro shape (staged manifest + .sig, NO
// processor jar).
func TestInstallShC8R2BlindDoctorPrintsMissingProcessorJar(t *testing.T) {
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

	// Reinstall from a dist with a staged manifest + .sig whose
	// doctor reports the processor jar missing exactly the way
	// the real one does (checkToolsManifest bails out when the
	// processor jar cannot be resolved, so there is no manifest
	// line at all — only this fail line). The dist itself carries
	// the smoke-test jars, so it passes the --from-dir jar gate
	// (C8R6-01); the custom doctor below simulates the
	// unresolvable-processor bail-out.
	missing := fakeDist(t)
	distManifest(t, missing, `{"version":"good"}`, true)
	missingExe := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--help\" ]; then echo \"aixfy test binary\"; exit 0; fi\n" +
		"if [ \"$1\" = \"doctor\" ]; then echo \"\u2717 Annotation processor jar \u2014 missing: missing library in cache: io.github.aixfy:processor:1.0.0\"; exit 1; fi\n" +
		"echo \"aixfy test binary\"\n"
	if err := os.WriteFile(filepath.Join(missing, "aixfy"), []byte(missingExe), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, missing, "--no-modify-path")
	if err == nil {
		t.Fatalf("missing-processor-jar install succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "Refusing to install") {
		t.Errorf("refused install does not say so:\n%s", out)
	}
	// The refusal must surface doctor's diagnosis, not hide it
	// behind the blind-gate wording alone.
	if !strings.Contains(out, "Annotation processor jar") || !strings.Contains(out, "missing: missing library in cache") {
		t.Errorf("refused install does not name the missing processor jar:\n%s", out)
	}

	// The old tool tree is intact: the good processor jar is back,
	// the old manifest + sig are back, and no rollback backup is
	// left behind.
	if got, _ := os.ReadFile(filepath.Join(installDir, "tools", "aixfy-processor.jar")); string(got) != string(distProcessorBytes(t, "good-processor-jar")) {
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
}

// TestInstallersC8R2BlindDoctorPrintsDoctorOutput (C8R2-01, text
// pins): the blind branch in both installers must print doctor's
// fail lines (or the whole captured output when there are none)
// with the refusal, and the false "leaves only the blind-gate
// case" premise must be gone from both. The sh half is pinned
// live by
// TestInstallShC8R2BlindDoctorPrintsMissingProcessorJar; the ps1
// half has no PowerShell in this sandbox (the live check is the CI
// windows-latest installer job).
func TestInstallersC8R2BlindDoctorPrintsDoctorOutput(t *testing.T) {
	repoRoot := c5RepoRoot(t)

	sh, err := os.ReadFile(filepath.Join(repoRoot, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shText := string(sh)
	shStart := strings.Index(shText, `manifest_line="$(printf`)
	shEnd := strings.Index(shText, "# The R-22 gate passed:")
	if shStart < 0 || shEnd < 0 || shEnd < shStart {
		t.Fatal("install.sh R-22 manifest-line branch not found")
	}
	shGate := shText[shStart:shEnd]
	for _, want := range []string{
		"Doctor reported these failures",
		"fail_lines=",
		"processor jar itself is missing",
	} {
		if !strings.Contains(shGate, want) {
			t.Errorf("install.sh blind branch (C8R2-01) is missing %q", want)
		}
	}
	if strings.Contains(shGate, "leaves only the blind-gate case") {
		t.Error("install.sh still claims reaching the blind branch leaves only the blind-gate case (C8R2-01)")
	}

	ps, err := os.ReadFile(filepath.Join(repoRoot, "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	psText := string(ps)
	psStart := strings.Index(psText, "$manifestLine = ")
	psEnd := strings.Index(psText, "# The R-22 gate passed:")
	if psStart < 0 || psEnd < 0 || psEnd < psStart {
		t.Fatal("install.ps1 R-22 manifest-line branch not found")
	}
	psGate := psText[psStart:psEnd]
	for _, want := range []string{
		"Doctor reported these failures",
		"$failLines",
		"processor jar itself is missing",
	} {
		if !strings.Contains(psGate, want) {
			t.Errorf("install.ps1 blind branch (C8R2-01) is missing %q", want)
		}
	}
	if strings.Contains(psGate, "leaves only the blind-gate case") {
		t.Error("install.ps1 still claims reaching the blind branch leaves only the blind-gate case (C8R2-01)")
	}
}

// TestJarsecCheckManifestKeysEd25519Only (C8R2-02, gate): the
// manifest-generation gate used to probe with the full
// jarsec_check_keys, which also requires the jarsigner keystore +
// HMAC files the manifest path never uses — so a machine with the
// Ed25519 keys but no keystore was told "Signing keys not
// available" and skipped manifest generation for no reason. The
// manifest-only check must pass with Ed25519 keys only (keystore
// vars pointed at nonexistent paths), while the full check in the
// same environment still fails (proving the two checks differ);
// and with the Ed25519 keys absent the manifest-only check must
// still fail, so the warn-and-skip is kept.
func TestJarsecCheckManifestKeysEd25519Only(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	script := filepath.Join(c5RepoRoot(t), "scripts", "jar-security-keys.sh")

	// Ed25519 keys only, keystore pointed at nonexistent paths.
	keyDir := c8r2Ed25519OnlyKeyDir(t)
	env := c8r2MissingKeystoreEnv(t, keyDir)
	manifestCheck := "set -euo pipefail\nsource \"$1\"\njarsec_check_manifest_keys\n"
	cmd := exec.Command("bash", "-c", manifestCheck, "manifest-check", script)
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("manifest-only key check failed with Ed25519 keys only (no keystore), want pass: %v\n%s (C8R2-02)", err, out)
	}

	// The full check in the same environment must still fail —
	// otherwise this test could not tell the two checks apart.
	fullCheck := "set -euo pipefail\nsource \"$1\"\njarsec_check_keys\n"
	cmd = exec.Command("bash", "-c", fullCheck, "full-check", script)
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("full key check passed with no keystore, want failure:\n%s", out)
	}

	// Ed25519 keys absent: the manifest-only check must still
	// refuse, so the gate's warn-and-skip survives.
	emptyDir := filepath.Join(t.TempDir(), "empty-keys")
	if err := os.MkdirAll(emptyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("bash", "-c", manifestCheck, "manifest-check-empty", script)
	cmd.Env = c8r2MissingKeystoreEnv(t, emptyDir)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("manifest-only key check passed with no Ed25519 keys, want failure:\n%s", out)
	} else if !strings.Contains(string(out), "missing key file") {
		t.Errorf("manifest-only key check failure does not name the missing key file:\n%s", out)
	}
}

// TestRegenerateToolsManifestEd25519Only (C8R2-02, mechanism):
// with throwaway Ed25519 keys only (keystore vars pointed at
// nonexistent paths), regenerate-tools-manifest.sh must produce a
// signed, verifiable manifest — the exact run the old gate
// refused. With the Ed25519 keys absent it must still refuse.
func TestRegenerateToolsManifestEd25519Only(t *testing.T) {
	for _, tool := range []string{"bash", "openssl", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
	java, err := exec.LookPath("java")
	if err != nil {
		t.Skip("no java on PATH (regenerate-tools-manifest.sh needs a JDK via common.sh)")
	}
	javaReal, err := filepath.EvalSymlinks(java)
	if err != nil {
		t.Fatal(err)
	}
	javaHome := filepath.Dir(filepath.Dir(javaReal))
	script := filepath.Join(c5RepoRoot(t), "scripts", "regenerate-tools-manifest.sh")

	mkDist := func(t *testing.T) string {
		t.Helper()
		dist := filepath.Join(t.TempDir(), "dist")
		for _, d := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
			if err := os.MkdirAll(filepath.Join(dist, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dist, "tools", "dummy.jar"), []byte("jar"), 0o644); err != nil {
			t.Fatal(err)
		}
		return dist
	}

	// Ed25519 keys only, no keystore: must succeed.
	keyDir := c8r2Ed25519OnlyKeyDir(t)
	dist := mkDist(t)
	cmd := exec.Command("bash", script, dist)
	cmd.Env = append(c8r2MissingKeystoreEnv(t, keyDir), "JAVA_HOME="+javaHome)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("regenerate-tools-manifest.sh with Ed25519 keys only (no keystore) failed: %v\n%s (C8R2-02)", err, out)
	}
	manifest := filepath.Join(dist, ".aixfy-tools-manifest.json")
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatalf("no manifest written into dist: %v", err)
	}
	if !strings.Contains(string(data), "tools/dummy.jar") {
		t.Errorf("dist manifest does not list tools/dummy.jar:\n%s", data)
	}
	if _, err := os.Stat(manifest + ".sig"); err != nil {
		t.Errorf("no manifest .sig written into dist: %v", err)
	}
	out, err := c8RunVerify(t, keyDir, manifest)
	if err != nil {
		t.Fatalf("fresh dist manifest does not verify: %v\n%s", err, out)
	}
	if !strings.Contains(out, "manifest signature OK") {
		t.Errorf("fresh dist manifest verify output %q has no OK line", out)
	}

	// Ed25519 keys absent: must still refuse.
	emptyDir := filepath.Join(t.TempDir(), "empty-keys")
	if err := os.MkdirAll(emptyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dist2 := mkDist(t)
	cmd = exec.Command("bash", script, dist2)
	cmd.Env = append(c8r2MissingKeystoreEnv(t, emptyDir), "JAVA_HOME="+javaHome)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("regenerate-tools-manifest.sh succeeded with no Ed25519 keys, want refusal:\n%s", out)
	} else if !strings.Contains(string(out), "missing key file") {
		t.Errorf("regenerate refusal does not name the missing key file:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dist2, ".aixfy-tools-manifest.json")); !os.IsNotExist(err) {
		t.Error("regenerate with no keys still wrote a manifest")
	}
}

// TestPackageShC8R2ManifestOnlyGate (C8R2-02, text pins): the
// manifest-generation gate in package.sh and the check inside
// regenerate-tools-manifest.sh must both use the manifest-only
// Ed25519 check, not the full key check — and the full check must
// stay where jars are actually signed.
func TestPackageShC8R2ManifestOnlyGate(t *testing.T) {
	repoRoot := c5RepoRoot(t)

	sh, err := os.ReadFile(filepath.Join(repoRoot, "package.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shText := string(sh)
	if !strings.Contains(shText, "jarsec_check_manifest_keys") {
		t.Error("package.sh manifest gate (C8R2-02) does not use jarsec_check_manifest_keys")
	}
	if strings.Contains(shText, "jarsec_check_keys") {
		t.Error("package.sh still gates the manifest step on the full jarsec_check_keys (C8R2-02)")
	}

	regen, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "regenerate-tools-manifest.sh"))
	if err != nil {
		t.Fatal(err)
	}
	regenText := string(regen)
	if !strings.Contains(regenText, "jarsec_check_manifest_keys") {
		t.Error("regenerate-tools-manifest.sh (C8R2-02) does not use jarsec_check_manifest_keys")
	}
	if strings.Contains(regenText, "jarsec_check_keys") {
		t.Error("regenerate-tools-manifest.sh still calls the full jarsec_check_keys (C8R2-02)")
	}

	keys, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "jar-security-keys.sh"))
	if err != nil {
		t.Fatal(err)
	}
	keysText := string(keys)
	start := strings.Index(keysText, "jarsec_check_manifest_keys() {")
	if start < 0 {
		t.Fatal("jar-security-keys.sh has no jarsec_check_manifest_keys (C8R2-02)")
	}
	rest := keysText[start:]
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		t.Fatal("jarsec_check_manifest_keys body is unterminated")
	}
	body := rest[:end]
	if !strings.Contains(body, "ed25519-private.pem ed25519-public.pem") {
		t.Errorf("jarsec_check_manifest_keys does not check exactly the Ed25519 keypair:\n%s", body)
	}
	for _, notWant := range []string{"JARSIGN", "hmac"} {
		if strings.Contains(body, notWant) {
			t.Errorf("jarsec_check_manifest_keys must not touch %q:\n%s", notWant, body)
		}
	}

	// The full check stays where jars are actually signed.
	// C8R3-01: release.sh is NOT in this list — it signs no jar
	// (its only key uses are jarsec_kid + manifest sign/verify),
	// so it gates on jarsec_check_release_manifest_keys instead.
	for _, path := range []string{
		filepath.Join(repoRoot, "scripts", "rebuild-processor-jar.sh"),
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "jarsec_check_keys") {
			t.Errorf("%s no longer uses the full jarsec_check_keys where jars are signed (C8R2-02 over-narrowed)", path)
		}
	}

	// C8R3-01: release.sh gates its manifest step on the
	// release-manifest check (Ed25519 pair + hmac-kid), not the
	// full check — it never signs a jar.
	release, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	releaseText := string(release)
	if !strings.Contains(releaseText, "jarsec_check_release_manifest_keys") {
		t.Error("release.sh manifest gate (C8R3-01) does not use jarsec_check_release_manifest_keys")
	}
	if strings.Contains(releaseText, "jarsec_check_keys") {
		t.Error("release.sh still gates the manifest step on the full jarsec_check_keys (C8R3-01)")
	}

	// package.bat: the batch check must cover only the two
	// Ed25519 files, and must hand the checked location to the
	// bash step as AIXFY_KEY_DIR — the script resolves keys under
	// Git Bash $HOME by default, which need not be %USERPROFILE%.
	bat, err := os.ReadFile(filepath.Join(repoRoot, "package.bat"))
	if err != nil {
		t.Fatal(err)
	}
	batText := string(bat)
	regenIdx := strings.Index(batText, "regenerate-tools-manifest.sh")
	if regenIdx < 0 {
		t.Fatal("package.bat has no manifest step")
	}
	step := batText[regenIdx:]
	if !strings.Contains(step, "AIXFY_KEY_DIR=!KEY_DIR:") {
		t.Error("package.bat does not hand the checked key dir to the bash step as AIXFY_KEY_DIR (C8R2-02)")
	}
	forLine := ""
	for _, line := range strings.Split(batText, "\n") {
		if strings.Contains(line, "for %%k in (") {
			forLine = line
			break
		}
	}
	if forLine == "" {
		t.Fatal("package.bat manifest key check loop not found")
	}
	if !strings.Contains(forLine, "ed25519-private.pem ed25519-public.pem") {
		t.Errorf("package.bat key check is not the manifest-only Ed25519 pair: %q", strings.TrimSpace(forLine))
	}
	if strings.Contains(forLine, "hmac-secret") || strings.Contains(forLine, "hmac-kid") {
		t.Errorf("package.bat key check still requires HMAC files the manifest path never uses: %q", strings.TrimSpace(forLine))
	}
}
