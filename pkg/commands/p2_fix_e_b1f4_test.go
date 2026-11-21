package commands

// P2 fix-E repro test (2026-11-21, T4 B1 F4): a build without -b and
// without docs left the previous build's block images in out/blocks
// — stale PNGs shipped as if they were current. A build that does
// not generate block images must clear the generated tree.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFixE_StaleBlockImagesRemoved(t *testing.T) {
	dir := t.TempDir()
	// A previous build's generated images.
	stale := filepath.Join(dir, "out", "blocks", "appinventor", "components.png")
	if err := os.MkdirAll(filepath.Dir(stale), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("old png"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := removeStaleBlockImages(dir); err != nil {
		t.Fatalf("removeStaleBlockImages: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out", "blocks")); !os.IsNotExist(err) {
		t.Fatalf("out/blocks must be gone after a build that does not generate block images")
	}
}

func TestFixE_StaleBlockImagesMissingIsOK(t *testing.T) {
	// A project that never generated images must not fail.
	if err := removeStaleBlockImages(t.TempDir()); err != nil {
		t.Fatalf("removeStaleBlockImages on a fresh dir: %v", err)
	}
}
