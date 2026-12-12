package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// Docs/blocks overlap tests: the job generates the same outputs
// as the sequential path, propagates errors at join, joins
// idempotently, and cleans stale images when neither docs nor
// blocks are wanted.

const overlapComponentsJSON = `[{"name":"Demo","type":"com.example.Demo","version":"1","description":"demo","methods":[{"name":"Greet","description":"greets","params":[]}],"events":[],"blockProperties":[],"designerProperties":[]}]`

func overlapFixture(t *testing.T) (*BuildCommand, string) {
	t.Helper()
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	raw := fs.BuildRawDir()
	if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(overlapComponentsJSON), 0644); err != nil {
		t.Fatal(err)
	}
	return &BuildCommand{fs: fs}, dir
}

func TestDocsBlocksJobGeneratesAndJoinsIdempotently(t *testing.T) {
	bc, dir := overlapFixture(t)
	cfg := &config.Config{GenDocs: true}
	job := bc.startDocsBlocks(cfg)
	if err := job.join(); err != nil {
		t.Fatalf("join: %v", err)
	}
	if err := job.join(); err != nil {
		t.Fatalf("second join must return the same result: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out", "documentation.md")); err != nil {
		t.Errorf("documentation.md not generated: %v", err)
	}
	found := false
	_ = filepath.Walk(filepath.Join(dir, "out", "blocks"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			found = true
		}
		return nil
	})
	if !found {
		t.Error("no block images generated")
	}
}

func TestDocsBlocksJobErrorPropagatesAtJoin(t *testing.T) {
	bc, _ := overlapFixture(t)
	// Unknown target platform fails docs generation loudly; the
	// error must surface at join, not be lost on the goroutine.
	cfg := &config.Config{GenDocs: true, TargetPlatform: "no-such-builder"}
	job := bc.startDocsBlocks(cfg)
	if err := job.join(); err == nil {
		t.Fatal("join must return the docs generation error")
	}
	if err := job.join(); err == nil {
		t.Fatal("second join must return the same error")
	}
}

func TestDocsBlocksJobCleansStaleImages(t *testing.T) {
	bc, dir := overlapFixture(t)
	stale := filepath.Join(dir, "out", "blocks", "appinventor", "Old.png")
	if err := os.MkdirAll(filepath.Dir(stale), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("stale"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{GenDocs: false}
	job := bc.startDocsBlocks(cfg)
	if err := job.join(); err != nil {
		t.Fatalf("join: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out", "blocks")); !os.IsNotExist(err) {
		t.Errorf("stale out/blocks must be removed, stat err = %v", err)
	}
}
