package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Review cycle 8, round 3, area C: installer / release scripts +
// jar security. Each test pins one C8R3 finding; see
// ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-r3-c.md.

// c8r3ReleaseKeyDir creates a scratch jar-security key dir holding
// ONLY the Ed25519 keypair + hmac-kid — no hmac-secret.b64, no
// jarsigner keystore — mirroring a machine that can release (the
// release flow writes + signs manifests only) but holds no
// keystore. Throwaway keys only, never the real signing keys.
func c8r3ReleaseKeyDir(t *testing.T) string {
	t.Helper()
	keyDir := c8r2Ed25519OnlyKeyDir(t)
	if err := os.WriteFile(filepath.Join(keyDir, "hmac-kid"), []byte("c8r3-test-kid"), 0o600); err != nil {
		t.Fatal(err)
	}
	return keyDir
}

// c8r3ReleaseGateFunc reads scripts/release.sh and returns the
// key-check function the manifest gate calls (the first
// jarsec_check_* call after the keys helper is sourced). The test
// runs that exact function, so a gate that reverts to the full
// check fails here instead of passing against a hardcoded name.
func c8r3ReleaseGateFunc(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "scripts", "release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	src := strings.Index(text, `source scripts/jar-security-keys.sh`)
	if src < 0 {
		t.Fatal("release.sh does not source scripts/jar-security-keys.sh")
	}
	for _, line := range strings.Split(text[src:], "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "jarsec_check_") {
			return strings.Fields(line)[0]
		}
	}
	t.Fatal("release.sh manifest gate calls no jarsec_check_* function")
	return ""
}

// TestReleaseShC8R3ManifestOnlyGate (C8R3-01, live bash): the
// release.sh manifest gate used to call the full jarsec_check_keys,
// which also demands hmac-secret.b64 + the jarsigner keystore +
// passfile — three files the release flow never touches (it signs
// manifests only: jarsec_kid + sign/verify_manifest). With
// throwaway Ed25519 keys + hmac-kid only (keystore vars pointed
// at nonexistent paths) the gate must pass, while the full check
// in the same environment still fails (proving the gate is
// narrower); with the Ed25519 keys absent it must still refuse,
// and with hmac-kid absent it must refuse too — the plain
// manifest-only check would pass there, so the gate is not just
// jarsec_check_manifest_keys either.
func TestReleaseShC8R3ManifestOnlyGate(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	script := filepath.Join(c5RepoRoot(t), "scripts", "jar-security-keys.sh")
	gate := c8r3ReleaseGateFunc(t)
	if gate != "jarsec_check_release_manifest_keys" {
		t.Fatalf("release.sh manifest gate calls %q, want jarsec_check_release_manifest_keys (C8R3-01)", gate)
	}

	runCheck := func(t *testing.T, fn, keyDir string) (string, error) {
		t.Helper()
		check := "set -euo pipefail\nsource \"$1\"\n" + fn + "\n"
		cmd := exec.Command("bash", "-c", check, "gate-check", script)
		cmd.Env = c8r2MissingKeystoreEnv(t, keyDir)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Ed25519 keys + hmac-kid only, keystore at nonexistent
	// paths: the gate must pass.
	keyDir := c8r3ReleaseKeyDir(t)
	if out, err := runCheck(t, gate, keyDir); err != nil {
		t.Errorf("release manifest gate failed with Ed25519 keys + hmac-kid only (no keystore), want pass: %v\n%s (C8R3-01)", err, out)
	}

	// The full check in the same environment must still fail —
	// otherwise this test could not tell the gate from the full
	// check (and the old gate would pass it too).
	if out, err := runCheck(t, "jarsec_check_keys", keyDir); err == nil {
		t.Errorf("full key check passed with no keystore, want failure:\n%s", out)
	}

	// hmac-kid absent (Ed25519 keys present): the gate must
	// refuse — the plain manifest-only check would pass here.
	edOnly := c8r2Ed25519OnlyKeyDir(t)
	if out, err := runCheck(t, gate, edOnly); err == nil {
		t.Errorf("release manifest gate passed with no hmac-kid, want failure:\n%s", out)
	} else if !strings.Contains(out, "hmac-kid") {
		t.Errorf("release manifest gate failure does not name hmac-kid:\n%s", out)
	}

	// Ed25519 keys absent: the gate must still refuse.
	emptyDir := filepath.Join(t.TempDir(), "empty-keys")
	if err := os.MkdirAll(emptyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := runCheck(t, gate, emptyDir); err == nil {
		t.Errorf("release manifest gate passed with no Ed25519 keys, want failure:\n%s", out)
	} else if !strings.Contains(out, "missing key file") {
		t.Errorf("release manifest gate failure does not name the missing key file:\n%s", out)
	}
}

// TestReleaseShC8R3NoJarSigning (C8R3-01, text pins): the premise
// the gate change rests on — release.sh signs no jar and reads no
// HMAC secret — and the new check's own body must check exactly
// the Ed25519 pair + hmac-kid and touch nothing else.
func TestReleaseShC8R3NoJarSigning(t *testing.T) {
	repoRoot := c5RepoRoot(t)

	release, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	releaseText := string(release)
	for _, notWant := range []string{"jarsec_sign_jar", "jarsec_check_keys", "hmac-secret", "JARSIGN"} {
		if strings.Contains(releaseText, notWant) {
			t.Errorf("release.sh still mentions %q — the C8R3-01 premise (manifest-only) is broken", notWant)
		}
	}
	if !strings.Contains(releaseText, "jarsec_check_release_manifest_keys") {
		t.Error("release.sh manifest gate does not use jarsec_check_release_manifest_keys (C8R3-01)")
	}

	keys, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "jar-security-keys.sh"))
	if err != nil {
		t.Fatal(err)
	}
	keysText := string(keys)
	start := strings.Index(keysText, "jarsec_check_release_manifest_keys() {")
	if start < 0 {
		t.Fatal("jar-security-keys.sh has no jarsec_check_release_manifest_keys (C8R3-01)")
	}
	rest := keysText[start:]
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		t.Fatal("jarsec_check_release_manifest_keys body is unterminated")
	}
	body := rest[:end]
	if !strings.Contains(body, "ed25519-private.pem ed25519-public.pem hmac-kid") {
		t.Errorf("jarsec_check_release_manifest_keys does not check exactly the Ed25519 pair + hmac-kid:\n%s", body)
	}
	for _, notWant := range []string{"JARSIGN", "hmac-secret"} {
		if strings.Contains(body, notWant) {
			t.Errorf("jarsec_check_release_manifest_keys must not touch %q:\n%s", notWant, body)
		}
	}
}
