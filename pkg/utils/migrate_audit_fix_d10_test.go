package utils

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Audit 2026-11-21, migrate-template batch, D10.
// The test FAILS on the unfixed code (the bug, reproduced) and PASSES
// after the fix.

func TestAuditD10ExtractAssetsFailureWarns(t *testing.T) {
	// D10: ExtractAixAssets failure is swallowed with no log at all.
	// The .aix below is valid metadata-wise, but its assets entries
	// cannot be extracted: "assets/sub" is a file, so creating
	// "assets/sub/icon.png" fails.
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	writeAuditTemplateSources(t, filepath.Join(tmpl, "src"))
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(`<project name="TestExt"/>`), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(tmpDir, "TestExt.aix")
	writeAuditAix(t, aixPath, [][2]string{
		{"TestExt/assets/sub", "not a directory"},
		{"TestExt/assets/sub/icon.png", "png-bytes"},
	})

	cwd := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}

	// Capture stderr around the migration: the warning must show up.
	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	_, migErr := MigrateTemplateLegacy(filepath.Join(tmpl, "build.xml"), aixPath, false, 0, cwd, nil, nil)
	w.Close()
	os.Stderr = oldStderr
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatal(err)
	}
	if migErr != nil {
		t.Fatalf("migration should warn, not fail: %v", migErr)
	}
	if !strings.Contains(strings.ToLower(buf.String()), "warning") || !strings.Contains(strings.ToLower(buf.String()), "asset") {
		t.Fatalf("expected a warning about the failed asset extraction on stderr, got %q", buf.String())
	}
}
