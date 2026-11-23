package commands

import (
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// P2-4 (audit 2026-11-23 cross-platform): getShortPath (Windows
// 8.3 short names) silently no-ops where 8.3 names are disabled,
// so a long path then fails later inside javac with no aixfy
// warning. The decision (is this path long and unshortened?) lives
// in shortPathNoopNeedsWarning and is unit-tested here on Linux;
// the Windows-only emission (maybeWarnShortPathNoop, once per
// path) is covered by path_windows_test.go, which only compiles
// and runs on Windows.

func TestShortPathNoopNeedsWarning(t *testing.T) {
	long := strings.Repeat("a", 201)
	longPath := `C:\work\` + long + `\file.java`
	shortPath := `C:\work\file.java`

	// A long path GetShortPathName returned unchanged: warn.
	if !shortPathNoopNeedsWarning(longPath, longPath) {
		t.Fatalf("a %d-char path returned unchanged must warn", len(longPath))
	}
	// A shortening that only changed letter case shortened
	// nothing: warn.
	if !shortPathNoopNeedsWarning(longPath, strings.ToUpper(longPath)) {
		t.Fatal("a long path that only changed case must warn")
	}
	// A path that actually got shorter: no warning.
	if shortPathNoopNeedsWarning(longPath, `C:\work\ABCDEF~1\file.java`) {
		t.Fatal("a path that was actually shortened must not warn")
	}
	// A short path, even unshortened: no warning.
	if shortPathNoopNeedsWarning(shortPath, shortPath) {
		t.Fatal("a short unshortened path must not warn")
	}
	// Exactly at the threshold: no warning (only over it warns).
	at := strings.Repeat("b", 200)
	if shortPathNoopNeedsWarning(at, at) {
		t.Fatal("a 200-char path must not warn")
	}
	// One over the threshold: warn.
	over := strings.Repeat("b", 201)
	if !shortPathNoopNeedsWarning(over, over) {
		t.Fatal("a 201-char unshortened path must warn")
	}
}

func TestNewBuildCommandWiresShortPathWarning(t *testing.T) {
	prev := warnShortPathNoop
	defer func() { warnShortPathNoop = prev }()

	bc := NewBuildCommand(nil, services.NewLogger(), nil)
	if bc == nil {
		t.Fatal("NewBuildCommand returned nil")
	}
	if warnShortPathNoop == nil {
		t.Fatal("NewBuildCommand must wire the short-path warning hook")
	}
}
