package commands

// P2 fix-E repro test (2026-11-21, T4 aarrename 3g): checkNativeNames
// silently skipped an unreadable .so (and swallowed walk errors), so
// native code that finds classes by name shipped unchecked.

import (
	"aixfy/pkg/services"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFixE_CheckNativeNamesUnreadableSo(t *testing.T) {
	dir := t.TempDir()
	jniDir := filepath.Join(dir, "jni", "arm64-v8a")
	if err := os.MkdirAll(jniDir, 0755); err != nil {
		t.Fatal(err)
	}
	// A dangling symlink: ReadFile fails, so the old code skipped it
	// silently and reported no offenders.
	if err := os.Symlink(filepath.Join(dir, "does-not-exist.so"), filepath.Join(jniDir, "libfoo.so")); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	writeFixEClassesJar(t, filepath.Join(dir, "classes.jar"), "com/foo/Bar.class")
	bc := &BuildCommand{lgr: services.NewLogger()}
	err := bc.checkNativeNames(dir, nil)
	if err == nil {
		t.Fatalf("an unreadable .so must fail the JNI check loudly, not be skipped silently")
	}
	if !strings.Contains(err.Error(), "libfoo.so") {
		t.Fatalf("the error must name the unreadable .so: %v", err)
	}
}
