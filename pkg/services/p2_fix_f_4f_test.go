package services

// P2 fix-F repro tests (2026-11-21, T5 4f): SystemJavaExe mutated
// the shared fs.javaHomeOverride (clear + defer-restore) to make
// JavaExe ignore the project JDK. That is a data race: a concurrent
// JavaExe call could read the cleared override and resolve the
// system JDK instead of the project's. The override must be threaded
// as a parameter instead, so SystemJavaExe never touches shared
// state. Run this test with -race: before the fix the race
// detector flags the concurrent field access; after, it is clean.

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestFixF_SystemJavaExeNoRace(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	// A fake project JDK: JavaExe must resolve java from here.
	fakeJDK := filepath.Join(dir, "fake-jdk")
	if err := os.MkdirAll(filepath.Join(fakeJDK, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"java", "javac"} {
		if err := os.WriteFile(filepath.Join(fakeJDK, "bin", name), []byte(""), 0755); err != nil {
			t.Fatal(err)
		}
	}
	fs.SetJavaHome(fakeJDK)

	// SystemJavaExe must never return the project JDK, and JavaExe
	// must always return it — even while both run concurrently.
	// (Without the fix, -race reports the data race on
	// javaHomeOverride here, and JavaExe can intermittently
	// return the system java.)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if got := fs.SystemJavaExe(); strings.Contains(got, fakeJDK) {
					t.Errorf("SystemJavaExe returned the project JDK: %s", got)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if got := fs.JavaExe(); !strings.Contains(got, fakeJDK) {
					t.Errorf("JavaExe lost the project JDK under concurrency: %s", got)
					return
				}
			}
		}()
	}
	wg.Wait()
	// The override must still be in place afterwards.
	if got := fs.JavaExe(); !strings.Contains(got, fakeJDK) {
		t.Fatalf("JavaExe after concurrent SystemJavaExe calls = %s, want the project JDK", got)
	}
}
