package commands

// P2 fix-E repro tests (2026-11-21, T4 docs):
// 2f — the :aix-size: substitution in build.go ignored its WriteFile
//      error (`_ =`), so a failed write silently left the placeholder
//      in the published docs. The write must fail loudly (and
//      atomically — the docs stay untouched, not truncated). (The
//      RLIMIT failure test for it moved to p2_fix_f_rlimit_test.go:
//      it now runs in a helper subprocess so the file-size limit
//      can never break the test binary's own log writes.)
// (3a-3h, resdefs macro, metadata, aar.go HTML, default_args,
// app_assets tests join this file with their own fixes below.)

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFixE_DocsSizePlaceholderSuccess(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "documentation.md"), []byte("Extension Size: :aix-size: KB\n"), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(dir, "test.aix")
	if err := os.WriteFile(aixPath, make([]byte, 2048), 0644); err != nil {
		t.Fatal(err)
	}
	if err := updateDocsSizePlaceholder(outDir, aixPath); err != nil {
		t.Fatalf("updateDocsSizePlaceholder: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(outDir, "documentation.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), "Extension Size: 2.00 KB") {
		t.Fatalf("placeholder must be replaced with the real size, got %q", after)
	}
	if strings.Contains(string(after), ":aix-size:") {
		t.Fatalf("no placeholder must remain, got %q", after)
	}
}
