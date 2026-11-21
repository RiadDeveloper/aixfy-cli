package docs

// P2 fix-E repro tests (2026-11-21, T4 docs):
// 2e — Generate returns nil when components.json is missing: a silent
//      success with no docs. It must fail loudly.
// (2a numbering gaps and 2d dash-tag filters join this file with
// their own fixes below.)

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFixE_DocsMissingComponentsJSONFails(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	// No components.json at all.
	if err := Generate(raw, dir); err == nil {
		t.Fatalf("Generate with no components.json must fail loudly, not return nil (silent success with no docs)")
	}
}
