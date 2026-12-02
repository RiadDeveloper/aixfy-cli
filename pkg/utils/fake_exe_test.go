// Fake-exe helper for the process-runner tests: a shell script
// cannot be executed on Windows, so a test that needs a real
// process (a grandchild holding the pipes open) builds the same
// tiny Go program the commands tests use
// (pkg/commands/testdata/fakeexe) once per test run and runs that
// instead. The binary lives in a plain os.MkdirTemp directory —
// NOT a t.TempDir: a grandchild still running at the end of the
// test holds the .exe file, and on Windows a running executable
// cannot be deleted, so an auto-cleaned temp dir would fail the
// test on cleanup. The leftover dir is harmless scratch in %TEMP%.
package utils

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

var (
	utilsFakeExeByBehaviorMu sync.Mutex
	utilsFakeExeByBehavior   = map[string]string{}
)

// utilsFakeExe builds the shared fake executable once and returns
// its path. The behaviour file next to it makes it spawn a
// grandchild that holds stdout/stderr open for 6 seconds and exit
// at once — the R2-N1 pipe-drain shape.
func utilsFakeExe(t *testing.T) string {
	t.Helper()
	return utilsFakeExeWith(t, "grandchild_ms=6000\n")
}

// utilsFakeExeWith builds the shared fake executable with the
// given behaviour file and returns its path, caching one binary
// per behaviour string for the test run. Same plain-temp-dir rule
// as utilsFakeExe: NOT a t.TempDir, because a still-running
// process holds the .exe file on Windows and an auto-cleaned temp
// dir would fail the test on cleanup.
func utilsFakeExeWith(t *testing.T, behavior string) string {
	t.Helper()
	utilsFakeExeByBehaviorMu.Lock()
	defer utilsFakeExeByBehaviorMu.Unlock()
	if path, ok := utilsFakeExeByBehavior[behavior]; ok {
		return path
	}
	dir, err := os.MkdirTemp("", "aixfy-utils-fakeexe-*")
	if err != nil {
		t.Fatalf("building the fake executable: %v", err)
	}
	out := filepath.Join(dir, "fakeexe")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = filepath.Join("..", "commands", "testdata", "fakeexe")
	if buildOut, err := cmd.CombinedOutput(); err != nil {
		// Keep the compiler's message on the error so a
		// failed build is diagnosable from the test output
		// instead of a bare "exit status 1".
		t.Fatalf("building the fake executable: go build fakeexe: %v: %s", err, strings.TrimSpace(string(buildOut)))
	}
	if err := os.WriteFile(out+".behavior", []byte(behavior), 0644); err != nil {
		t.Fatalf("building the fake executable: %v", err)
	}
	utilsFakeExeByBehavior[behavior] = out
	return out
}
