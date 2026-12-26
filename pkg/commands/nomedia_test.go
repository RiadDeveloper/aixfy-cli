package commands

import (
	"os"
	"path/filepath"
	"testing"
)

// A project in shared storage must keep its images out of the
// gallery: .nomedia at the root, in out/ (block PNGs live under
// out/blocks) and in .AIXFY/ (phase caches). Healing an old
// project deletes nothing.
func TestEnsureProjectNoMedia(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "out", "blocks", "appinventor", "Comp", "Method", "DoThing.png")
	if err := os.MkdirAll(filepath.Dir(old), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("png"), 0644); err != nil {
		t.Fatal(err)
	}

	ensureProjectNoMedia(dir)
	ensureProjectNoMedia(dir) // second run is a no-op, not an error

	for _, rel := range []string{".nomedia", "out/.nomedia", ".AIXFY/.nomedia"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Errorf("%s must exist: %v", rel, err)
		}
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("old block PNG must not be deleted: %v", err)
	}
	// Not inside out/blocks: the docs/blocks cache verifies that
	// tree's exact file set, and out/.nomedia already covers it.
	if _, err := os.Stat(filepath.Join(dir, "out", "blocks", ".nomedia")); !os.IsNotExist(err) {
		t.Errorf("out/blocks/.nomedia must not be written, stat err=%v", err)
	}
}
