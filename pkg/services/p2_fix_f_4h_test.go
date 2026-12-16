package services

// P2 fix-F repro tests (2026-11-21, T5 4h): StopTask printed a
// blank line on a non-TTY when nothing was logged during the task.
// Since the 2026-12-17 output redesign a quiet task prints its
// header and its verdict line on every output — terminal, pipe
// and the app alike — and never a blank line.

import (
	"strings"
	"testing"
)

func TestFixF_StopTaskNoBlankLineWhenNothingLogged(t *testing.T) {
	// Stdout here is a pipe, not a TTY — the non-TTY path.
	out := captureStdout(t, func() {
		lgr := NewLogger()
		lgr.StartTask("Syncing")
		lgr.StopTask(true)
	})
	// Header plus verdict: exactly two lines, neither blank.
	if n := strings.Count(out, "\n"); n != 2 {
		t.Fatalf("a quiet task must print header + verdict, got %d newlines in %q", n, out)
	}
	if strings.Contains(out, "\n\n") {
		t.Fatalf("a quiet task printed a blank line: %q", out)
	}
	if !strings.Contains(out, "▸ Syncing") || !strings.Contains(out, "✓ Syncing") {
		t.Fatalf("header/verdict must name the task, got %q", out)
	}
}
