//go:build !windows

package utils

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"aixfy/pkg/jarsecurity"
)

// The token channel is FD 3 on Linux (docs/jar-security.md §2) —
// the child reads one line off FD 3 and echoes it back, and the
// echoed token must verify. On macOS the token travels in the
// AIXFY_TOKEN environment variable instead (TokenChildSetup: FD
// inheritance for java/javac is not reliable there), so there is
// no FD 3 for a darwin child to read — /bin/sh reports "Bad file
// descriptor" — and the FD-3 test only runs on Linux (see
// TestRunExecutableWithTokenDeliversViaEnvVar below for the
// macOS channel). Windows carries the token in the environment
// too, and Go's exec cannot pass extra file descriptors to a
// Windows child at all, so this file is Unix-only by design.
func TestRunExecutableWithTokenDeliversOnFD3(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skipf("FD-3 token delivery is Linux-only; %s uses the AIXFY_TOKEN environment variable", runtime.GOOS)
	}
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

// TestRunExecutableWithTokenDeliversViaEnvVar: the macOS half of
// the test above — on darwin the child reads the token from
// $AIXFY_TOKEN and echoes it back, and the echoed token must
// verify. Same intent (the minted token reaches the child intact),
// different channel, because that is the channel the product
// uses on macOS.
func TestRunExecutableWithTokenDeliversViaEnvVar(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skipf("AIXFY_TOKEN delivery is the macOS channel; %s uses FD 3", runtime.GOOS)
	}
	var got []string
	pr := &ProcessRunner{LogCallback: func(line string) { got = append(got, line) }}
	err := pr.RunExecutableWithToken("/bin/sh", []string{"-c", "printf '%s\\n' \"$AIXFY_TOKEN\""}, nil, "processor")
	if err != nil {
		t.Fatalf("RunExecutableWithToken: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("child echoed %d lines, want 1: %v", len(got), got)
	}
	if err := jarsecurity.VerifyToken(got[0], "processor"); err != nil {
		t.Fatalf("token delivered via AIXFY_TOKEN did not verify: %v", err)
	}
}

// C1-L3: Go assigns child FDs from ExtraFiles starting at 3, in
// order — so with a non-empty ExtraFiles the token pipe would land
// on FD 3+len(ExtraFiles) while the jar is told to read FD 3. The
// token methods must fail loudly instead of handing the child a
// misaligned FD. No child is spawned here at all: the error comes
// before minting.
func TestRunExecutableWithTokenRefusesExtraFiles(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	pr := &ProcessRunner{ExtraFiles: []*os.File{r}}
	if err := pr.RunExecutableWithToken("/bin/true", nil, nil, "processor"); err == nil {
		t.Error("RunExecutableWithToken with ExtraFiles set returned nil error, want a loud refusal")
	} else if !strings.Contains(err.Error(), "FD 3") {
		t.Errorf("RunExecutableWithToken with ExtraFiles set errored %q, want it to name FD 3", err.Error())
	}
	if _, err := pr.RunExecutableWithTokenOutput("/bin/true", nil, nil, "processor"); err == nil {
		t.Error("RunExecutableWithTokenOutput with ExtraFiles set returned nil error, want a loud refusal")
	} else if !strings.Contains(err.Error(), "FD 3") {
		t.Errorf("RunExecutableWithTokenOutput with ExtraFiles set errored %q, want it to name FD 3", err.Error())
	}
}
