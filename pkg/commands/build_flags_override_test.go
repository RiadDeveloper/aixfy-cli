package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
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

// Deleted side outputs must defeat the fingerprint skip: the
// repeat command asked for those files.
func TestMissingRequestedBuildOutputs(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	bc := &BuildCommand{fs: fs, docs: true}
	cfg := &config.Config{}
	aix := filepath.Join(dir, "out", "x.aix")
	if got := bc.missingRequestedBuildOutputs(cfg, false, false, false, false, aix); got == "" {
		t.Fatal("missing documentation.md not reported")
	}
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(filepath.Join(out, "blocks"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "documentation.md"), []byte("d"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := bc.missingRequestedBuildOutputs(cfg, false, false, false, false, aix); got == "" {
		t.Fatal("empty out/blocks not reported")
	}
	if err := os.WriteFile(filepath.Join(out, "blocks", "b.png"), []byte("p"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := bc.missingRequestedBuildOutputs(cfg, false, false, false, false, aix); got != "" {
		t.Fatalf("all outputs present, got missing %q", got)
	}
	if got := bc.missingRequestedBuildOutputs(cfg, false, true, false, false, aix); got == "" {
		t.Fatal("missing mapping not reported for an R8 build")
	}
	if got := bc.missingRequestedBuildOutputs(cfg, false, false, false, true, aix); got == "" {
		t.Fatal("missing debug intermediates not reported")
	}
}

// A fresh dependency-free project needs no project sync, even
// with no last_sync.json on disk yet.
func TestDoProjectDepsNeedSyncNoDeps(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), realRepoLib(t, dir))
	if dc.doProjectDepsNeedSync(&config.Config{}, nil) {
		t.Fatal("dependency-free project reported as needing a project sync")
	}
	cfg := &config.Config{Dependencies: []string{"com.example:demo:1.0"}}
	if !dc.doProjectDepsNeedSync(cfg, nil) {
		t.Fatal("project with an unsynced dependency reported as synced")
	}
}

func TestProguardOptimizerCrash(t *testing.T) {
	crash := []string{"Unexpected error", "java.lang.NullPointerException: Cannot invoke \"proguard.optimize.info.ClassOptimizationInfo.isSimpleEnum()\""}
	if !proguardOptimizerCrash(crash) {
		t.Fatal("optimizer NPE not detected")
	}
	if proguardOptimizerCrash([]string{"Error: missing class com.example.Foo"}) {
		t.Fatal("ordinary ProGuard error misread as optimizer crash")
	}
}
