package commands

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Review cycle 8, area C: installer / uninstall / upgrade /
// release scripts + jar security. Each test pins one C8 finding;
// see ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-c.md.

// c8ThrowawayKeyDir creates a scratch jar-security key dir with a
// fresh throwaway Ed25519 keypair (+ hmac files, for the
// regenerate path) — never the real signing keys.
func c8ThrowawayKeyDir(t *testing.T) string {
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
	// Only existence matters on these paths (regenerate signs the
	// manifest; it never mints a token), but keep them
	// well-shaped: base64 of 32 zero bytes.
	if err := os.WriteFile(filepath.Join(keyDir, "hmac-secret.b64"), []byte(strings.Repeat("A", 43)+"="), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keyDir, "hmac-kid"), []byte("test-kid"), 0o600); err != nil {
		t.Fatal(err)
	}
	return keyDir
}

// c8SignManifest signs manifest with the throwaway key in keyDir,
// writing manifest.sig next to it (base64, one line — the shape
// jarsec_sign_manifest produces).
func c8SignManifest(t *testing.T, keyDir, manifest string) {
	t.Helper()
	script := `set -euo pipefail
openssl pkeyutl -sign -inkey "$1/ed25519-private.pem" -rawin -in "$2" 2>/dev/null | openssl base64 -A > "$2.sig"`
	cmd := exec.Command("bash", "-c", script, "sign", keyDir, manifest)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("signing throwaway manifest: %v\n%s", err, out)
	}
}

