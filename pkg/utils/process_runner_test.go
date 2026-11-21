package utils

import (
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
