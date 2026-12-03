package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/services"
)

// publishAix: oversize is a warning, not a failure (see
// aixSizeWarning) — an oversize .aix is published like any other
// and replaces the previous one. A passing build still publishes
// atomically.
func TestPublishAixOversizePublishesAndReplacesPrevious(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "com.example.myext.aix")
	tmp := final + ".tmp"
	good := []byte("previous-good-aix")
	if err := os.WriteFile(final, good, 0644); err != nil {
		t.Fatalf("write previous .aix: %v", err)
	}
	// One byte over the 4 MB limit.
	big := make([]byte, MaxAixSizeBytes+1)
	if err := os.WriteFile(tmp, big, 0644); err != nil {
		t.Fatalf("write oversize tmp: %v", err)
	}
	if err := publishAix(tmp, final); err != nil {
		t.Fatalf("oversize publish failed, want success with a warning: %v", err)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind after publish: %v", err)
	}
	got, err := os.ReadFile(final)
	if err != nil {
		t.Fatalf("read published .aix: %v", err)
	}
	if len(got) != len(big) {
		t.Fatalf("published .aix has wrong size: %d, want %d (the oversize build)", len(got), len(big))
	}
}

func TestPublishAixSmallPublishes(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "com.example.myext.aix")
	tmp := final + ".tmp"
	good := []byte("previous-good-aix")
	if err := os.WriteFile(final, good, 0644); err != nil {
		t.Fatalf("write previous .aix: %v", err)
	}
	if err := os.WriteFile(tmp, []byte("new-small-aix"), 0644); err != nil {
		t.Fatalf("write tmp: %v", err)
	}
	if err := publishAix(tmp, final); err != nil {
		t.Fatalf("small publish failed: %v", err)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind after publish: %v", err)
	}
	got, err := os.ReadFile(final)
	if err != nil {
		t.Fatalf("read published .aix: %v", err)
	}
	if string(got) != "new-small-aix" {
		t.Fatalf("published .aix has wrong content: %q", got)
	}
}

func TestPublishAixMissingTmpFailsWithoutTouchingFinal(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "com.example.myext.aix")
	if err := os.WriteFile(final, []byte("previous-good-aix"), 0644); err != nil {
		t.Fatalf("write previous .aix: %v", err)
	}
	if err := publishAix(filepath.Join(dir, "missing.aix.tmp"), final); err == nil {
		t.Fatalf("publish of a missing temp file succeeded")
	}
	if got, err := os.ReadFile(final); err != nil || string(got) != "previous-good-aix" {
		t.Fatalf("previous good .aix changed after a failed publish: %q, %v", got, err)
	}
}

// publishShrinkMapping (A-L2): the mapping is published through a
// temp file + rename, fsynced before the rename like the other
// writers — so a crash in the window cannot leave a truncated
// mapping beside a published .aix. The sync itself is not
// observable from a unit test; this pins the observable half:
// the mapping lands complete, replaces the previous one, leaves
// no temp file behind, and a non-shrunk build removes a stale one.
func TestPublishShrinkMappingPublishesAndReplacesPrevious(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}

	aixFile := filepath.Join(dir, "com.example.myext.aix")
	mappingPath := aixFile[:len(aixFile)-len(".aix")] + ".mapping.txt"
	if err := os.WriteFile(mappingPath, []byte("stale mapping"), 0644); err != nil {
		t.Fatalf("write stale mapping: %v", err)
	}
	srcMapping := filepath.Join(dir, "build.mapping.txt")
	if err := os.WriteFile(srcMapping, []byte("new mapping\n"), 0644); err != nil {
		t.Fatalf("write source mapping: %v", err)
	}
	bc.shrinkMapping = srcMapping
	if err := bc.publishShrinkMapping(aixFile); err != nil {
		t.Fatalf("publishShrinkMapping: %v", err)
	}
	if _, err := os.Stat(mappingPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp mapping left behind after publish: %v", err)
	}
	got, err := os.ReadFile(mappingPath)
	if err != nil {
		t.Fatalf("read published mapping: %v", err)
	}
	if string(got) != "new mapping\n" {
		t.Fatalf("published mapping has wrong content: %q", got)
	}
}

func TestPublishShrinkMappingRemovesStaleWhenNotShrunk(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}

	aixFile := filepath.Join(dir, "com.example.myext.aix")
	mappingPath := aixFile[:len(aixFile)-len(".aix")] + ".mapping.txt"
	if err := os.WriteFile(mappingPath, []byte("stale mapping"), 0644); err != nil {
		t.Fatalf("write stale mapping: %v", err)
	}
	bc.shrinkMapping = ""
	if err := bc.publishShrinkMapping(aixFile); err != nil {
		t.Fatalf("publishShrinkMapping: %v", err)
	}
	if _, err := os.Stat(mappingPath); !os.IsNotExist(err) {
		t.Fatalf("stale mapping still present after a non-shrunk build: %v", err)
	}
}