// c8RunVerify runs jarsec_verify_manifest from the repo script
// under `set -e` against manifest, with the throwaway key dir.
// It returns the combined output and the script's error.
func c8RunVerify(t *testing.T, keyDir, manifest string) (string, error) {
	t.Helper()
	script := "set -euo pipefail\n" +
		"source \"$1\"\n" +
		"jarsec_verify_manifest \"$2\"\n" +
		"echo VERIFY-RETURNED\n"
	cmd := exec.Command("bash", "-c", script, "verify",
		filepath.Join(c5RepoRoot(t), "scripts", "jar-security-keys.sh"), manifest)
	cmd.Env = append(os.Environ(), "AIXFY_KEY_DIR="+keyDir)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestJarsecVerifyManifestInvalidPrintsInvalid (C8-01):
// jarsec_verify_manifest's failure path used to be dead code under
// `set -e` — a bare failing openssl exited the shell before `local
// rc=$?` ran, so a bad signature killed the release with no INVALID
// message. The verifier must print the diagnosis (and clean up its
// temp file) for both failure shapes: a decodable-but-wrong
// signature (pkeyutl fails) and an undecodable .sig (base64 fails).
// Throwaway keys only, in a scratch dir — never the real keys.
func TestJarsecVerifyManifestInvalidPrintsInvalid(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	keyDir := c8ThrowawayKeyDir(t)
	work := t.TempDir()
	manifest := filepath.Join(work, "manifest.json")
	if err := os.WriteFile(manifest, []byte("{\"files\":{}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	c8SignManifest(t, keyDir, manifest)

	// Happy path still works (the fix must not break success).
	out, err := c8RunVerify(t, keyDir, manifest)
	if err != nil {
		t.Fatalf("valid signature: verify failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "manifest signature OK") || !strings.Contains(out, "VERIFY-RETURNED") {
		t.Errorf("valid signature: want OK + return, got %q", out)
	}

	// Corrupted signature: flip the first base64 char so the .sig
	// still decodes but no longer verifies.
	sig, err := os.ReadFile(manifest + ".sig")
	if err != nil {
		t.Fatal(err)
	}
	if len(sig) == 0 {
		t.Fatal("signed .sig is empty")
	}
	flipped := make([]byte, len(sig))
	copy(flipped, sig)
	if flipped[0] == 'A' {
		flipped[0] = 'B'
	} else {
		flipped[0] = 'A'
	}
	if err := os.WriteFile(manifest+".sig", flipped, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = c8RunVerify(t, keyDir, manifest)
	if err == nil {
		t.Errorf("corrupted signature: verify succeeded, want failure\n%s", out)
	}
	if !strings.Contains(out, "manifest signature INVALID") {
		t.Errorf("corrupted signature: output %q does not print the INVALID diagnosis (C8-01)", out)
	}
	if strings.Contains(out, "VERIFY-RETURNED") {
		t.Errorf("corrupted signature: the caller kept running after the failed verify:\n%s", out)
	}

	// Undecodable .sig: base64 -d fails instead of pkeyutl.
	if err := os.WriteFile(manifest+".sig", []byte("!!!not-base64!!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = c8RunVerify(t, keyDir, manifest)
	if err == nil {
		t.Errorf("undecodable signature: verify succeeded, want failure\n%s", out)
	}
	if !strings.Contains(out, "manifest signature INVALID") {
		t.Errorf("undecodable signature: output %q does not print the INVALID diagnosis (C8-01)", out)
	}
}

// TestReleaseShC8VersionValidation (C8-02): release.sh accepted
// any version argument — the only gate was the mismatch warning +
// confirm, and --yes skips confirm, so `./release.sh --yes banana`
// would build, tag and publish `banana` on both repos. The
// argument must be shape-validated the way the installers do
// (C3-L1 / normalizeReleaseTag) and normalised to the v-prefixed
// tag before anything builds.
func TestReleaseShC8VersionValidation(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	repoRoot := c5RepoRoot(t)
	data, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	// Text pin: the shape check + normalisation exist, before the
	// mismatch warning (which must stay for a well-formed but
	// different version).
	for _, want := range []string{
		`grep -Eq '^[0-9]+(\.[0-9]+)*([-+][0-9A-Za-z.-]+)?$'`,
		`VERSION="v$_version_num"`,
		`if [ "$VERSION" != "v$PKG_VERSION" ]`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("release.sh version validation (C8-02) is missing %q", want)
		}
	}
	shape := strings.Index(text, `grep -Eq '^[0-9]+`)
	warn := strings.Index(text, `if [ "$VERSION" != "v$PKG_VERSION" ]`)
	if shape < 0 || warn < 0 || shape > warn {
		t.Error("release.sh must shape-validate the version before the mismatch warning (C8-02)")
	}

	// Live: bad versions fail loudly, before any build step.
	for _, bad := range []string{"banana", "latest", "v", "vv1.0.0", "1.0.0/x", "v1.0.0 "} {
		cmd := exec.Command("bash", filepath.Join(repoRoot, "scripts", "release.sh"), "--yes", bad)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Errorf("release.sh --yes %q succeeded, want failure", bad)
		}
		if !strings.Contains(string(out), "invalid version") {
			t.Errorf("release.sh --yes %q: output %q does not say 'invalid version'", bad, out)
		}
	}
}

// TestReleaseShC8UserDataTopLevel (C8-03): the tools-archive
// user-data check used `(^|/)(dependencies|repository|cache)/`,
// which cannot see a top-level entry — `unzip -l` lines start
// with spaces before the name, so `^` never matches and a
// top-level entry has no `/` before its name. The pattern must
// match on the name field (preceded by a space or a slash), and
// the three top-level line shapes must trip it.
func TestReleaseShC8UserDataTopLevel(t *testing.T) {
	if _, err := exec.LookPath("grep"); err != nil {
		t.Skip("grep not on PATH")
	}
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "scripts", "release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	// Extract the pattern the script actually uses, so this pins
	// the script text rather than a hardcoded copy of it.
	idx := strings.Index(text, "dependencies|repository|cache")
	if idx < 0 {
		t.Fatal("release.sh has no tools-archive user-data check")
	}
	marker := "grep -Eq '"
	start := strings.LastIndex(text[:idx], marker)
	if start < 0 {
		t.Fatal("release.sh user-data check has no grep -Eq pattern")
	}
	rest := text[start+len(marker):]
	end := strings.Index(rest, "'")
	if end < 0 {
		t.Fatal("release.sh user-data check pattern is unterminated")
	}
	pattern := rest[:end]
	if pattern != `(^|[/ ])(dependencies|repository|cache)/` {
		t.Errorf("release.sh user-data pattern = %q, want the name-field pattern (^|[/ ])(dependencies|repository|cache)/ (C8-03)", pattern)
	}
	match := func(line string) bool {
		cmd := exec.Command("grep", "-Eq", pattern)
		cmd.Stdin = strings.NewReader(line + "\n")
		return cmd.Run() == nil
	}
	for _, line := range []string{
		"        0  2026-12-04 00:00   dependencies/",
		"     1234  2026-12-04 00:00   dependencies/file.txt",
		"        0  2026-12-04 00:00   cache/x",
		"        0  2026-12-04 00:00   repository/m2/x",
		"        0  2026-12-04 00:00   tools/dependencies/x",
	} {
		if !match(line) {
			t.Errorf("user-data pattern does not match %q", line)
		}
	}
	for _, line := range []string{
		"        0  2026-12-04 00:00   tools/aixfy-processor.jar",
		"        0  2026-12-04 00:00   mydependencies/x",
		"        0  2026-12-04 00:00   dependencies",
	} {
		if match(line) {
			t.Errorf("user-data pattern matched %q, want no match", line)
		}
	}
}

// TestStripInstallerPathLinesRemovesLegacySlashedLine (C8-04,
// residual of C2-L2/C3-L3, uninstall half): the pre-C2-L2
// installer wrote the PATH line with a trailing slash
// (`export PATH="$HOME/.aixfy/:$PATH"`, fish `set -gx PATH
// "<dir>/" $PATH`). The installer recognises that spelling on
// reinstall (C3-L3) but uninstall never stripped it, so the stale
// line survived forever. Mirrors the C3-L3 installer test, but
// through stripInstallerPathLines.
func TestStripInstallerPathLinesRemovesLegacySlashedLine(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	installRoot := filepath.Join(home, ".aixfy")
	rc := filepath.Join(home, ".bashrc")
	content := "# my rc\nexport FOO=1\n" +
		`export PATH="` + installRoot + `/:$PATH"` + "\n" +
		`export PATH="$HOME/.aixfy/:$PATH"` + "\n" +
		`set -gx PATH "` + installRoot + `/" $PATH` + "\n" +
		`set -gx PATH "$HOME/.aixfy/" $PATH` + "\n" +
		`export PATH="/usr/local/bin:$PATH"` + "\n"
	if err := os.WriteFile(rc, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := stripInstallerPathLines(rc, installRoot); err != nil {
		t.Fatalf("stripInstallerPathLines: %v", err)
	}
	got, err := os.ReadFile(rc)
	if err != nil {
		t.Fatal(err)
	}
	for _, slashed := range []string{
		`export PATH="` + installRoot + `/:$PATH"`,
		`export PATH="$HOME/.aixfy/:$PATH"`,
		`set -gx PATH "` + installRoot + `/" $PATH`,
		`set -gx PATH "$HOME/.aixfy/" $PATH`,
	} {
		if strings.Contains(string(got), slashed) {
			t.Errorf("rc still contains the legacy slashed line %q:\n%s", slashed, got)
		}
	}
	for _, keep := range []string{"# my rc", "export FOO=1", `export PATH="/usr/local/bin:$PATH"`} {
		if !strings.Contains(string(got), keep) {
			t.Errorf("rc lost a line that must survive uninstall: %q\n%s", keep, got)
		}
	}
}

// TestPackageShC8ManifestIntoDist (C8-05): package.sh /
// package.bat never carried the signed tools manifest into dist/,
// so the installers' --from-dir manifest copy had no producer.
// Packaging must regenerate the manifest into dist/ as the last
// step when the signing keys are available, and warn + skip when
// they are absent — never fail packaging for lack of keys, and
// never blind-copy the repo-root manifest (package.sh rebuilds
// jars first, so a stale repo-root manifest would mismatch the
// fresh dist/ jars and the R-22 gate would refuse the install).
func TestPackageShC8ManifestIntoDist(t *testing.T) {
	repoRoot := c5RepoRoot(t)
	sh, err := os.ReadFile(filepath.Join(repoRoot, "package.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shText := string(sh)
	for _, want := range []string{
		`regenerate-tools-manifest.sh" "$DIST_DIR"`,
		// C8R2-02: the gate is the manifest-only check now — the
		// manifest path uses only the Ed25519 keypair, never the
		// jarsigner keystore the full check requires.
		`jarsec_check_manifest_keys`,
		"Signing keys not available",
	} {
		if !strings.Contains(shText, want) {
			t.Errorf("package.sh manifest step (C8-05) is missing %q", want)
		}
	}
	// The regenerate step is the last packaging step: after the
	// smoke test, before the SUCCESS banner.
	smoke := strings.Index(shText, "All bundled tools present")
	regen := strings.Index(shText, "regenerate-tools-manifest.sh")
	success := strings.Index(shText, "[SUCCESS] Portable Go CLI package")
	if smoke < 0 || regen < 0 || success < 0 || !(smoke < regen && regen < success) {
		t.Error("package.sh must regenerate the tools manifest into dist/ after the smoke test, before SUCCESS (C8-05)")
	}
	// No blind copy of the repo-root manifest into dist/.
	if strings.Contains(shText, ".aixfy-tools-manifest.json") && strings.Contains(shText, "cp ") {
		for _, line := range strings.Split(shText, "\n") {
			if strings.Contains(line, "cp ") && strings.Contains(line, ".aixfy-tools-manifest.json") {
				t.Errorf("package.sh must not copy a manifest into dist/ (regenerate it instead): %q", strings.TrimSpace(line))
			}
		}
	}

	bat, err := os.ReadFile(filepath.Join(repoRoot, "package.bat"))
	if err != nil {
		t.Fatal(err)
	}
	batText := string(bat)
	for _, want := range []string{
		`regenerate-tools-manifest.sh`,
		"Signing keys not available",
		`bash `,
	} {
		if !strings.Contains(batText, want) {
			t.Errorf("package.bat manifest step (C8-05) is missing %q", want)
		}
	}
	batSmoke := strings.Index(batText, "All bundled tools present")
	batRegen := strings.Index(batText, "regenerate-tools-manifest.sh")
	batSuccess := strings.Index(batText, "[SUCCESS] Portable Go CLI package")
	if batSmoke < 0 || batRegen < 0 || batSuccess < 0 || !(batSmoke < batRegen && batRegen < batSuccess) {
		t.Error("package.bat must regenerate the tools manifest into dist/ after the smoke test, before SUCCESS (C8-05)")
	}
}

// TestRegenerateToolsManifestIntoDist (C8-05, mechanism): the
// producer the packaging step relies on —
// scripts/regenerate-tools-manifest.sh — must write a signed,
// verifiable manifest into an arbitrary root (dist/), not only
// the repo root. Throwaway keys only, in a scratch dir.
func TestRegenerateToolsManifestIntoDist(t *testing.T) {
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

	keyDir := c8ThrowawayKeyDir(t)
	// Dummy jarsigner keystore + passfile: the manifest path never
	// uses them (C8R2-02 — regenerate now gates on the manifest-only
	// Ed25519 check), but keep them present so this test still
	// proves the full-check files are not needed either way.
	ks := filepath.Join(t.TempDir(), "keystore.p12")
	if err := os.WriteFile(ks, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	pf := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(pf, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dist := filepath.Join(t.TempDir(), "dist")
	for _, d := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
		if err := os.MkdirAll(filepath.Join(dist, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dist, "tools", "dummy.jar"), []byte("jar"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", filepath.Join(c5RepoRoot(t), "scripts", "regenerate-tools-manifest.sh"), dist)
	cmd.Env = append(os.Environ(),
		"AIXFY_KEY_DIR="+keyDir,
		"AIXFY_JARSIGNER_KEYSTORE="+ks,
		"AIXFY_JARSIGNER_PASSFILE="+pf,
		"JAVA_HOME="+javaHome)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("regenerate-tools-manifest.sh into dist failed: %v\n%s", err, out)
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
	// The fresh pair verifies (the C8-01 fixed verifier).
	out, err := c8RunVerify(t, keyDir, manifest)
	if err != nil {
		t.Fatalf("fresh dist manifest does not verify: %v\n%s", err, out)
	}
	if !strings.Contains(out, "manifest signature OK") {
		t.Errorf("fresh dist manifest verify output %q has no OK line", out)
	}
}

// TestInstallShC8BlindDoctorRefusesWhenManifestInstalled (C8-06):
// the R-22 gate treated "doctor reported no manifest line" as
// warn-and-proceed even when this run staged a manifest — it could
// not tell "no manifest by design" from "doctor produced no
// verdict at all". With a manifest installed and no manifest line
// (and no ✗/⚠ jar-security line having fired), the install must
// refuse + roll back like the other gate refusals, leaving the
// previous install intact. Mirrors TestInstallShTamperedJarRollsBack.
func TestInstallShC8BlindDoctorRefusesWhenManifestInstalled(t *testing.T) {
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

	// Reinstall from a dist whose doctor reports NO manifest line
	// at all (blind gate) even though a signed manifest is staged.
	blind := fakeDist(t)
	distProcessor(t, blind, "good-processor-jar")
	distManifest(t, blind, `{"version":"good"}`, true)
	blindExe := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--help\" ]; then echo \"aixfy test binary\"; exit 0; fi\n" +
		"if [ \"$1\" = \"doctor\" ]; then echo \"doctor: all checks passed\"; exit 0; fi\n" +
		"echo \"aixfy test binary\"\n"
	if err := os.WriteFile(filepath.Join(blind, "aixfy"), []byte(blindExe), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallSh(t, home, blind, "--no-modify-path")
	if err == nil {
		t.Fatalf("blind-doctor install succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "Refusing to install") {
		t.Errorf("refused install does not say so:\n%s", out)
	}
	if !strings.Contains(out, "no manifest check") {
		t.Errorf("refused install does not name the blind gate:\n%s", out)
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

// TestInstallersC8BlindDoctorGate (C8-06, text pins): the
// no-manifest-line branch must refuse when this run installed a
// manifest and still warn when it did not — in both installers.
// The sh half is pinned live by
// TestInstallShC8BlindDoctorRefusesWhenManifestInstalled; the ps1
// half has no PowerShell in this sandbox (the live check is the CI
// windows-latest installer job).
func TestInstallersC8BlindDoctorGate(t *testing.T) {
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
		`if [ "$MANIFEST_INSTALLED" = true ]`,
		"rollback_install",
		"could not probe the signed tools manifest",
	} {
		if !strings.Contains(shGate, want) {
			t.Errorf("install.sh R-22 gate (C8-06) is missing %q", want)
		}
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
		"if ($ManifestInstalled) {",
		"Restore-Install",
		"could not probe the signed tools manifest",
	} {
		if !strings.Contains(psGate, want) {
			t.Errorf("install.ps1 R-22 gate (C8-06) is missing %q", want)
		}
	}
}

// TestSyncUpgradeCheckSharedDeadline (C8-07): the sync-time check
// used to spend one upgradeCheckTimeout per repo — mirror then
// source, sequentially, no shared deadline — so a black-holed API
// stalled a sync by up to twice the timeout. Both attempts now
// share one deadline: a black-holed API must cost at most one
// timeout for the pair.
func TestSyncUpgradeCheckSharedDeadline(t *testing.T) {
	// Black hole: accept the connection, never answer, for both
	// repos. The handler returns when the client gives up (its
	// request context is cancelled on timeout) or the server
	// closes, so no test goroutine lingers.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AIXFY_UPGRADE_API_BASE", srv.URL)

	old := upgradeCheckTimeout
	upgradeCheckTimeout = 200 * time.Millisecond
	defer func() { upgradeCheckTimeout = old }()

	start := time.Now()
	var out bytes.Buffer
	notifyNewerVersionAvailable(&out, "")
	elapsed := time.Since(start)
	if elapsed > 350*time.Millisecond {
		t.Errorf("black-holed upgrade check took %v, want under 350ms — one shared deadline for the pair, not one timeout per repo (C8-07)", elapsed)
	}
	if out.Len() != 0 {
		t.Errorf("black-holed check: want silence, got %q", out.String())
	}
}
