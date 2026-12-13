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
	if !strings.Contains(errOut, "broken") || !strings.Contains(errOut, "error") {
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
