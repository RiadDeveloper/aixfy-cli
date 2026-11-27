package buildstate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// D-P2-4: hashDir walked with filepath.WalkDir, which never descends
// into a symlinked directory — the link itself was handed to HashFile
// as a file, which failed with "is a directory", so the fingerprint
// errored (and the files inside the linked dir were never hashed).
// The walk must follow symlinked directories, without looping forever
// on a symlink cycle.

// TestHashDirFollowsSymlinkedDirs: a file that lives only inside a
// symlinked directory must still invalidate the fingerprint when it
// changes. The linked tree sits OUTSIDE src/, so the real directory
// alone cannot explain a fingerprint change.
func TestHashDirFollowsSymlinkedDirs(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	realDir := filepath.Join(fs.Cwd, "outside-real")
	if err := os.MkdirAll(realDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "a.txt"), []byte("v1"), 0644); err != nil {
		t.Fatal(err)
	}
	// src/link -> ../outside-real (relative, so the fixture moves).
	if err := os.Symlink(filepath.Join("..", "outside-real"), filepath.Join(fs.SrcDir(), "link")); err != nil {
		t.Fatal(err)
	}
	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint with a symlinked dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "a.txt"), []byte("v2"), 0644); err != nil {
		t.Fatal(err)
	}
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after editing inside the symlinked dir: %v", err)
	}
	if edited == base {
		t.Fatal("editing a file inside a symlinked dir did not change the fingerprint")
	}
}

// TestHashDirSymlinkCycle: a symlinked directory that points back at
// an ancestor (or a pair of links pointing at each other) must fail
// loudly instead of hanging the walk.
func TestHashDirSymlinkCycle(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	// src/loop -> . (the src dir itself).
	if err := os.Symlink(".", filepath.Join(fs.SrcDir(), "loop")); err != nil {
		t.Fatal(err)
	}
	_, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err == nil {
		t.Fatal("symlink cycle did not fail the fingerprint")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "symlink cycle") {
		t.Fatalf("symlink cycle error does not name the cycle: %v", err)
	}

	// A two-link cycle: src/cyc/x -> y and src/cyc/y -> x, both in
	// the same directory, so resolving either loops forever.
	fs2, cfg2 := fingerprintTestFS(t)
	cyc := filepath.Join(fs2.SrcDir(), "cyc")
	if err := os.MkdirAll(cyc, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("y", filepath.Join(cyc, "x")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("x", filepath.Join(cyc, "y")); err != nil {
		t.Fatal(err)
	}
	_, err = ComputeFingerprint(fs2, cfg2, FingerprintOptions{MinSdk: 7})
	if err == nil {
		t.Fatal("two-link symlink cycle did not fail the fingerprint")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "symlink cycle") {
		t.Fatalf("two-link cycle error does not name the cycle: %v", err)
	}
}
