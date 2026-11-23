//go:build !windows

package utils

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// P2 fix A2-3 (T3): CopyDir hung forever on a FIFO in the source tree —
// CopyFile opened it for reading and an open-for-read on a FIFO with
// no writer blocks indefinitely. The same function also copied
// non-atomically, dropped the source mode (0755 -> 0660), and sent
// symlinked directories into CopyFile, which fails opening a
// directory.

// runWithTimeout runs fn and reports whether it finished within d.
// A CopyDir that hangs on a FIFO never returns, so the timeout turns
// the hang into a test failure instead of a stuck suite.
func runWithTimeout(d time.Duration, fn func() error) (error, bool) {
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err, false
	case <-time.After(d):
		return nil, true
	}
}

func TestP2_A2_CopyDirRefusesFifoFast(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "ok.txt"), []byte("ok"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(src, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(tmp, "dst")
	err, timedOut := runWithTimeout(5*time.Second, func() error { return CopyDir(src, dst) })
	if timedOut {
		t.Fatal("CopyDir hung on a FIFO in the source tree (must fail fast instead)")
	}
	if err == nil {
		t.Fatal("CopyDir must fail on a FIFO entry, but it reported success")
	}
	if !strings.Contains(err.Error(), "pipe") {
		t.Fatalf("error should name the FIFO entry, got: %v", err)
	}
}

func TestP2_A2_CopyDirRefusesSocketFast(t *testing.T) {
	// Unix socket paths cap at ~108 chars, and t.TempDir() under
	// this sandbox's TMPDIR is far longer than that — use a short
	// dir directly under /tmp for the socket itself.
	tmp, err := os.MkdirTemp("/tmp", "a2sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(src, "sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dst := filepath.Join(tmp, "dst")
	cerr, timedOut := runWithTimeout(5*time.Second, func() error { return CopyDir(src, dst) })
	if timedOut {
		t.Fatal("CopyDir hung on a socket in the source tree (must fail fast instead)")
	}
	if cerr == nil {
		t.Fatal("CopyDir must fail on a socket entry, but it reported success")
	}
	if !strings.Contains(cerr.Error(), "sock") || !strings.Contains(cerr.Error(), "socket") {
		t.Fatalf("error should name the socket entry and its type, got: %v", cerr)
	}
}

func TestP2_A2_CopyDirCopiesSymlinkedDir(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	real := filepath.Join(src, "real")
	if err := os.MkdirAll(real, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "file.txt"), []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(src, "link")); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	dst := filepath.Join(tmp, "dst")
	if err := CopyDir(src, dst); err != nil {
		t.Fatalf("CopyDir must migrate a symlinked dir, got: %v", err)
	}
	st, err := os.Lstat(filepath.Join(dst, "link"))
	if err != nil {
		t.Fatalf("migrated symlink missing: %v", err)
	}
	if st.Mode()&os.ModeSymlink == 0 {
		t.Fatal("migrated link must stay a symlink, not a copied directory")
	}
	target, err := os.Readlink(filepath.Join(dst, "link"))
	if err != nil {
		t.Fatal(err)
	}
	if target != "real" {
		t.Fatalf("migrated link target = %q, want %q", target, "real")
	}
	data, err := os.ReadFile(filepath.Join(dst, "real", "file.txt"))
	if err != nil || string(data) != "data" {
		t.Fatalf("real dir not copied: data=%q err=%v", data, err)
	}
}

func TestP2_A2_CopyDirRejectsEscapingSymlink(t *testing.T) {
	// Each case on its own: an absolute link would otherwise be
	// silently followed (CopyFile copies /etc/passwd into the
	// project) and a dangling relative link fails only with a bare
	// "no such file" — neither is a rejection. The error must name
	// the symlink rule.
	for _, target := range []string{"/etc/passwd", "../../outside"} {
		tmp := t.TempDir()
		src := filepath.Join(tmp, "src")
		if err := os.MkdirAll(src, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(src, "link")); err != nil {
			t.Skip("cannot create symlinks here: " + err.Error())
		}
		err := CopyDir(src, filepath.Join(tmp, "dst"))
		if err == nil {
			t.Fatalf("CopyDir must reject symlink to %q, but it reported success", target)
		}
		if !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("error for symlink to %q should name the symlink rule, got: %v", target, err)
		}
	}
}

func TestP2_A2_CopyFilePreservesMode(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "run.sh")
	if err := os.WriteFile(src, []byte("#!/bin/sh\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// WriteFile applies the umask; set the mode explicitly so the
	// source is really 0755 (Chmod ignores the umask).
	if err := os.Chmod(src, 0755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(tmp, "sub", "run.sh")
	if err := CopyFile(src, dst); err != nil {
		t.Fatalf("CopyFile: %v", err)
	}
	st, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0755 {
		t.Fatalf("copied mode = %04o, want 0755", st.Mode().Perm())
	}
}

func TestP2_A2_CopyFileRefusesFifoFast(t *testing.T) {
	tmp := t.TempDir()
	fifo := filepath.Join(tmp, "pipe")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	err, timedOut := runWithTimeout(5*time.Second, func() error {
		return CopyFile(fifo, filepath.Join(tmp, "out"))
	})
	if timedOut {
		t.Fatal("CopyFile hung opening a FIFO (must fail fast instead)")
	}
	if err == nil {
		t.Fatal("CopyFile must fail on a FIFO, but it reported success")
	}
}
