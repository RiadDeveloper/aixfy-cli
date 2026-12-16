package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/config"
)

// --docs=false / --versioned-aix=false must override the yml
// settings for one build; without the flag the yml decides.
func TestEffectiveDocsAndVersionedOverrides(t *testing.T) {
	cfg := &config.Config{GenDocs: true, VersionedAix: true}
	bc := &BuildCommand{}
	if !bc.effectiveDocs(cfg) || !bc.effectiveVersionedAix(cfg) {
		t.Fatal("yml settings should apply when flags are absent")
	}
	bc.docsSet, bc.docs = true, false
	bc.versionedSet, bc.versionedAix = true, false
	if bc.effectiveDocs(cfg) || bc.effectiveVersionedAix(cfg) {
		t.Fatal("explicit =false flags must override the yml")
	}
	cfg = &config.Config{}
	bc.docs, bc.versionedAix = true, true
	if !bc.effectiveDocs(cfg) || !bc.effectiveVersionedAix(cfg) {
		t.Fatal("explicit =true flags must enable the outputs")
	}
	bc.docsSet, bc.versionedSet = false, false
	if !bc.effectiveDocs(cfg) || !bc.effectiveVersionedAix(cfg) {
		t.Fatal("direct bc.docs/bc.versionedAix callers must still force on")
	}
}

// A build that does not generate docs must not leave a stale
// out/documentation.md behind (its block images are removed).
func TestRemoveStaleDocumentation(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0755); err != nil {
		t.Fatal(err)
	}
	doc := filepath.Join(out, "documentation.md")
	if err := os.WriteFile(doc, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := removeStaleDocumentation(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(doc); !os.IsNotExist(err) {
		t.Fatal("stale documentation.md was not removed")
	}
	if err := removeStaleDocumentation(dir); err != nil {
		t.Fatalf("missing documentation.md must not error: %v", err)
	}
}
