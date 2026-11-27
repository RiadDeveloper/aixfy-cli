package utils

import (
	"aixfy/pkg/jarsecurity"
	"errors"
	"strings"
	"testing"
	"time"
)

// D-P2-5: a child that exits at once while a grandchild keeps
// stdout open must not defeat the timeout. `sh -c 'sleep 6 &'`
// exits immediately; the backgrounded sleep inherits the stdout
// pipe, so the drain goroutines see no EOF until it exits. The
// old code waited for them unboundedly (wg.Wait past the
// deadline, ~6 s for a 1 s timeout); the fix bounds the drain by
// the timeout, closes the pipes and returns a timeout error
// naming the command.
func TestRunExecutableGrandchildHoldingPipeTimesOut(t *testing.T) {
	pr := &ProcessRunner{Timeout: time.Second}
	start := time.Now()
	err := pr.RunExecutable("/bin/sh", []string{"-c", "sleep 6 &"}, nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("RunExecutable with a pipe-holding grandchild returned nil error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %q, want a timeout error naming the command", err.Error())
	}
	if !strings.Contains(err.Error(), "/bin/sh") {
		t.Fatalf("error = %q, want it to name the command", err.Error())
	}
	if elapsed > 4*time.Second {
		t.Fatalf("RunExecutable took %s with a 1s timeout — the pipe drain outlived the deadline", elapsed)
	}
}

// The bounded drain must not truncate output when the child exits
// promptly: every line the child wrote still reaches LogCallback.
func TestRunExecutableDrainsOutputBeforeWait(t *testing.T) {
	var got []string
	pr := &ProcessRunner{Timeout: 10 * time.Second, LogCallback: func(line string) { got = append(got, line) }}
	err := pr.RunExecutable("/bin/sh", []string{"-c", "echo first; echo second; echo third"}, nil)
	if err != nil {
		t.Fatalf("RunExecutable: %v", err)
	}
	if len(got) != 3 || got[0] != "first" || got[1] != "second" || got[2] != "third" {
		t.Fatalf("streamed lines = %v, want [first second third]", got)
	}
}

// P2 T1 process_runner timeout: a command that exits on its own
// right at its deadline reports "timed out" with a nil process
// error — %w with a nil error formats as "%!w(<nil>)".
func TestTimeoutErrorNilWaitErrHasNoFormatVerb(t *testing.T) {
	err := timeoutError("aixfy-test", time.Second, nil)
	if err == nil {
		t.Fatal("timeoutError with nil waitErr returned nil")
	}
	if strings.Contains(err.Error(), "%!w(") {
		t.Fatalf("timeoutError with nil waitErr = %q (contains %%!w(<nil>))", err.Error())
	}
	if want := "aixfy-test timed out after 1s"; err.Error() != want {
		t.Fatalf("timeoutError with nil waitErr = %q, want %q", err.Error(), want)
	}
}

// The non-nil case still wraps the process error.
func TestTimeoutErrorWrapsWaitErr(t *testing.T) {
	cause := errors.New("signal: killed")
	err := timeoutError("aixfy-test", time.Second, cause)
	if !errors.Is(err, cause) {
		t.Fatalf("timeoutError did not wrap the process error: %v", err)
	}
	if want := "aixfy-test timed out after 1s: signal: killed"; err.Error() != want {
		t.Fatalf("timeoutError = %q, want %q", err.Error(), want)
	}
}

// The wiring: no RunExecutable error may ever contain a formatting
// verb, whatever the timing. A sleep that ends right at its timeout
// exercises the deadline branch from the real path.
func TestRunExecutableTimeoutNeverMalformed(t *testing.T) {
	for i := 0; i < 10; i++ {
		pr := &ProcessRunner{Timeout: 20 * time.Millisecond}
		err := pr.RunExecutable("/bin/sleep", []string{"0.02"}, nil)
		if err != nil && strings.Contains(err.Error(), "%!w(") {
			t.Fatalf("RunExecutable timeout error malformed: %q", err.Error())
		}
	}
}

