package services

// P2 fix-F repro tests (2026-11-21, T5 4g): ParseAndLog stripped
// the severity marker with ReplaceAllString, so a message that
// mentioned the severity word again later ("warning: disk warning:
// low space") lost the second occurrence too and came out mangled.
// Only the first occurrence — the marker itself — may be stripped.

import (
	"strings"
	"testing"
)

func TestFixF_ParseAndLogKeepsRepeatedSeverityWord(t *testing.T) {
	// Warning: the second "warning:" is part of the message.
	out := parseLog(t, "Warning: disk warning: low space")
	if !strings.Contains(out, "disk warning: low space") {
		t.Fatalf("the message's own 'warning:' must survive, got %q", out)
	}
	// Error: same for "error:" repeated in the message.
	out = parseLog(t, "Foo.java:3: error: disk error: low")
	if !strings.Contains(out, "disk error: low") {
		t.Fatalf("the message's own 'error:' must survive, got %q", out)
	}
	// A doubled marker ("error: error:") is still stripped as one
	// marker — the {1,2} repetition in the regex covers it.
	out = parseLog(t, "Foo.java:3: error: error: double marker")
	if !strings.Contains(out, "double marker") || strings.Contains(out, "error:") {
		t.Fatalf("a doubled marker must be stripped as one marker, got %q", out)
	}
	// Info: "info:" later in the message (not adjacent to the
	// marker — an adjacent "Info: info:" is a doubled marker and
	// the regex strips it as one, by design).
	out = parseLog(t, "Info: disk info: low")
	if !strings.Contains(out, "disk info: low") {
		t.Fatalf("the message's own 'info:' must survive, got %q", out)
	}
}
