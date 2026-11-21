package utils

// P2 fix-F repro tests (2026-11-21, T5 7b): Unzip had no limit on
// total uncompressed size or entry count (a zip bomb could fill the
// disk), and symlink entries were extracted as regular files
// containing the link target text. Both must fail loudly instead.

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func fixF7bWriteZip(t *testing.T, path string, entries []struct {
	name string
	mode fs.FileMode
	data []byte
}) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	defer zw.Close()
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Store}
		hdr.SetMode(e.mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFixF_UnzipRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "evil.zip")
	fixF7bWriteZip(t, src, []struct {
		name string
		mode fs.FileMode
		data []byte
	}{
		{"link", fs.ModeSymlink | 0o777, []byte("/etc/passwd")},
		{"plain.txt", 0o644, []byte("hi")},
	})
	dest := filepath.Join(dir, "out")
	if err := Unzip(src, dest); err == nil {
		t.Fatalf("a symlink entry must fail extraction, not be written as a regular file")
	}
	if _, err := os.Lstat(filepath.Join(dest, "link")); err == nil {
		t.Fatalf("the symlink entry must not land in the destination at all")
	}
}

func TestFixF_UnzipCapsTotalSize(t *testing.T) {
	oldMax := MaxUnzipBytes
	MaxUnzipBytes = 100
	defer func() { MaxUnzipBytes = oldMax }()
	dir := t.TempDir()
	src := filepath.Join(dir, "bomb.zip")
	fixF7bWriteZip(t, src, []struct {
		name string
		mode fs.FileMode
		data []byte
	}{
		{"big.bin", 0o644, bytes.Repeat([]byte("x"), 200)},
	})
	if err := Unzip(src, filepath.Join(dir, "out")); err == nil {
		t.Fatalf("200 uncompressed bytes with a 100-byte cap must fail")
	}
}

func TestFixF_UnzipCapsEntryCount(t *testing.T) {
	oldMax := MaxUnzipEntries
	MaxUnzipEntries = 2
	defer func() { MaxUnzipEntries = oldMax }()
	dir := t.TempDir()
	src := filepath.Join(dir, "many.zip")
	fixF7bWriteZip(t, src, []struct {
		name string
		mode fs.FileMode
		data []byte
	}{
		{"a.txt", 0o644, []byte("a")},
		{"b.txt", 0o644, []byte("b")},
		{"c.txt", 0o644, []byte("c")},
	})
	if err := Unzip(src, filepath.Join(dir, "out")); err == nil {
		t.Fatalf("3 entries with a 2-entry cap must fail")
	}
}
