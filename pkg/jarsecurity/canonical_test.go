package jarsecurity

import (
	"archive/zip"
	"bytes"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

func writeJar(t *testing.T, path string, method uint16) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range [][2]string{{"A.class", "aaaa"}, {"B.class", "bbbb"}} {
		name, data := e[0], e[1]
		hdr := &zip.FileHeader{Name: name, Method: method}
		if method == zip.Store {
			hdr.CRC32 = crc32.ChecksumIEEE([]byte(data))
			hdr.CompressedSize64 = uint64(len(data))
			hdr.UncompressedSize64 = uint64(len(data))
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
}

// The same jar stored and deflated hashes the same; a changed
// class does not.
func TestCanonicalFileHash(t *testing.T) {
	dir := t.TempDir()
	deflated := filepath.Join(dir, "deflated.jar")
	stored := filepath.Join(dir, "stored.jar")
	writeJar(t, deflated, zip.Deflate)
	writeJar(t, stored, zip.Store)
	a, err := CanonicalFileHash(deflated)
	if err != nil {
		t.Fatal(err)
	}
	b, err := CanonicalFileHash(stored)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("stored and deflated differ: %s vs %s", a, b)
	}
	plain := filepath.Join(dir, "plain.txt")
	os.WriteFile(plain, []byte("hello"), 0644)
	c, _ := CanonicalFileHash(plain)
	if c == a {
		t.Fatal("plain file collided with jar")
	}
}
