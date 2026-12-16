package services

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

// captureStdoutStderr runs f with both streams piped and
// returns what landed on each.
func captureStdoutStderr(t *testing.T, f func()) (string, string) {
	t.Helper()
	oldNoColor := color.NoColor
	color.NoColor = true
	defer func() { color.NoColor = oldNoColor }()

	oldOut, oldErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outW, errW
	f()
	outW.Close()
	errW.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	out, _ := io.ReadAll(outR)
	errOut, _ := io.ReadAll(errR)
	return string(out), string(errOut)
}

// Errors go to stderr; info/warn stay on stdout. A script
// capturing stdout must never find an error in the data.
func TestErrGoesToStderr(t *testing.T) {
	lgr := NewLogger()
	out, errOut := captureStdoutStderr(t, func() {
		lgr.Info("hello")
		lgr.Warn("careful")
		lgr.Err("broken")
	})
	if strings.Contains(out, "broken") {
		t.Fatalf("error line on stdout: %q", out)
	}
	if !strings.Contains(errOut, "✗ broken") {
		t.Fatalf("error line missing from stderr: %q", errOut)
	}
	if !strings.Contains(out, "hello") || !strings.Contains(out, "careful") {
		t.Fatalf("info/warn missing from stdout: %q", out)
	}
}

// In JSON mode the error stays one JSON object in the stdout
// log stream (the app parser's contract) — unless stdout is
// reserved for data, where every log line moves to stderr so
// the YAML/XML on stdout stays clean.
func TestDataStdoutMovesLogToStderr(t *testing.T) {
	lgr := NewLogger()
	lgr.JSON = true
	lgr.DataStdout = true
	out, errOut := captureStdoutStderr(t, func() {
		lgr.Warn("floor warning")
		lgr.Err("bad config")
		lgr.Prompt("Choose: ")
	})
	if out != "" {
		t.Fatalf("log output leaked onto data stdout: %q", out)
	}
	for _, want := range []string{"floor warning", "bad config", "Choose: "} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("%q missing from stderr: %q", want, errOut)
		}
	}
}

// -v is process-wide: NewLogger copies Verbose, so a command
// that never touches lgr.Debug still logs debug lines.
func TestNewLoggerCopiesVerbose(t *testing.T) {
	old := Verbose
	defer func() { Verbose = old }()
	Verbose = true
	if !NewLogger().Debug {
		t.Fatal("NewLogger().Debug = false with Verbose on")
	}
	Verbose = false
	if NewLogger().Debug {
		t.Fatal("NewLogger().Debug = true with Verbose off")
	}
}

// Cursor escapes respect --color=false (color.NoColor) and
// TERM=dumb: no live progress rewrite in either case.
func TestCursorEscapesGate(t *testing.T) {
	oldNoColor := color.NoColor
	defer func() { color.NoColor = oldNoColor }()
	t.Setenv("TERM", "dumb")
	color.NoColor = false
	if cursorEscapesOK() {
		t.Fatal("cursor escapes allowed with TERM=dumb")
	}
	t.Setenv("TERM", "xterm")
	color.NoColor = true
	if cursorEscapesOK() {
		t.Fatal("cursor escapes allowed with colour forced off")
	}
	if NewLogger().LiveProgress() {
		t.Fatal("LiveProgress on with colour forced off")
	}
}

// While a child heartbeat owns the wait, the task heartbeat
// stands down — one "Still working" line, not two. The owner
// is simulated by stamping the shared clock the way download
// progress does, which alone must also hold the beat off.
func TestTaskHeartbeatStandsDownForSharedActivity(t *testing.T) {
	lgr := NewLogger()
	lgr.hbInterval = 80 * time.Millisecond
	out := captureStdout(t, func() {
		lgr.StartTask("Resolving dependencies")
		stop := time.After(300 * time.Millisecond)
		for {
			select {
			case <-stop:
				lgr.StopTask(true)
				return
			default:
				utils.MarkOutputActivity()
				time.Sleep(20 * time.Millisecond)
			}
		}
	})
	if strings.Contains(out, "Still working") {
		t.Fatalf("task heartbeat fired over shared output activity: %q", out)
	}
}

