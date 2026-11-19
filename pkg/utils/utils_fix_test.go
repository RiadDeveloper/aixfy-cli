package utils

import (
	"archive/zip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestUnzipStripsSetuid: a zip entry carrying setuid/setgid/sticky
// bits must extract without them; normal permission bits (including
// the executable bit) are preserved.
func TestUnzipStripsSetuid(t *testing.T) {
	// Exact Unix permission bits have no meaning on Windows
	// (os.Stat reports 0666/0444 there whatever the zip carries),
	// so the mode comparison below can only run on Unix.
	if runtime.GOOS == "windows" {
		t.Skip("exact Unix permission bits cannot be compared on Windows")
	}
	// Neutralize the process umask for this test so the extracted
	// modes can be compared exactly. (No test in this package runs
	// in parallel.)
	defer neutralizeUmask()()
	dir := t.TempDir()
	src := filepath.Join(dir, "evil.zip")
	f, err := os.Create(src)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	hdr := &zip.FileHeader{Name: "setuid.sh", Method: zip.Store}
	hdr.SetMode(os.ModeSetuid | 0o755) // setuid + rwxr-xr-x
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatalf("create setuid entry: %v", err)
	}
	if _, err := w.Write([]byte("#!/bin/sh\n")); err != nil {
		t.Fatalf("write entry: %v", err)
	}
	hdr2 := &zip.FileHeader{Name: "plain.txt", Method: zip.Store}
	hdr2.SetMode(0o644)
	w, err = zw.CreateHeader(hdr2)
	if err != nil {
		t.Fatalf("create plain entry: %v", err)
	}
	if _, err := w.Write([]byte("hi")); err != nil {
		t.Fatalf("write plain entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}

	dest := filepath.Join(dir, "out")
	if err := Unzip(src, dest); err != nil {
		t.Fatalf("Unzip: %v", err)
	}
	info, err := os.Stat(filepath.Join(dest, "setuid.sh"))
	if err != nil {
		t.Fatalf("stat setuid.sh: %v", err)
	}
	if info.Mode()&os.ModeSetuid != 0 {
		t.Fatalf("setuid bit survived extraction: %v", info.Mode())
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("expected mode 0755 (executable bit kept), got %v", info.Mode().Perm())
	}
	plain, err := os.Stat(filepath.Join(dest, "plain.txt"))
	if err != nil {
		t.Fatalf("stat plain.txt: %v", err)
	}
	if plain.Mode().Perm() != 0o644 {
		t.Fatalf("expected mode 0644, got %v", plain.Mode().Perm())
	}
}

// TestStreamOutputIgnoresClosedPipe (F3): a benign pipe-close must
// not be logged as "Error reading stream".
func TestStreamOutputIgnoresClosedPipe(t *testing.T) {
	var logged []string
	pr := &ProcessRunner{LogCallback: func(s string) { logged = append(logged, s) }}
	pr.streamOutput(&errReader{err: io.ErrClosedPipe})
	for _, line := range logged {
		if strings.Contains(line, "Error reading stream") {
			t.Fatalf("benign pipe close was logged as an error: %q", line)
		}
	}
	pr.streamOutput(&errReader{err: os.ErrClosed})
	for _, line := range logged {
		if strings.Contains(line, "Error reading stream") {
			t.Fatalf("benign closed-file error was logged as an error: %q", line)
		}
	}
	// A genuine read error IS still reported.
	pr.streamOutput(&errReader{err: errors.New("boom")})
	found := false
	for _, line := range logged {
		if strings.Contains(line, "Error reading stream: boom") {
			found = true
		}
	}
	if !found {
		t.Fatalf("genuine stream error was swallowed; logged: %v", logged)
	}
}

// TestStreamOutputDrainsAfterOverflow: a line over the 10 MB cap must
// not deadlock the writer — the rest of the stream is drained and a
// truncation warning is logged.
func TestStreamOutputDrainsAfterOverflow(t *testing.T) {
	var logged []string
	pr := &ProcessRunner{LogCallback: func(s string) { logged = append(logged, s) }}
	// One 11 MB line, then a normal line. Without the drain, the
	// scanner stops at the long line and the second line is lost.
	longLine := strings.Repeat("x", 11*1024*1024)
	input := longLine + "\nsecond-line\n"
	done := make(chan struct{})
	go func() {
		defer close(done)
		pr.streamOutput(strings.NewReader(input))
	}()
	<-done
	found := false
	for _, line := range logged {
		if strings.Contains(line, "exceeded the 10 MB limit") {
			found = true
		}
	}
	if !found {
		t.Fatalf("oversized line was not reported as truncated; logged %d lines", len(logged))
	}
}

type errReader struct{ err error }

func (r *errReader) Read(p []byte) (int, error) { return 0, r.err }

// TestProcessRunnerTimeout: a command that sleeps past the timeout
// must fail instead of hanging.
func TestProcessRunnerTimeout(t *testing.T) {
	pr := &ProcessRunner{Timeout: 200 * time.Millisecond}
	start := time.Now()
	err := pr.RunExecutable("sleep", []string{"30"}, nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("sleep past the timeout succeeded")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected a timeout error, got: %v", err)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("timeout did not stop the command promptly (took %v)", elapsed)
	}
}
