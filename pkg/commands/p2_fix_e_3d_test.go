package commands

// P2 fix-E repro test (2026-11-21, T4 aarrename 3d): a repacked AAR
// loses each entry's original compression method, mode, comment and
// extra fields — a Stored .so gets re-deflated and entry metadata is
// dropped.

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestFixE_RepackedEntryHeaderPreservesEntry(t *testing.T) {
	dir := t.TempDir()
	aarPath := filepath.Join(dir, "lib.aar")
	f, err := os.Create(aarPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	// A Stored .so with a comment, a unix mode and two extra fields:
	// a harmless custom one (must survive) and an extended-timestamp
	// one (must be stripped — it carries wall-clock time and would
	// break reproducible builds).
	extra := []byte{
		0x99, 0x99, 0x02, 0x00, 'a', 'b', // custom extra tag 0x9999
		0x55, 0x54, 0x05, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, // 0x5455 timestamp
	}
	hdr := &zip.FileHeader{
		Name:          "jni/arm64-v8a/libfoo.so",
		Method:        zip.Store,
		Comment:       "native lib",
		ExternalAttrs: 0755 << 16,
		Extra:         extra,
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("fake-so-bytes")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(aarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	if len(zr.File) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(zr.File))
	}
	got := repackedEntryHeader(zr.File[0], zr.File[0].Name)
	if got.Method != zip.Store {
		t.Fatalf("a Stored .so must stay Stored, got method %d (Deflate=%d)", got.Method, zip.Deflate)
	}
	if got.Comment != "native lib" {
		t.Fatalf("entry comment must be preserved, got %q", got.Comment)
	}
	if got.ExternalAttrs != 0755<<16 {
		t.Fatalf("entry unix mode must be preserved, got %o", got.ExternalAttrs)
	}
	if !bytes.Contains(got.Extra, []byte{'a', 'b'}) {
		t.Fatalf("the harmless custom extra field must be preserved, got %x", got.Extra)
	}
	if bytes.Contains(got.Extra, []byte{0x55, 0x54}) {
		t.Fatalf("the extended-timestamp extra field must be stripped (reproducibility), got %x", got.Extra)
	}
}
