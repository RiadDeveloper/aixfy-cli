package commands

import (
	"os"
	"path/filepath"
	"testing"
)

// publishAix (P1-03): the 4 MB gate runs on the temp file BEFORE
// the rename, so an oversize build deletes only the temp file and
// leaves the previous good .aix in place. A passing build still
// publishes atomically.
func TestPublishAixOversizeKeepsPreviousGoodAix(t *testing.T) {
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
	if err := publishAix(tmp, final, nil); err == nil {
		t.Fatalf("oversize publish succeeded, want the 4 MB gate error")
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("oversize temp file was not deleted: %v", err)
	}
	kept, err := os.ReadFile(final)
	if err != nil {
		t.Fatalf("previous good .aix is gone after an oversize build: %v", err)
	}
	if string(kept) != string(good) {
		t.Fatalf("previous good .aix changed after an oversize build")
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
	if err := publishAix(tmp, final, nil); err != nil {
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
	if err := publishAix(filepath.Join(dir, "missing.aix.tmp"), final, nil); err == nil {
		t.Fatalf("publish of a missing temp file succeeded")
	}
	if got, err := os.ReadFile(final); err != nil || string(got) != "previous-good-aix" {
		t.Fatalf("previous good .aix changed after a failed publish: %q, %v", got, err)
	}
}
