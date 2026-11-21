//go:build linux || darwin

package commands

// P2 fix-F hardening (2026-11-21) of the fix-E RLIMIT test
// (TestFixE_DocsSizePlaceholderWriteFailure): the test used to set a
// process-wide RLIMIT_FSIZE (Cur=16) inside the test binary, and
// twice during E verification the whole pkg/commands package failed
// with "testing: can't write .../testlog.txt: file too large" — the
// limit also throttled the test framework's own log writes. The
// failing write now happens in a helper subprocess (a re-exec of
// the test binary with -test.run plus an env-var gate) that lowers
// the limit only for itself and restores it before any framework
// output; the parent process never lowers its own limit. No
// -test.testlogfile is passed to the child, so the child cannot
// break the parent's log either. Unix-only: RLIMIT_FSIZE and
// SIGXFSZ do not exist on Windows (this also fixes the Windows vet
// break the old in-process test caused).

import (
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
)

// fixFRlimitChildEnv gates the re-exec: the parent sets it to
// "docs-size", the child sees it and runs the RLIMIT part.
const fixFRlimitChildEnv = "AIXFY_FIXF_RLIMIT_CHILD"

func TestFixE_DocsSizePlaceholderWriteFailure(t *testing.T) {
	if os.Getenv(fixFRlimitChildEnv) == "docs-size" {
		testFixEDocsSizeChild(t)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestFixE_DocsSizePlaceholderWriteFailure$", "-test.v")
	cmd.Env = append(os.Environ(), fixFRlimitChildEnv+"=docs-size")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("rlimit child failed: %v\n%s", err, out)
	}
}

// testFixEDocsSizeChild runs inside the helper subprocess: it
// lowers its own file-size limit, attempts the docs-size rewrite,
// and restores the limit before asserting anything, so no test
// framework output ever runs under the tiny limit.
func testFixEDocsSizeChild(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	docs := "Extension Size: :aix-size: KB\n"
	docPath := filepath.Join(outDir, "documentation.md")
	if err := os.WriteFile(docPath, []byte(docs), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(dir, "test.aix")
	if err := os.WriteFile(aixPath, make([]byte, 2048), 0644); err != nil {
		t.Fatal(err)
	}
	// Shrink the file-size limit so the rewrite cannot be written.
	var oldLimit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &oldLimit); err != nil {
		t.Skipf("cannot read RLIMIT_FSIZE: %v", err)
	}
	signal.Ignore(syscall.SIGXFSZ)
	restore := func() {
		signal.Reset(syscall.SIGXFSZ)
		_ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &oldLimit)
	}
	defer restore()
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 16, Max: oldLimit.Max}); err != nil {
		t.Skipf("cannot set RLIMIT_FSIZE: %v", err)
	}
	err := updateDocsSizePlaceholder(outDir, aixPath)
	// Restore BEFORE any assertion output.
	restore()
	if err == nil {
		t.Fatalf("a failed docs-size write must fail loudly, not silently leave the :aix-size: placeholder")
	}
	after, readErr := os.ReadFile(docPath)
	if readErr != nil {
		t.Fatalf("docs must still exist after a failed write: %v", readErr)
	}
	if string(after) != docs {
		t.Fatalf("a failed docs-size write must leave the docs untouched, got %q", after)
	}
}
