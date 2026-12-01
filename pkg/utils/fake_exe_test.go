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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

var (
	utilsFakeExeOnce sync.Once
	utilsFakeExePath string
	utilsFakeExeErr  error
)

// utilsFakeExe builds the shared fake executable once and returns
// its path. The behaviour file next to it makes it spawn a
// grandchild that holds stdout/stderr open for 6 seconds and exit
// at once — the R2-N1 pipe-drain shape.
func utilsFakeExe(t *testing.T) string {
	t.Helper()
	utilsFakeExeOnce.Do(func() {
		dir, err := os.MkdirTemp("", "aixfy-utils-fakeexe-*")
		if err != nil {
			utilsFakeExeErr = err
			return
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
			utilsFakeExeErr = fmt.Errorf("go build fakeexe: %w: %s", err, strings.TrimSpace(string(buildOut)))
			return
		}
		utilsFakeExePath = out
		if err := os.WriteFile(out+".behavior", []byte("grandchild_ms=6000\n"), 0644); err != nil {
			utilsFakeExeErr = err
			return
		}
	})
	if utilsFakeExeErr != nil {
		t.Fatalf("building the fake executable: %v", utilsFakeExeErr)
	}
	return utilsFakeExePath
}