// The phase rendering (2026-12-17 redesign), plain mode: a
// header naming the phase and why it runs, detail facts under
// it, warnings standing out, and a verdict line with the time.
// No "info/warn" prefix words, no emoji, no cursor escapes on
// a pipe — the same lines a terminal and the app show.
func TestPhaseRenderingPlain(t *testing.T) {
	lgr := NewLogger()
	out, errOut := captureStdoutStderr(t, func() {
		lgr.Header("Aixfy build")
		lgr.StartTaskWhy("Compile", "turning your Kotlin code into bytecode")
		lgr.Info("Android API 36")
		lgr.Info("1 source file")
		lgr.Warn("something to check")
		lgr.StopTask(true)
		lgr.StartTaskWhy("Shrink", "removing unused code with R8 so the extension stays small")
		lgr.StopTask(false)
		lgr.Rule()
	})
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	want := []string{
		"Aixfy build",
		strings.Repeat("─", 56),
		"▸ Compile — turning your Kotlin code into bytecode",
		"  · Android API 36",
		"  · 1 source file",
		"  ⚠ something to check",
	}
	if len(lines) != len(want)+4 {
		t.Fatalf("phase output has %d lines, want %d:\n%s", len(lines), len(want)+4, out)
	}
	for i, w := range want {
		if lines[i] != w {
			t.Fatalf("line %d = %q, want %q\nfull output:\n%s", i, lines[i], w, out)
		}
	}
	if !strings.HasPrefix(lines[6], "  ✓ Compile · ") || !strings.HasSuffix(lines[6], "s") {
		t.Fatalf("verdict line wrong: %q", lines[6])
	}
	if lines[7] != "▸ Shrink — removing unused code with R8 so the extension stays small" {
		t.Fatalf("second header wrong: %q", lines[7])
	}
	if !strings.HasPrefix(lines[8], "  ✗ Shrink failed · ") {
		t.Fatalf("failed verdict line wrong: %q", lines[8])
	}
	if lines[9] != strings.Repeat("─", 56) {
		t.Fatalf("closing rule wrong: %q", lines[9])
	}
	for _, junk := range []string{"info", "warn", "⚙", "✨", "\x1b["} {
		if strings.Contains(out, junk) {
			t.Fatalf("phase output carries %q:\n%s", junk, out)
		}
	}
	if errOut != "" {
		t.Fatalf("phase output leaked to stderr: %q", errOut)
	}
}

// JSON mode: the phase header is a task_start event carrying
// the why alongside the task, the verdict a task_done, and the
// human frame (Header/Rule) prints nothing — the events already
// carry the structure for the app's parser.
func TestPhaseRenderingJSON(t *testing.T) {
	lgr := NewLogger()
	lgr.JSON = true
	out := captureStdout(t, func() {
		lgr.Header("Aixfy build")
		lgr.StartTaskWhy("Compile", "turning your Kotlin code into bytecode")
		lgr.Info("Android API 36")
		lgr.StopTask(true)
		lgr.Rule()
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatalf("JSON phase output has %d lines, want 3:\n%s", len(lines), out)
	}
	if !strings.Contains(lines[0], `"event":"task_start"`) ||
		!strings.Contains(lines[0], `"task":"Compile"`) ||
		!strings.Contains(lines[0], `"why":"turning your Kotlin code into bytecode"`) {
		t.Fatalf("task_start event wrong: %q", lines[0])
	}
	if !strings.Contains(lines[1], `"level":"info"`) || !strings.Contains(lines[1], `"message":"Android API 36"`) {
		t.Fatalf("info event wrong: %q", lines[1])
	}
	if !strings.Contains(lines[2], `"event":"task_done"`) || !strings.Contains(lines[2], `"ok":true`) {
		t.Fatalf("task_done event wrong: %q", lines[2])
	}
}
