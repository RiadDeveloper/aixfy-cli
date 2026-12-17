package services

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/fatih/color"
)

// parseLog captures what ParseAndLog prints for one input line.
// color is forced off so the markers are plain text ("·",
// "✗") regardless of the test runner's TTY.
func parseLog(t *testing.T, line string) string {
	t.Helper()
	oldNoColor := color.NoColor
	color.NoColor = true
	defer func() { color.NoColor = oldNoColor }()

	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	NewLogger().ParseAndLog(line)
	w.Close()
	os.Stdout = oldStdout
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// D8 reports Kotlin metadata skew as an Info diagnostic —
// "Info: Unexpected error while reading ...'s kotlin.Metadata: ..."
// — on every Kotlin build, though the build succeeds. The word
// "error" inside the message used to match the unanchored error
// regex, so the line was stripped of "error " and shown with a red
// error prefix. It must stay an info line, with the message intact.
func TestParseAndLog_D8InfoLineStaysInfo(t *testing.T) {
	line := `Info: Unexpected error while reading com.example.ktdeps.KtDeps's kotlin.Metadata: Cannot invoke "com.android.tools.r8.jetbrains.kotlinx.metadata.jvm.KotlinClassMetadata.a()" because "<parameter3>" is null`
	out := parseLog(t, line)
	if strings.Contains(out, "✗") {
		t.Fatalf("D8 info line shown as error: %q", out)
	}
	if !strings.Contains(out, "· Unexpected error") {
		t.Fatalf("D8 info line missing detail marker: %q", out)
	}
	if !strings.Contains(out, "Unexpected error while reading") {
		t.Fatalf("D8 info line mangled (the word 'error' was stripped): %q", out)
	}
	if !strings.Contains(out, "kotlin.Metadata") {
		t.Fatalf("D8 info line lost its tail: %q", out)
	}
}

// Real error lines keep their red error prefix — at the line start,
// and javac-style with the severity after "file:line:".
func TestParseAndLog_RealErrorsStayErrors(t *testing.T) {
	for _, line := range []string{
		"error: cannot find symbol",
		"Error: cannot find symbol",
		"src/com/example/Foo.java:12: error: cannot find symbol",
	} {
		out := parseLog(t, line)
		if !strings.Contains(out, "✗") {
			t.Fatalf("%q missing error marker: %q", line, out)
		}
		if !strings.Contains(out, "cannot find symbol") {
			t.Fatalf("%q lost its message: %q", line, out)
		}
		if strings.Contains(out, "error: cannot") {
			t.Fatalf("%q kept its 'error:' marker in the message: %q", line, out)
		}
	}
}

// An error line that merely mentions "info:" later must still be an
// error: the info match is anchored to the line start.
func TestParseAndLog_ErrorMentioningInfoStaysError(t *testing.T) {
	out := parseLog(t, "Error: cannot read info: foo")
	if strings.Contains(out, "·") {
		t.Fatalf("error line misclassified as info: %q", out)
	}
	if !strings.Contains(out, "✗") {
		t.Fatalf("error line missing error marker: %q", out)
	}
}

func TestParseAndLog_WarningAndPlainLines(t *testing.T) {
	out := parseLog(t, "Warning: something looks odd")
	if !strings.Contains(out, "⚠ something looks odd") {
		t.Fatalf("warning line wrong: %q", out)
	}
	out = parseLog(t, "Info: plain info line")
	if !strings.Contains(out, "· plain info line") {
		t.Fatalf("info line wrong: %q", out)
	}
	out = parseLog(t, "just a plain build line")
	if strings.Contains(out, "·") || strings.Contains(out, "✗") || strings.Contains(out, "⚠") {
		t.Fatalf("plain line got a severity marker: %q", out)
	}
	if !strings.Contains(out, "just a plain build line") {
		t.Fatalf("plain line lost its text: %q", out)
	}
}

// --format=json: Log emits one JSON object per line with a level
// derived from the prefix, and no colour codes or task
// decoration. The default (JSON=false) path is unchanged.
func TestLoggerJSONMode(t *testing.T) {
	lgr := NewLogger()
	lgr.JSON = true
	out := captureStdout(t, func() {
		lgr.Info("hello json")
		lgr.Warn("a warning")
		lgr.Log("plain line")
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatalf("JSON mode printed %d lines, want 3: %q", len(lines), out)
	}
	var first map[string]string
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("first JSON line is not JSON: %q: %v", lines[0], err)
	}
	if first["level"] != "info" || first["message"] != "hello json" {
		t.Fatalf("first JSON line = %v, want level=info message='hello json'", first)
	}
	var second map[string]string
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("second JSON line is not JSON: %v", err)
	}
	if second["level"] != "warn" {
		t.Fatalf("second JSON line level = %q, want warn", second["level"])
	}
	var third map[string]string
	if err := json.Unmarshal([]byte(lines[2]), &third); err != nil {
		t.Fatalf("third JSON line is not JSON: %v", err)
	}
	if third["level"] != "log" {
		t.Fatalf("third JSON line level = %q, want log", third["level"])
	}
	for _, ln := range lines {
		if strings.Contains(ln, "\x1b[") {
			t.Fatalf("JSON line carries ANSI colour codes: %q", ln)
		}
	}
}

