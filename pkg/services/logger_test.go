package services

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/fatih/color"
)

// parseLog captures what ParseAndLog prints for one input line.
// color is forced off so the prefixes are plain text ("ℹ info  ",
// "✗ error ") regardless of the test runner's TTY.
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
	if strings.Contains(out, "✗ error") {
		t.Fatalf("D8 info line shown as error: %q", out)
	}
	if !strings.Contains(out, "ℹ info") {
		t.Fatalf("D8 info line missing info prefix: %q", out)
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
		if !strings.Contains(out, "✗ error") {
			t.Fatalf("%q missing error prefix: %q", line, out)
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
	if strings.Contains(out, "ℹ info") {
		t.Fatalf("error line misclassified as info: %q", out)
	}
	if !strings.Contains(out, "✗ error") {
		t.Fatalf("error line missing error prefix: %q", out)
	}
}

func TestParseAndLog_WarningAndPlainLines(t *testing.T) {
	out := parseLog(t, "Warning: something looks odd")
	if !strings.Contains(out, "⚠ warn") || !strings.Contains(out, "something looks odd") {
		t.Fatalf("warning line wrong: %q", out)
	}
	out = parseLog(t, "Info: plain info line")
	if !strings.Contains(out, "ℹ info") || !strings.Contains(out, "plain info line") {
		t.Fatalf("info line wrong: %q", out)
	}
	out = parseLog(t, "just a plain build line")
	if strings.Contains(out, "ℹ info") || strings.Contains(out, "✗ error") || strings.Contains(out, "⚠ warn") {
		t.Fatalf("plain line got a severity prefix: %q", out)
	}
	if !strings.Contains(out, "just a plain build line") {
		t.Fatalf("plain line lost its text: %q", out)
	}
}
