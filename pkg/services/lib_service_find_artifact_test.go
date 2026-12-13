package services

import (
	"strings"
	"testing"
)

// B8-06: findArtifact logs the missing-library error on every miss,
// so doctor printed the identical error once per lookup in its
// preamble (checkToolJars and checkToolJarVersions both call
// R8Jar). The error itself is still returned every time — only the
// log line is deduped per coordinate.
func TestCycle8B_FindArtifactLogsMissingOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := NewLibService(fs, NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	// The miss is an error line: it lands on stderr now.
	outStd, outErr := captureStdoutStderr(t, func() {
		for i := 0; i < 2; i++ {
			if _, err := lib.R8Jar(); err == nil {
				t.Fatalf("R8Jar succeeded with no tool tree and an empty cache, want a miss")
			}
		}
	})
	out := outStd + outErr
	if n := strings.Count(out, "Unable to find a required library in cache: "+R8Coord); n != 1 {
		t.Fatalf("want the R8 miss logged exactly once, got %d in:\n%s", n, out)
	}
	if n := strings.Count(out, "Try running `aixfy sync`"); n != 1 {
		t.Fatalf("want the sync hint exactly once, got %d in:\n%s", n, out)
	}
	// A different missing coordinate still logs once of its own.
	_, out2 := captureStdoutStderr(t, func() {
		if _, err := lib.ProcessorJar(); err == nil {
			t.Fatalf("ProcessorJar succeeded with no tool tree and an empty cache, want a miss")
		}
	})
	if n := strings.Count(out2, "Unable to find a required library in cache: "+AIXFYApCoord); n != 1 {
		t.Fatalf("want the processor miss logged exactly once, got %d in:\n%s", n, out2)
	}
}