// Warn records the message for the end-of-build recap, in order,
// deduped by exact text: the same warning from two phases of one
// build is one fact, and the recap shows it once.
func TestLoggerWarnRecordsWarnings(t *testing.T) {
	lgr := NewLogger()
	captureStdout(t, func() {
		lgr.Warn("first warning")
		lgr.Warn("second warning")
		lgr.Warn("first warning")
	})
	got := lgr.Warnings()
	if len(got) != 2 || got[0] != "first warning" || got[1] != "second warning" {
		t.Fatalf("Warnings() = %q, want [first warning second warning]", got)
	}
}

// Subprocess warn lines (ParseAndLog) are NOT recorded: the
// diagnostics collector already owns compiler warnings, and
// recording them here too would show each one twice in the recap.
func TestLoggerParseAndLogDoesNotRecordWarnings(t *testing.T) {
	lgr := NewLogger()
	captureStdout(t, func() {
		lgr.ParseAndLog("Warning: something looks odd\n")
		lgr.ParseAndLog("error: something broke\n")
	})
	if got := lgr.Warnings(); len(got) != 0 {
		t.Fatalf("Warnings() = %q, want none after ParseAndLog", got)
	}
}

// A discarding logger records nothing: its caller asked for no
// output at all, and the recap is output.
func TestLoggerDiscardingRecordsNothing(t *testing.T) {
	lgr := NewDiscardingLogger()
	lgr.Warn("a warning nobody asked for")
	if got := lgr.Warnings(); len(got) != 0 {
		t.Fatalf("Warnings() = %q, want none from a discarding logger", got)
	}
}

// Warnings returns a copy: mutating it must not corrupt the
// logger's own record.
func TestLoggerWarningsReturnsCopy(t *testing.T) {
	lgr := NewLogger()
	captureStdout(t, func() { lgr.Warn("keep me") })
	got := lgr.Warnings()
	got[0] = "changed"
	if again := lgr.Warnings(); len(again) != 1 || again[0] != "keep me" {
		t.Fatalf("Warnings() after mutating the copy = %q, want [keep me]", again)
	}
}

// A failing tool's stack frames are folded out of the live
// stream (one note per run says how to get them back with -v);
// the cause lines around them still print. With Debug on
// (-v/--verbose) the frames print in full.
func TestParseAndLogFoldsStackFrames(t *testing.T) {
	capture := func(lgr *Logger, lines ...string) string {
		oldNoColor := color.NoColor
		color.NoColor = true
		defer func() { color.NoColor = oldNoColor }()
		oldStdout := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		for _, line := range lines {
			lgr.ParseAndLog(line)
		}
		w.Close()
		os.Stdout = oldStdout
		out, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	lines := []string{
		"Caused by: java.io.IOException: tmp missing",
		"\tat org.gradle.internal.Foo.bar(Foo.java:1)",
		"\tat org.gradle.internal.Baz.qux(Baz.java:2)",
		"... 40 more",
		"BUILD FAILED in 3s",
	}
	out := capture(NewLogger(), lines...)
	if strings.Contains(out, "at org.gradle") || strings.Contains(out, "... 40 more") {
		t.Fatalf("frames leaked into the stream:\n%s", out)
	}
	if !strings.Contains(out, "Caused by:") || !strings.Contains(out, "BUILD FAILED") {
		t.Fatalf("cause lines lost:\n%s", out)
	}
	if n := strings.Count(out, "Stack trace hidden"); n != 1 {
		t.Fatalf("hidden note printed %d times, want 1:\n%s", n, out)
	}
	verbose := NewLogger()
	verbose.Debug = true
	out = capture(verbose, lines...)
	if !strings.Contains(out, "at org.gradle.internal.Foo.bar") {
		t.Fatalf("verbose stream lost frames:\n%s", out)
	}
	if strings.Contains(out, "Stack trace hidden") {
		t.Fatalf("verbose stream claims frames hidden:\n%s", out)
	}
}

// The identical warning prints once per run, however many
// layers raise it (two resolver layers warned about the same
// cached file's checksum, 2026-12-17).
func TestLoggerWarnDedupsIdentical(t *testing.T) {
	oldNoColor := color.NoColor
	color.NoColor = true
	defer func() { color.NoColor = oldNoColor }()
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	lgr := NewLogger()
	lgr.Warn("cached file failed checksum — re-downloading.")
	lgr.Warn("cached file failed checksum — re-downloading.")
	lgr.Warn("a different warning")
	w.Close()
	os.Stdout = oldStdout
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(out), "failed checksum"); n != 1 {
		t.Fatalf("identical warning printed %d times:\n%s", n, out)
	}
	if !strings.Contains(string(out), "a different warning") {
		t.Fatalf("distinct warning lost:\n%s", out)
	}
	if len(lgr.Warnings()) != 2 {
		t.Fatalf("Warnings() = %v, want 2 distinct", lgr.Warnings())
	}
}
