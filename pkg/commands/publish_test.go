package commands

import (
	"os"
	"path/filepath"
	"testing"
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
