package commands

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/diagnostics"
	"aixfy/pkg/services"
)

// captureStdout runs fn with os.Stdout redirected to a pipe and returns
// everything fn printed there. Normal log lines go to stdout, but
// Logger.Err goes to stderr — a test asserting an error message must
// use captureStdoutStderr and check the stderr half.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	fn()
	// Close the writer before reading, or ReadAll blocks forever.
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe writer: %v", err)
	}
	os.Stdout = old
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read pipe: %v", err)
	}
	return string(out)
}

// Regression test for pre-release issue #10: catchAndStop used to log
// the build error only at Dbg level, so without -v a failing build
// showed the Build failed summary and at most a hint — never the error
// itself. With no parsed compiler errors the raw error is the only
// explanation, so it must print at error level by default.
func TestCatchAndStopShowsRawErrorByDefault(t *testing.T) {
	bc := &BuildCommand{lgr: services.NewLogger()} // Debug off: no -v

	// The error line goes to stderr (errors always do); the
	// summary stays on stdout.
	out, errOut := captureStdoutStderr(t, func() {
		bc.catchAndStop(errors.New("boom: the desugarer exploded"))
	})

	if !strings.Contains(errOut, "boom: the desugarer exploded") {
		t.Fatalf("error line not shown by default; stderr was:\n%s", errOut)
	}
	if !strings.Contains(out, "Build failed") {
		t.Fatalf("no Build failed summary; output was:\n%s", out)
	}
}

// When javac reported parsed errors, the "What went wrong" summary
// already shows them — the raw error is only "exit status 1" there,
// so it must NOT also print as an error line (with -v it still shows
// via the Dbg line). The summary, not the bare exit status, is what
// the user should see.
func TestCatchAndStopPrefersParsedErrorsOverRawExitStatus(t *testing.T) {
	bc := &BuildCommand{lgr: services.NewLogger()} // Debug off: no -v
	bc.diag = diagnostics.NewCollector()
	bc.diag.Feed("src/com/example/MyExt.java:12: error: cannot find symbol")

	out := captureStdout(t, func() {
		bc.catchAndStop(errors.New("exit status 1"))
	})

	if !strings.Contains(out, "What went wrong") {
		t.Fatalf("no parsed-error summary; output was:\n%s", out)
	}
	if !strings.Contains(out, "MyExt.java:12") || !strings.Contains(out, "cannot find symbol") {
		t.Fatalf("summary does not show the parsed error; output was:\n%s", out)
	}
	if strings.Contains(out, "exit status 1") {
		t.Fatalf("bare exit status printed as an error line next to the summary; output was:\n%s", out)
	}
}

// Regression test for pre-release issue #10: a missing
// src/AndroidManifest.xml used to fail with only a generic "file
// missing" hint and no error line. The error must name the missing
// file and say what to do about it, and must not gain a contradicting
// hint ("run aixfy clean" cannot create the file).
func TestMergeManifestsMissingManifest(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}

	// No src/AndroidManifest.xml in the temp dir, and no dependencies
	// to resolve: the manifest check runs before any resolving, so
	// this needs no lib service and no network.
	err = bc.mergeManifests(&config.Config{})
	if err == nil {
		t.Fatal("missing src/AndroidManifest.xml: want an error, got none")
	}
	if !strings.Contains(err.Error(), "src/AndroidManifest.xml") {
		t.Fatalf("error does not name the missing file: %q", err)
	}
	if !strings.Contains(err.Error(), "aixfy create") {
		t.Fatalf("error does not say `aixfy create` generates the file: %q", err)
	}
	if !strings.Contains(err.Error(), "copy") {
		t.Fatalf("error does not say to copy one into src/: %q", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error does not wrap the missing-file error: %q", err)
	}
	if hint := diagnostics.HintForError(err); hint != "" {
		t.Fatalf("manifest error gained a hint %q — the error already says what to do", hint)
	}
}
