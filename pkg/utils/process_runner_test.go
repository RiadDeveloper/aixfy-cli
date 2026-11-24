package utils

import (
	"aixfy/pkg/jarsecurity"
	"errors"
	"strings"
	"testing"
	"time"
)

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

// RunExecutableWithToken: the minted token must arrive in the child
// on FD 3 (Linux), and must verify for the jar-id it was minted
// for. The child reads one line from fd 3 and echoes it back; the
// test never logs the token itself.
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
