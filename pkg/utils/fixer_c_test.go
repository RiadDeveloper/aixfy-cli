package utils

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// C18: Unzip must open the zip entry BEFORE touching the destination
// and must never leave a partial file: a corrupt entry must fail
// with the previously good file intact and no temp files behind.
func TestUnzipKeepsGoodFileOnCorruptEntry(t *testing.T) {
	dir := t.TempDir()

	// A valid zip (Store, so the data bytes sit verbatim after the
	// local header) whose good.txt data is then corrupted in place:
	// the CRC check fails at the end of the copy.
	src := filepath.Join(dir, "bad.zip")
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "good.txt", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("new-content-0123456789")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	// Local header: 30 bytes, then filename, then extra, then data.
	if !bytes.HasPrefix(raw, []byte("PK\x03\x04")) {
		t.Fatal("zip does not start with a local file header")
	}
	fnLen := int(binary.LittleEndian.Uint16(raw[26:28]))
	extraLen := int(binary.LittleEndian.Uint16(raw[28:30]))
	dataOff := 30 + fnLen + extraLen
	if dataOff >= len(raw) || raw[dataOff] != 'n' { // 'n' of "new-content…"
		t.Fatalf("could not locate entry data at offset %d", dataOff)
	}
	raw[dataOff] ^= 0xff // corrupt one data byte: CRC mismatch on read
	if err := os.WriteFile(src, raw, 0644); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(dir, "out")
	if err := os.MkdirAll(dest, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "good.txt"), []byte("original-content"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Unzip(src, dest); err == nil {
		t.Fatal("Unzip must fail on a CRC-corrupt entry")
	}
	if got, err := os.ReadFile(filepath.Join(dest, "good.txt")); err != nil || string(got) != "original-content" {
		t.Fatalf("previously good file was destroyed/changed: %q, err %v", got, err)
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".aixfy-unzip-") {
			t.Fatalf("partial temp file left behind: %s", e.Name())
		}
	}
}

// C18: an entry the reader cannot open at all (unsupported
// compression method) must fail before the destination is touched.
//
// Go's zip writer rejects unknown methods on every Go version
// (archive/zip: ErrAlgorithm), so the test cannot ask the writer
// for method 99 — it writes a valid Store entry and then patches
// the method field to 99 by hand (local header + central
// directory), so the test actually runs instead of skipping.
// The file handle is closed before Unzip runs: on Windows an
// open handle blocks the TempDir cleanup.
func TestUnzipKeepsGoodFileOnUnreadableEntry(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "weird.zip")
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "good.txt", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("data")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Patch both method fields to 99: the local header's (at
	// offset 8) and the central directory's (PK\x01\x02 + 10).
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 12 || string(raw[:4]) != "PK\x03\x04" {
		t.Fatalf("weird.zip does not start with a local header: %d bytes", len(raw))
	}
	binary.LittleEndian.PutUint16(raw[8:], 99)
	if i := bytes.LastIndex(raw, []byte("PK\x01\x02")); i < 0 || len(raw) < i+12 {
		t.Fatal("weird.zip has no central directory to patch")
	} else {
		binary.LittleEndian.PutUint16(raw[i+10:], 99)
	}
	if err := os.WriteFile(src, raw, 0644); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(dir, "out")
	if err := os.MkdirAll(dest, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "good.txt"), []byte("original-content"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Unzip(src, dest); err == nil {
		t.Fatal("Unzip must fail on an entry with an unsupported compression method")
	}
	if got, err := os.ReadFile(filepath.Join(dest, "good.txt")); err != nil || string(got) != "original-content" {
		t.Fatalf("previously good file was destroyed/changed: %q, err %v", got, err)
	}
}
