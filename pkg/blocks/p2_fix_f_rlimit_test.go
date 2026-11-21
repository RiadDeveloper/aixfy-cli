//go:build linux || darwin

package blocks

// P2 fix-F hardening (2026-11-21) of the fix-E RLIMIT test
// (TestFixE_RasterizeKeepsOldPNGOnWriteFailure): the test used to
// set a process-wide RLIMIT_FSIZE (Cur=64) inside the test binary,
// and the same shape of failure hit pkg/commands during E
// verification ("testing: can't write .../testlog.txt: file too
// large") — the limit also throttled the test framework's own log
// writes. The failing write now happens in a helper subprocess (a
// re-exec of the test binary with -test.run plus an env-var gate)
// that lowers the limit only for itself and restores it before any
// framework output; the parent process never lowers its own limit.
// No -test.testlogfile is passed to the child, so the child cannot
// break the parent's log either. Unix-only: RLIMIT_FSIZE and
// SIGXFSZ do not exist on Windows (this also fixes the Windows vet
// break the old in-process test caused).

import (
	"bytes"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
)

// fixFRlimitChildEnv gates the re-exec: the parent sets it to
// "rasterize", the child sees it and runs the RLIMIT part.
const fixFRlimitChildEnv = "AIXFY_FIXF_RLIMIT_CHILD"

func TestFixE_RasterizeKeepsOldPNGOnWriteFailure(t *testing.T) {
	if os.Getenv(fixFRlimitChildEnv) == "rasterize" {
		testFixERasterizeChild(t)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestFixE_RasterizeKeepsOldPNGOnWriteFailure$", "-test.v")
	cmd.Env = append(os.Environ(), fixFRlimitChildEnv+"=rasterize")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("rlimit child failed: %v\n%s", err, out)
	}
}

// testFixERasterizeChild runs inside the helper subprocess: it
// lowers its own file-size limit, attempts the rasterize, and
// restores the limit before asserting anything, so no test
// framework output ever runs under the tiny limit. (With the
// file-size limit set tiny, the PNG bytes cannot be written out —
// the old code truncated destPath with os.Create first and then
// failed mid-encode, leaving a partial file; the atomic write must
// leave the previous good PNG byte-identical and return an error.)
func testFixERasterizeChild(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "block.png")
	orig := writeFixEPNG(t, dest)

	var oldLimit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &oldLimit); err != nil {
		t.Skipf("cannot read RLIMIT_FSIZE: %v", err)
	}
	// Ignore SIGXFSZ so the overflowing write fails with EFBIG
	// instead of killing the test process.
	signal.Ignore(syscall.SIGXFSZ)
	restore := func() {
		signal.Reset(syscall.SIGXFSZ)
		_ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &oldLimit)
	}
	defer restore()
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 64, Max: oldLimit.Max}); err != nil {
		t.Skipf("cannot set RLIMIT_FSIZE: %v", err)
	}
	err := RasterizeSVGToPNG([]byte(fixERasterSVG), dest)
	// Restore BEFORE any assertion output.
	restore()
	if err == nil {
		t.Fatalf("rasterize with a 64-byte file-size limit must fail")
	}
	after, readErr := os.ReadFile(dest)
	if readErr != nil {
		t.Fatalf("dest PNG must still exist after a failed rasterize: %v", readErr)
	}
	if !bytes.Equal(after, orig) {
		t.Fatalf("failed rasterize must leave the old PNG untouched: was %d bytes, now %d bytes", len(orig), len(after))
	}
	// No stray temp file left behind next to the destination.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "block.png" {
			t.Fatalf("stray file left after failed rasterize: %s", e.Name())
		}
	}
}
