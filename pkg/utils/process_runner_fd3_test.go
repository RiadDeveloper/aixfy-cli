//go:build !windows

package utils

import (
	"aixfy/pkg/jarsecurity"
	"testing"
)

// The token channel is FD 3 on Linux (docs/jar-security.md §2) —
// the child reads one line off FD 3 and echoes it back, and the
// echoed token must verify. Windows/macOS carry the token in the
// AIXFY_TOKEN environment variable instead (TokenChildSetup), and
// Go's exec cannot pass extra file descriptors to a Windows child
// at all, so this test is Unix-only by design.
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
