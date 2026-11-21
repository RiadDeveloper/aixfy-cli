package commands

// P2 fix-E repro tests (2026-11-21, T4 docs):
// 2f — the :aix-size: substitution in build.go ignored its WriteFile
//      error (`_ =`), so a failed write silently left the placeholder
//      in the published docs. The write must fail loudly (and
//      atomically — the docs stay untouched, not truncated).
// (3a-3h, resdefs macro, metadata, aar.go HTML, default_args,
// app_assets tests join this file with their own fixes below.)

import (
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestFixE_DocsSizePlaceholderWriteFailure(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	docs := "Extension Size: :aix-size: KB\n"
	docPath := filepath.Join(outDir, "documentation.md")
	if err := os.WriteFile(docPath, []byte(docs), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(dir, "test.aix")
	if err := os.WriteFile(aixPath, make([]byte, 2048), 0644); err != nil {
		t.Fatal(err)
	}
	// Shrink the file-size limit so the rewrite cannot be written.
	var oldLimit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &oldLimit); err != nil {
		t.Skipf("cannot read RLIMIT_FSIZE: %v", err)
	}
	signal.Ignore(syscall.SIGXFSZ)
	t.Cleanup(func() {
		signal.Reset(syscall.SIGXFSZ)
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &oldLimit); err != nil {
			t.Logf("restore RLIMIT_FSIZE: %v", err)
		}
	})
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 16, Max: oldLimit.Max}); err != nil {
		t.Skipf("cannot set RLIMIT_FSIZE: %v", err)
	}
	err := updateDocsSizePlaceholder(outDir, aixPath)
	if err == nil {
		t.Fatalf("a failed docs-size write must fail loudly, not silently leave the :aix-size: placeholder")
	}
	after, readErr := os.ReadFile(docPath)
	if readErr != nil {
		t.Fatalf("docs must still exist after a failed write: %v", readErr)
	}
	if string(after) != docs {
		t.Fatalf("a failed docs-size write must leave the docs untouched, got %q", after)
	}
}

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
