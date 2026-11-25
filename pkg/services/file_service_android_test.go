//go:build android

package services

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AIXFY_ANDROID_HOME pointing at a directory that holds no tool tree
// must warn at startup, naming the value — otherwise the failure
// surfaces much later as a missing android.jar / JDK that never
// names the env var as the cause. A missing directory stays silent
// (extraction has not run yet on first launch), and a real tool
// tree stays silent too.
func TestAndroidHomeWarnsWhenNotAToolTree(t *testing.T) {
	captureStdout := func(f func()) string {
		old := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		f()
		w.Close()
		os.Stdout = old
		out, _ := io.ReadAll(r)
		return string(out)
	}

	// Existing dir, no tool tree: warns.
	bad := t.TempDir()
	t.Setenv("AIXFY_ANDROID_HOME", bad)
	out := captureStdout(func() {
		if _, err := NewFileService(t.TempDir(), NewLogger()); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "AIXFY_ANDROID_HOME points at "+bad) {
		t.Fatalf("expected a warning naming %s, got %q", bad, out)
	}

	// Real tool tree: silent.
	good := t.TempDir()
	if err := os.MkdirAll(filepath.Join(good, "platform"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIXFY_ANDROID_HOME", good)
	out = captureStdout(func() {
		if _, err := NewFileService(t.TempDir(), NewLogger()); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(out, "AIXFY_ANDROID_HOME points at") {
		t.Fatalf("expected no warning for a real tool tree, got %q", out)
	}

	// Missing dir: silent (extraction has not run yet).
	t.Setenv("AIXFY_ANDROID_HOME", filepath.Join(t.TempDir(), "not-extracted-yet"))
	out = captureStdout(func() {
		if _, err := NewFileService(t.TempDir(), NewLogger()); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(out, "AIXFY_ANDROID_HOME points at") {
		t.Fatalf("expected no warning for a missing dir, got %q", out)
	}
}
