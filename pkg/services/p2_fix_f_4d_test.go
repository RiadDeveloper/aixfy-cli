package services

// P2 fix-F repro tests (2026-11-21, T5 4d): BuildDir,
// BuildClassesDir, BuildRawDir, BuildFilesDir, BuildKaptDir,
// BuildAarsDir and TestClassesDir all ignored the os.MkdirAll
// error, so a build directory that could not be created (read-only
// parent, a file in the way) only failed later, far from the cause,
// with a confusing write error. The helpers must warn loudly at
// the failure point instead.

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fatih/color"
)

// captureStdout runs f with os.Stdout pointed at a pipe and returns
// everything f printed there.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	oldNoColor := color.NoColor
	color.NoColor = true
	defer func() { color.NoColor = oldNoColor }()

	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	f()
	w.Close()
	os.Stdout = oldStdout
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestFixF_BuildDirWarnsWhenMkdirFails(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	// A regular file where the build dir should be: MkdirAll fails
	// with "not a directory".
	blocker := filepath.Join(fs.DotAIXFYDir(), "build")
	if err := os.MkdirAll(filepath.Dir(blocker), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocker, []byte("in the way"), 0644); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		fs.BuildDir()
	})
	if !strings.Contains(out, "build") || !strings.Contains(out, "could not create") {
		t.Fatalf("a failed MkdirAll must warn loudly naming the directory, got %q", out)
	}
	// The other helpers funnel through the same path: a blocked
	// build dir must warn for them too, not silently return a
	// path that does not exist.
	out = captureStdout(t, func() {
		fs.BuildClassesDir()
	})
	if !strings.Contains(out, "could not create") {
		t.Fatalf("BuildClassesDir must warn when its MkdirAll fails, got %q", out)
	}
}
