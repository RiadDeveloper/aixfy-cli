package services

// P2 fix-F repro tests (2026-11-21, T5 4h): StopTask printed a
// blank line on a non-TTY when nothing was logged during the task
// (line stayed "" and fmt.Println(line) still printed it). Every
// quiet task therefore left a stray empty line in piped/redirected
// output. StopTask must print nothing at all in that case.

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
	// StartTask prints exactly one line; StopTask must add none —
	// so the whole output is exactly one newline-terminated line.
	if n := strings.Count(out, "\n"); n != 1 {
		t.Fatalf("a quiet task must print exactly one line, got %d newlines in %q", n, out)
	}
	if !strings.Contains(out, "Syncing") {
		t.Fatalf("the start line must name the task, got %q", out)
	}
}
