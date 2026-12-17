package commands

import (
	"strings"
	"testing"

	"aixfy/pkg/diagnostics"
)

// The warnings recap merges the two warning sources of a build —
// the compiler warnings the diagnostics collector gathered and
// the tool warnings the logger recorded — deduped, capped at 5,
// in one block at the end, so no warning is lost in the scrollback.
func TestLogWarningsRecapMergesDiagAndToolWarnings(t *testing.T) {
	bc := newLogLineBuildCommand()
	bc.diag = diagnostics.NewCollector()
	out := captureBuildStdout(t, func() {
		bc.logLine("warn  'var year: Int' is deprecated. Deprecated in Java. (/tmp/x/src/com/example/Foo.kt:27:33)")
		bc.lgr.Warn("local proguard-rules.pro: rule \"-keeppackagenames gnu.kawa**\" matches no class")
		bc.logWarningsRecap()
	})
	if !strings.Contains(out, "2 warnings") {
		t.Fatalf("recap header missing or wrong count:\n%s", out)
	}
	if !strings.Contains(out, "deprecated") {
		t.Fatalf("compiler warning missing from recap:\n%s", out)
	}
	if !strings.Contains(out, "keeppackagenames") {
		t.Fatalf("tool warning missing from recap:\n%s", out)
	}
}

// The same warning from two phases of one build is one fact: the
// logger dedups it, and the recap never shows it twice.
func TestLogWarningsRecapDedupsToolWarnings(t *testing.T) {
	bc := newLogLineBuildCommand()
	out := captureBuildStdout(t, func() {
		bc.lgr.Warn("same warning twice")
		bc.lgr.Warn("same warning twice")
		bc.logWarningsRecap()
	})
	if !strings.Contains(out, "1 warning") {
		t.Fatalf("recap header missing or wrong count:\n%s", out)
	}
	if strings.Count(out, "same warning twice") != 2 {
		// Once inline (the logger dedups identical warnings
		// since 2026-12-17 — two resolver layers warned about
		// the same file) + once in the recap.
		t.Fatalf("warning appears %d times, want 2 (1 inline + 1 recap):\n%s", strings.Count(out, "same warning twice"), out)
	}
	afterHeader := out[strings.Index(out, "1 warning"):]
	if strings.Count(afterHeader, "same warning twice") != 1 {
		t.Fatalf("recap shows the warning %d times, want 1:\n%s", strings.Count(afterHeader, "same warning twice"), out)
	}
}

// More than 5 warnings: the first 5 print, the rest are counted,
// mirroring the "What went wrong" error block.
func TestLogWarningsRecapCapsAtFive(t *testing.T) {
	bc := newLogLineBuildCommand()
	out := captureBuildStdout(t, func() {
		for i := 1; i <= 7; i++ {
			bc.lgr.Warn("warning number " + string(rune('0'+i)))
		}
		bc.logWarningsRecap()
	})
	if !strings.Contains(out, "7 warnings") {
		t.Fatalf("recap header missing or wrong count:\n%s", out)
	}
	if !strings.Contains(out, "… and 2 more") {
		t.Fatalf("overflow line missing:\n%s", out)
	}
	if strings.Count(out, "warning number 6") != 1 {
		// Once, in its own inline warn line — never again in
		// the recap. (Warning 5, by contrast, appears twice:
		// inline + recap.)
		t.Fatalf("6th warning appears %d times, want 1 (inline only):\n%s", strings.Count(out, "warning number 6"), out)
	}
	if strings.Count(out, "warning number 5") != 2 {
		t.Fatalf("5th warning appears %d times, want 2 (inline + recap):\n%s", strings.Count(out, "warning number 5"), out)
	}
}

// A build with no warnings prints no recap block at all.
func TestLogWarningsRecapPrintsNothingWithoutWarnings(t *testing.T) {
	bc := newLogLineBuildCommand()
	out := captureBuildStdout(t, func() {
		bc.logWarningsRecap()
	})
	if out != "" {
		t.Fatalf("recap printed %q for a warning-free build", out)
	}
}

// A failed build recaps its warnings too: they were lost in the
// scrollback exactly when the author most needs them.
func TestLogFinalLineFailureRecapsWarnings(t *testing.T) {
	bc := newLogLineBuildCommand()
	out := captureBuildStdout(t, func() {
		bc.lgr.Warn("dropping provided kotlin-stdlib — ships an older version")
		bc.logFinalLine(false)
	})
	if !strings.Contains(out, "1 warning") {
		t.Fatalf("failure path shows no warnings recap:\n%s", out)
	}
	if !strings.Contains(out, "dropping provided kotlin-stdlib") {
		t.Fatalf("tool warning missing from failure recap:\n%s", out)
	}
	if !strings.Contains(out, "Build failed") {
		t.Fatalf("failure summary missing:\n%s", out)
	}
	// The recap comes before the banner, not after it.
	if strings.Index(out, "1 warning") > strings.Index(out, "Build failed") {
		t.Fatalf("warnings recap printed after the failure summary:\n%s", out)
	}
}