// RunOutput captures combined stdout+stderr (the probe form:
// `java -version` writes to stderr, and the parser reads the
// combined text). A failing command returns its output alongside
// the error, like CombinedOutput.
func TestRunOutputCapturesCombined(t *testing.T) {
	pr := &ProcessRunner{}
	out, err := pr.RunOutput("/bin/sh", []string{"-c", "echo out; echo err >&2"}, nil)
	if err != nil {
		t.Fatalf("RunOutput: %v", err)
	}
	if !strings.Contains(out, "out") || !strings.Contains(out, "err") {
		t.Fatalf("RunOutput = %q, want both stdout and stderr", out)
	}
}

func TestRunOutputFailureReturnsOutputAndError(t *testing.T) {
	pr := &ProcessRunner{}
	out, err := pr.RunOutput("/bin/sh", []string{"-c", "echo before-fail; exit 3"}, nil)
	if err == nil {
		t.Fatal("RunOutput with exit 3 returned nil error")
	}
	if !strings.Contains(out, "before-fail") {
		t.Fatalf("RunOutput error case = %q, want the output kept", out)
	}
}

// NEW-17: a child that exits at once while a grandchild keeps the
// pipes open must not defeat the timeout. `sh -c 'sleep 6 &'`
// exits immediately; the backgrounded sleep inherits both pipes,
// so CombinedOutput's drain saw no EOF until it exited and the
// call hung ~6 s past a 1 s timeout. The hand-built drain is
// bounded by the same budget: the pipes close at the deadline
// and RunOutput returns a timeout error naming the command.
func TestRunOutputGrandchildHoldingPipeTimesOut(t *testing.T) {
	pr := &ProcessRunner{Timeout: time.Second}
	start := time.Now()
	_, err := pr.RunOutput("/bin/sh", []string{"-c", "sleep 6 &"}, nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("RunOutput with a pipe-holding grandchild returned nil error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %q, want a timeout error naming the command", err.Error())
	}
	if !strings.Contains(err.Error(), "/bin/sh") {
		t.Fatalf("error = %q, want it to name the command", err.Error())
	}
	if elapsed > 4*time.Second {
		t.Fatalf("RunOutput took %s with a 1s timeout — the pipe drain outlived the deadline", elapsed)
	}
}

// RunOutput honours Dir: the Gradle site runs in its scratch dir.
func TestRunOutputRespectsDir(t *testing.T) {
	dir := t.TempDir()
	pr := &ProcessRunner{Dir: dir}
	out, err := pr.RunOutput("/bin/sh", []string{"-c", "pwd"}, nil)
	if err != nil {
		t.Fatalf("RunOutput: %v", err)
	}
	if strings.TrimSpace(out) != dir {
		t.Fatalf("RunOutput pwd = %q, want %q", strings.TrimSpace(out), dir)
	}
}

// androidTranslateArgs is a no-op off Android (the Android file
// is the one that rewrites javac calls for the JVM bridge); a
// javac-shaped call must reach the runner untouched here.
func TestAndroidTranslateArgsNoopOffAndroid(t *testing.T) {
	args := []string{"@some/javac.args"}
	got := androidTranslateArgs("aixfy-jvm-runner", args)
	if len(got) != 1 || got[0] != "@some/javac.args" {
		t.Fatalf("androidTranslateArgs = %v, want the args unchanged off Android", got)
	}
}

// RunExecutableWithTokenDeliversOnFD3 (above) covers the token
// channel; the capture twin must mint exactly one token and hand
// it to the child the same way. The child here is `true` — it
// cannot read a token — so this only proves the mint path does
// not error when the jar id is known.
func TestRunExecutableWithTokenOutputUnknownJarIDFails(t *testing.T) {
	pr := &ProcessRunner{}
	if _, err := pr.RunExecutableWithTokenOutput("/bin/true", nil, nil, "no-such-jar"); err == nil {
		t.Fatal("RunExecutableWithTokenOutput with an unknown jar id returned nil error")
	}
}
func TestRunExecutableWithTokenDeliversOnFD3(t *testing.T) {
	var got []string
	pr := &ProcessRunner{LogCallback: func(line string) { got = append(got, line) }}
	err := pr.RunExecutableWithToken("/bin/sh", []string{"-c", "IFS= read -r line <&3; printf '%s\n' \"$line\""}, nil, "processor")
	if err != nil {
		t.Fatalf("RunExecutableWithToken: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("child echoed %d lines, want 1: %v", len(got), got)
	}
	if err := jarsecurity.VerifyToken(got[0], "processor"); err != nil {
		t.Fatalf("token delivered on FD 3 did not verify: %v", err)
	}
}
