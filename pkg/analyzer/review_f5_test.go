package analyzer

// Batch F5 (review round 2026-12-02): R-09 (a path blocked by a
// file is diagnosed as "could not be checked" without naming
// the blocking file).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/blocks"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// R-09: assets/foo is a FILE, so Stat(assets/foo/bar.png) fails
// with ENOTDIR — the diagnostic must name the blocking file,
// not just say the entry "could not be checked".
func TestR09_BlockedPathNamesBlockingFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "foo"), []byte("x"), 0644); err != nil {
		t.Fatalf("write foo: %v", err)
	}
	fs := &services.FileService{Cwd: dir}
	blocker := filepath.Join(dir, "assets", "foo")

	// The aixfy.yml asset (ERROR level).
	cfg := &config.Config{Assets: []string{"foo/bar.png"}}
	diags := (&AssetIntegrityRule{}).Check(fs, cfg, nil, nil)
	if len(diags) != 1 || diags[0].Level != "ERROR" {
		t.Fatalf("blocked asset must be one ERROR, got %+v", diags)
	}
	if !strings.Contains(diags[0].Message, blocker) {
		t.Fatalf("blocked-asset diagnostic must name the blocking file %q, got %q", blocker, diags[0].Message)
	}

	// The icon (WARNING level).
	diags = (&AssetIntegrityRule{}).Check(fs, nil,
		[]blocks.ComponentMetadata{{Name: "Comp", IconName: "foo/bar.png"}}, nil)
	if len(diags) != 1 || diags[0].Level != "WARNING" {
		t.Fatalf("blocked icon must be one WARNING, got %+v", diags)
	}
	if !strings.Contains(diags[0].Message, blocker) {
		t.Fatalf("blocked-icon diagnostic must name the blocking file %q, got %q", blocker, diags[0].Message)
	}
}

// R-09: blockingFile itself — the nearest existing ancestor
// that is a file, "" when the path is merely missing.
func TestR09_BlockingFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "foo"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := blockingFile(filepath.Join(dir, "assets", "foo", "bar.png")); got != filepath.Join(dir, "assets", "foo") {
		t.Errorf("blockingFile(assets/foo/bar.png) = %q, want assets/foo", got)
	}
	if got := blockingFile(filepath.Join(dir, "assets", "missing", "bar.png")); got != "" {
		t.Errorf("blockingFile(missing path) = %q, want empty", got)
	}
	if pathBlockedByFile(filepath.Join(dir, "assets", "missing", "bar.png")) {
		t.Errorf("pathBlockedByFile(missing path) = true, want false")
	}
}
