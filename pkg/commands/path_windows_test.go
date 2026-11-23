//go:build windows

package commands

import (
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
