//go:build linux

package jarsecurity

import (
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// FP2-22: on Linux a pipe failure must FAIL the spawn, never
// silently downgrade to an env-var token. The failure is forced
// for real by pinching RLIMIT_NOFILE down to the number of fds
// already open, so os.Pipe has no room for its two fds; the limit
// is restored before any assertion runs.
//
// Linux-only file: it uses syscall.Rlimit and /proc/self/fd,
// neither of which exists on Windows (go vet failed there).
// Two things keep the pinch deterministic — it used to fail on
// CI runners: runtime.GC() first, so files left open by earlier
// tests are finalized BEFORE the fds are counted, and a margin
// of 4 below the count, so a finalizer closing a stray fd
// between the count and the pipe call still leaves no room for
// the two fds os.Pipe needs.
func TestTokenChildSetupLinuxPipeFailureFails(t *testing.T) {
	var oldLimit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &oldLimit); err != nil {
		t.Fatalf("Getrlimit: %v", err)
	}
	// Drain pending finalizers before counting: an os.File left
	// open by an earlier test whose finalizer runs between the
	// count and the pipe call would free a fd and let the pipe
	// succeed.
	runtime.GC()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatalf("cannot count open fds: %v", err)
	}
	// After ReadDir closes, open fds = len(entries)-1; pin the
	// soft limit 4 below that so no new fd can be allocated even
	// if a stray finalizer closes a fd in the window. os.Pipe
	// needs two, so it fails; nothing else runs in the window.
	pin := syscall.Rlimit{Cur: uint64(len(entries) - 1 - 4), Max: oldLimit.Max}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &pin); err != nil {
		t.Fatalf("Setrlimit: %v", err)
	}
	_, env, _, setupErr := TokenChildSetup("v1.test.fake-token")
	// Restore first: assertions and test-framework output need fds.
	if rerr := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &oldLimit); rerr != nil {
		t.Fatalf("restoring RLIMIT_NOFILE: %v", rerr)
	}
	if setupErr == nil {
		t.Fatalf("TokenChildSetup with no fds left succeeded, want a loud failure")
	}
	for _, e := range env {
		if strings.HasPrefix(e, "AIXFY_TOKEN=") {
			t.Fatalf("pipe failure downgraded to an env-var token: %v", env)
		}
	}
}
