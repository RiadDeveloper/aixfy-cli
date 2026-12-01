//go:build windows

package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// P2-4 (audit 2026-11-23 cross-platform), Windows-only half:
// maybeWarnShortPathNoop must warn once per long unshortened path
// and stay silent otherwise. This file only compiles and runs on
// Windows (Linux CI never executes it); the shared decision
// function is covered on Linux by xplat_p2_4_test.go.
func TestMaybeWarnShortPathNoop(t *testing.T) {
	prev := warnShortPathNoop
	prevWarned := shortPathNoopWarned
	defer func() {
		warnShortPathNoop = prev
		shortPathNoopWarned = prevWarned
	}()
	shortPathNoopWarned = map[string]bool{}

	var warned []string
	warnShortPathNoop = func(path string) { warned = append(warned, path) }

	long := `C:\work\` + strings.Repeat("a", 201) + `\file.java`
	maybeWarnShortPathNoop(long, long)
	maybeWarnShortPathNoop(long, long)
	if len(warned) != 1 || warned[0] != long {
		t.Fatalf("a long unshortened path must warn exactly once, got %v", warned)
	}

	// Short paths and actually-shortened paths stay silent.
	warned = nil
	maybeWarnShortPathNoop(`C:\work\file.java`, `C:\work\file.java`)
	maybeWarnShortPathNoop(long, `C:\work\ABCDEF~1\file.java`)
	if len(warned) != 0 {
		t.Fatalf("short/shortened paths must not warn, got %v", warned)
	}

	// A nil hook warns nowhere (no panic).
	warnShortPathNoop = nil
	maybeWarnShortPathNoop(long, long)
}

// Fix 2026-12-01: shortPaths must never shorten a Java/Kotlin
// source file — on Windows getShortPath turned ".java" into ".JAV"
// and javac rejected it with "invalid flag", failing every build.
// A real long-named .java file must come back unchanged. On volumes
// with 8.3 name creation disabled the syscall already returns the
// path unchanged, so the test passes vacuously there; the decision
// itself is covered on every platform by TestIsSourceFile.
func TestShortPathsLeavesSourcesUnchanged(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "SomeLongClassName.java")
	if err := os.WriteFile(src, []byte("public class SomeLongClassName {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	jar := filepath.Join(dir, "some-library.jar")
	if err := os.WriteFile(jar, []byte("PK"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := shortPaths([]string{src, jar})
	if got[0] != src {
		t.Fatalf("a .java source must not be shortened, got %q want %q", got[0], src)
	}
	if !strings.HasSuffix(got[0], ".java") {
		t.Fatalf("a .java source must keep its lowercase extension, got %q", got[0])
	}
	// A jar is still a shortening candidate: it comes back either
	// shortened or unchanged, but never empty.
	if got[1] == "" {
		t.Fatal("a jar path must come back non-empty")
	}
}
