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

// R-01 (review 2026-12-02): shortPaths must never shorten a .aidl
// file either — on Windows getShortPath turned ".aidl" into ".AID"
// and aidl rejected it, the same failure as ".java" -> ".JAV".
// A real .aidl file must come back unchanged, suffix intact.
func TestShortPathsLeavesAidlUnchanged(t *testing.T) {
	dir := t.TempDir()
	aidl := filepath.Join(dir, "IMyService.aidl")
	if err := os.WriteFile(aidl, []byte("package com.example;\ninterface IMyService {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := shortPaths([]string{aidl})
	if got[0] != aidl {
		t.Fatalf("a .aidl source must not be shortened, got %q want %q", got[0], aidl)
	}
	if !strings.HasSuffix(got[0], ".aidl") {
		t.Fatalf("a .aidl source must keep its lowercase extension, got %q", got[0])
	}
}

// R-02 (review 2026-12-02): shortPaths used to return source files
// unchanged without calling getShortPath, so the long-path warning
// never fired for them — a >200-char source path then failed
// inside javac with no aixfy guidance. A long .java/.aidl source
// passed through shortPaths must warn (once per path), while a
// short source stays silent.
func TestShortPathsWarnsForLongSourcePath(t *testing.T) {
	prev := warnShortPathNoop
	prevWarned := shortPathNoopWarned
	defer func() {
		warnShortPathNoop = prev
		shortPathNoopWarned = prevWarned
	}()
	shortPathNoopWarned = map[string]bool{}

	var warned []string
	warnShortPathNoop = func(path string) { warned = append(warned, path) }

	longJava := `C:\work\` + strings.Repeat("a", 201) + `\SomeLongClassName.java`
	longAidl := `C:\work\` + strings.Repeat("b", 201) + `\IMyService.aidl`
	got := shortPaths([]string{longJava, longAidl})
	if got[0] != longJava || got[1] != longAidl {
		t.Fatalf("long sources must come back unchanged, got %q", got)
	}
	if len(warned) != 2 || warned[0] != longJava || warned[1] != longAidl {
		t.Fatalf("long source paths must warn once each, got %v", warned)
	}

	// A second pass over the same paths must not warn again.
	warned = nil
	shortPaths([]string{longJava, longAidl})
	if len(warned) != 0 {
		t.Fatalf("already-warned paths must not warn again, got %v", warned)
	}

	// A short source path stays silent.
	warned = nil
	shortPaths([]string{`C:\work\src\Foo.java`, `C:\work\src\IMyService.aidl`})
	if len(warned) != 0 {
		t.Fatalf("short source paths must not warn, got %v", warned)
	}
}

// GetLongPathName fails outright on a nonexistent path, so
// getLongPath must expand the longest existing prefix and
// re-append the rest — otherwise a Rel against the expanded home
// starts with "..\" and the $HOME form in installerPathLine never
// matches (review round 2026-12-02, CI run 46821197289).
func TestGetLongPathExpandsExistingPrefix(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".aixfy") // never created
	got := getLongPath(dir)
	// The parent of the result is the expanded home, and the
	// never-created tail is re-appended unchanged — on a volume
	// with 8.3 names this also proves the RUNNER~1-style prefix
	// is gone from the result.
	if parent := filepath.Dir(got); parent != getLongPath(home) {
		t.Errorf("getLongPath(%q) = %q, want its parent to be the expanded home %q", dir, got, getLongPath(home))
	}
	if filepath.Base(got) != ".aixfy" {
		t.Errorf("getLongPath(%q) = %q, want the .aixfy tail kept", dir, got)
	}
	// An existing path still expands whole.
	if expanded := getLongPath(home); expanded == "" {
		t.Errorf("getLongPath(%q) came back empty", home)
	}
}
