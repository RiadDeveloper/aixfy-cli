package diagnostics

// P2 fix-F repro tests (2026-11-21, T5 7c): Format printed
// " — msg" for a diagnostic with no file and no line (loc empty),
// so tool errors with no location came out with a stray leading
// separator. The separator belongs only between a location and the
// message.

import (
	"strings"
	"testing"
)

func TestFixF_FormatOmitsSeparatorWithoutLocation(t *testing.T) {
	got := Format(Diagnostic{Message: "R8 failed"})
	if strings.HasPrefix(got, " — ") || strings.HasPrefix(got, "—") {
		t.Fatalf("a diagnostic without a location must not start with a separator, got %q", got)
	}
	if got != "R8 failed" {
		t.Fatalf("expected just the message, got %q", got)
	}
	// With a location the separator stays.
	got = Format(Diagnostic{File: "Foo.java", Line: 12, Col: 5, Message: "cannot find symbol"})
	if got != "Foo.java:12:5 — cannot find symbol" {
		t.Fatalf("a located diagnostic must keep 'file:line:col — message', got %q", got)
	}
	// File without a line: location without line/col.
	got = Format(Diagnostic{File: "Foo.java", Message: "boom"})
	if got != "Foo.java — boom" {
		t.Fatalf("a file-only diagnostic must be 'file — message', got %q", got)
	}
}
