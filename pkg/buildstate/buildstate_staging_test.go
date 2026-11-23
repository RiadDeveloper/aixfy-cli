package buildstate

import (
	"os"
	"path/filepath"
	"testing"
)

// Phase 4 (2026-11-23): a build killed mid-relocation left a stale
// `.AndroidRuntime.jar.relocated.*.tmp` in .AIXFY/build/raw/files/.
// The fingerprint did not cover the staging dir, so the next build
// packed the stray into the .aix and the build after that skipped as
// "up to date" with the poisoned output. The fingerprint must cover
// the staged files themselves — but never the scratch files, which
// the sweep removes before packaging.

func TestFingerprintCoversStagingDir(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	rawFiles := filepath.Join(fs.BuildRawDir(), "files")
	if err := os.MkdirAll(rawFiles, 0755); err != nil {
		t.Fatalf("mkdir raw/files: %v", err)
	}
	artJar := filepath.Join(rawFiles, "AndroidRuntime.jar")

	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	// Staging a real file changes the fingerprint.
	if err := os.WriteFile(artJar, []byte("runtime-v1"), 0644); err != nil {
		t.Fatalf("write staged jar: %v", err)
	}
	staged, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after staging: %v", err)
	}
	if staged == base {
		t.Fatalf("staging a file in .AIXFY/build/raw did not change the fingerprint")
	}
	// Editing the staged file changes it again.
	if err := os.WriteFile(artJar, []byte("runtime-v2"), 0644); err != nil {
		t.Fatalf("rewrite staged jar: %v", err)
	}
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after staged edit: %v", err)
	}
	if edited == staged {
		t.Fatalf("editing a staged file did not change the fingerprint")
	}
	// A stale scratch file in the same directory must NOT change
	// it: scratch is swept before packaging and never ships, so
	// hashing it would force a rebuild for a file that is gone
	// by the time the build runs.
	stray := filepath.Join(rawFiles, ".AndroidRuntime.jar.relocated.987654321.tmp")
	if err := os.WriteFile(stray, []byte("stale-relocator-temp"), 0644); err != nil {
		t.Fatalf("write stray tmp: %v", err)
	}
	copyTmp := filepath.Join(rawFiles, ".aixfy-copy-123456")
	if err := os.WriteFile(copyTmp, []byte("stale-copy-temp"), 0644); err != nil {
		t.Fatalf("write stray copy tmp: %v", err)
	}
	withStrays, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint with strays: %v", err)
	}
	if withStrays != edited {
		t.Fatalf("stale scratch files in the staging dir changed the fingerprint")
	}
	// Removing the staged file returns the fingerprint to base:
	// an empty staging dir contributes nothing.
	if err := os.Remove(artJar); err != nil {
		t.Fatalf("remove staged jar: %v", err)
	}
	if err := os.Remove(stray); err != nil {
		t.Fatalf("remove stray: %v", err)
	}
	if err := os.Remove(copyTmp); err != nil {
		t.Fatalf("remove copy tmp: %v", err)
	}
	clean, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after cleanup: %v", err)
	}
	if clean != base {
		t.Fatalf("fingerprint after removing staged files != base fingerprint")
	}
}
