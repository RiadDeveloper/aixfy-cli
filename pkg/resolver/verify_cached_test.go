package resolver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// D-IMP-2: verifyCached must check .sha256 before .sha1 (stronger
// hash first). A jar whose .sha1 matches but whose .sha256 does not
// is tampered as far as the stronger hash is concerned — the old
// order returned nil on the .sha1 match and never looked at .sha256.
func TestVerifyCachedPrefersSHA256(t *testing.T) {
	content := []byte("fake jar bytes for checksum order test")
	dir := t.TempDir()
	repo := NewLocalRepository(dir, "test")
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// Matching .sha1 + WRONG .sha256: must fail on the .sha256.
	write("demo-1.0.jar.sha1", computeSHA1(content))
	write("demo-1.0.jar.sha256", strings.Repeat("0", 64))
	if err := repo.verifyCached("demo-1.0.jar", content); err == nil {
		t.Fatalf("verifyCached accepted content whose .sha256 mismatches (only .sha1 matched)")
	} else if !strings.Contains(err.Error(), ".sha256") {
		t.Fatalf("verifyCached error should name .sha256, got: %v", err)
	}

	// Both checksums correct: still resolves.
	write("demo-1.0.jar.sha256", computeSHA256(content))
	if err := repo.verifyCached("demo-1.0.jar", content); err != nil {
		t.Fatalf("verifyCached rejected content with both checksums correct: %v", err)
	}

	// .sha256 only, correct: resolves (sha1 absent is fine).
	if err := os.Remove(filepath.Join(dir, "demo-1.0.jar.sha1")); err != nil {
		t.Fatal(err)
	}
	if err := repo.verifyCached("demo-1.0.jar", content); err != nil {
		t.Fatalf("verifyCached rejected content with only a correct .sha256: %v", err)
	}

	// Tampered content against a correct .sha256: refused.
	if err := repo.verifyCached("demo-1.0.jar", []byte("tampered")); err == nil {
		t.Fatalf("verifyCached accepted tampered content against a correct .sha256")
	}

	// No checksum files at all: nothing to verify against, resolves.
	if err := os.Remove(filepath.Join(dir, "demo-1.0.jar.sha256")); err != nil {
		t.Fatal(err)
	}
	if err := repo.verifyCached("demo-1.0.jar", content); err != nil {
		t.Fatalf("verifyCached rejected content with no checksum files: %v", err)
	}
}
