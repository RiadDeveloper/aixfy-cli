package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Shared fake executables for the tests.
//
// A shell script cannot be executed on Windows, so every test that
// RUNS a fake tool (java, javac, cmake, strip, powershell, ...)
// needs a real binary there. The tests build one tiny program
// (testdata/fakeexe/main.go) once per test run and copy it to
// whatever name they need, with a .behavior sidecar describing
// what it does — the same binary runs on Unix too, so the fakes
// behave identically on every OS. Tests that only STAT a fake
// tool (a JDK dir, an NDK strip) keep writing plain files: they
// never execute anything.

// fakeExeBehavior describes what a fake executable does when run.
type fakeExeBehavior struct {
	Stdout string // line printed to stdout
	Stderr string // line printed to stderr
	// ExitCode is the process exit code (0 when unset).
	ExitCode int
	// Sleep pauses before printing/exiting (a hung tool).
	Sleep time.Duration
	// GrandchildHold spawns a child holding stdout/stderr open
	// for this long, then exits at once (the R2-N1 pipe-drain
	// shape: the caller must give up at its own timeout, not
	// wait for the grandchild).
	GrandchildHold time.Duration
}

var (
	fakeExeMu  sync.Mutex
	fakeExeBin string
)

// buildFakeExeOnce compiles testdata/fakeexe and returns the
// binary's path. It needs the `go` tool at test time — true while
// `go test` itself runs, but NOT necessarily on the test's PATH: a
// test may empty PATH (t.Setenv("PATH", t.TempDir())) before the
// first fake-exe build, so a build failure here is transient and
// must never be cached — the old sync.Once shape cached the error
// and poisoned every later writeFakeExe call in the run (any
// filtered run starting at TestCheckTermux failed spuriously).
func buildFakeExeOnce() (string, error) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		return "", errFakeExeNoCaller
	}
	srcDir := filepath.Join(filepath.Dir(thisFile), "testdata", "fakeexe")
	tmpDir, err := os.MkdirTemp("", "aixfy-fakeexe-*")
	if err != nil {
		return "", err
	}
	out := filepath.Join(tmpDir, "fakeexe")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = srcDir
	if raw, err := cmd.CombinedOutput(); err != nil {
		return "", errFakeExeBuildFailed{err, raw}
	}
	return out, nil
}

// builtFakeExe compiles testdata/fakeexe once and returns the
// binary's path. Only a successful build is cached; a failed
// build is retried on the next call (see buildFakeExeOnce).
func builtFakeExe(t *testing.T) string {
	t.Helper()
	fakeExeMu.Lock()
	defer fakeExeMu.Unlock()
	if fakeExeBin != "" {
		return fakeExeBin
	}
	out, err := buildFakeExeOnce()
	if err != nil {
		t.Fatalf("building the fake test executable: %v", err)
	}
	fakeExeBin = out
	return fakeExeBin
}

type errFakeExeBuildFailed struct {
	err error
	out []byte
}

func (e errFakeExeBuildFailed) Error() string {
	return e.err.Error() + ": " + strings.TrimSpace(string(e.out))
}

// errFakeExeNoCaller is returned when runtime.Caller cannot locate
// this test file (it always can in practice).
var errFakeExeNoCaller = errorString("runtime.Caller failed")

type errorString string

func (e errorString) Error() string { return string(e) }

// writeFakeExe copies the shared fake executable to dir/name
// (name.exe on Windows) with a .behavior sidecar describing what
// it does, and returns its path.
func writeFakeExe(t *testing.T, dir, name string, b fakeExeBehavior) string {
	t.Helper()
	src := builtFakeExe(t)
	dst := filepath.Join(dir, exeNameFor(name))
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read fake executable: %v", err)
	}
	if err := os.WriteFile(dst, raw, 0755); err != nil {
		t.Fatalf("write fake executable %s: %v", dst, err)
	}
	var lines []string
	if b.Stdout != "" {
		lines = append(lines, "stdout="+strings.ReplaceAll(b.Stdout, "\n", `\n`))
	}
	if b.Stderr != "" {
		lines = append(lines, "stderr="+strings.ReplaceAll(b.Stderr, "\n", `\n`))
	}
	if b.ExitCode != 0 {
		lines = append(lines, "exit="+strconv.Itoa(b.ExitCode))
	}
	if b.Sleep > 0 {
		lines = append(lines, "sleep_ms="+strconv.Itoa(int(b.Sleep/time.Millisecond)))
	}
	if b.GrandchildHold > 0 {
		lines = append(lines, "grandchild_ms="+strconv.Itoa(int(b.GrandchildHold/time.Millisecond)))
	}
	if len(lines) > 0 {
		if err := os.WriteFile(dst+".behavior", []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
			t.Fatalf("write fake behavior for %s: %v", dst, err)
		}
	}
	return dst
}

// setTestHome points the home directory at dir for the duration of
// the test: os.UserHomeDir reads HOME on Unix but USERPROFILE on
// Windows, so setting HOME alone leaves the real profile (and any
// NDK/SDK under it) in play on Windows — and os.UserConfigDir
// reads XDG_CONFIG_HOME first on Linux (it wins over HOME) and
// APPDATA on Windows, so those leak the real profile too unless
// pinned. Each var points at its own temp dir under home, so a
// leaked resolution lands inside the test's temp tree, never in
// the real profile.
func setTestHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, ".config"))
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", dir)
		t.Setenv("APPDATA", filepath.Join(dir, "AppData", "Roaming"))
	}
}
