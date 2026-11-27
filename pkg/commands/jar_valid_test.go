package commands

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

// TestIsValidJarFile (A-IMP-6): the old check only opened the
// central directory, so a jar with truncated entry data passed.
// The strengthened check verifies each entry's local header and
// that its declared compressed bytes fit inside the file.
func TestIsValidJarFile(t *testing.T) {
	dir := t.TempDir()

	// A genuinely valid jar passes.
	good := filepath.Join(dir, "good.jar")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("com/example/Foo.class")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("fake-class-bytes")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(good, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	if !isValidJarFile(good) {
		t.Error("valid jar reported invalid")
	}

	// A file cut in half fails (central directory gone).
	cut := filepath.Join(dir, "cut.jar")
	if err := os.WriteFile(cut, buf.Bytes()[:len(buf.Bytes())/2], 0644); err != nil {
		t.Fatal(err)
	}
	if isValidJarFile(cut) {
		t.Error("truncated jar (no central directory) reported valid")
	}

	// A torn local header fails: the first entry's PK\x03\x04
	// signature is destroyed, the central directory is untouched.
	torn := filepath.Join(dir, "torn.jar")
	tornBytes := append([]byte(nil), buf.Bytes()...)
	tornBytes[0] = 'X'
	if err := os.WriteFile(torn, tornBytes, 0644); err != nil {
		t.Fatal(err)
	}
	if isValidJarFile(torn) {
		t.Error("jar with a torn local header reported valid")
	}

	// A jar whose central directory claims more compressed bytes
	// than the file holds fails: the entry data is short, but the
	// central directory is intact — exactly the case the old
	// check (open central directory only) passed.
	lying := filepath.Join(dir, "lying.jar")
	if err := os.WriteFile(lying, lyingJar(t, "com/example/Foo.class", []byte("fake-class-bytes"), 100), 0644); err != nil {
		t.Fatal(err)
	}
	if isValidJarFile(lying) {
		t.Error("jar with entry data shorter than its declared size reported valid")
	}

	// The same jar with an honest size passes.
	honest := filepath.Join(dir, "honest.jar")
	if err := os.WriteFile(honest, lyingJar(t, "com/example/Foo.class", []byte("fake-class-bytes"), 0), 0644); err != nil {
		t.Fatal(err)
	}
	if !isValidJarFile(honest) {
		t.Error("hand-built jar with honest sizes reported invalid")
	}

	// Not a jar at all, and a missing file, both fail.
	notJar := filepath.Join(dir, "not.jar")
	if err := os.WriteFile(notJar, []byte("this is not a zip file"), 0644); err != nil {
		t.Fatal(err)
	}
	if isValidJarFile(notJar) {
		t.Error("non-zip file reported valid")
	}
	if isValidJarFile(filepath.Join(dir, "missing.jar")) {
		t.Error("missing file reported valid")
	}
}

// lyingJar builds a minimal stored jar by hand: one entry, with the
// central directory declaring declaredExtra more compressed bytes
// than the entry actually carries (0 for an honest jar).
func lyingJar(t *testing.T, name string, data []byte, declaredExtra int) []byte {
	t.Helper()
	var buf bytes.Buffer
	crc := crc32.ChecksumIEEE(data)
	declared := uint32(len(data) + declaredExtra)

	// Local file header.
	binary.Write(&buf, binary.LittleEndian, uint32(0x04034b50)) // PK\x03\x04
	binary.Write(&buf, binary.LittleEndian, uint16(20))         // version needed
	binary.Write(&buf, binary.LittleEndian, uint16(0))          // flags
	binary.Write(&buf, binary.LittleEndian, uint16(0))          // method: store
	binary.Write(&buf, binary.LittleEndian, uint16(0))          // time
	binary.Write(&buf, binary.LittleEndian, uint16(0))          // date
	binary.Write(&buf, binary.LittleEndian, crc)
	binary.Write(&buf, binary.LittleEndian, declared)          // compressed size
	binary.Write(&buf, binary.LittleEndian, uint32(len(data))) // uncompressed size
	binary.Write(&buf, binary.LittleEndian, uint16(len(name)))
	binary.Write(&buf, binary.LittleEndian, uint16(0)) // extra length
	buf.WriteString(name)
	buf.Write(data)

	// Central directory.
	cdOffset := buf.Len()
	binary.Write(&buf, binary.LittleEndian, uint32(0x02014b50)) // PK\x01\x02
	binary.Write(&buf, binary.LittleEndian, uint16(20))         // version made by
	binary.Write(&buf, binary.LittleEndian, uint16(20))         // version needed
	binary.Write(&buf, binary.LittleEndian, uint16(0))          // flags
	binary.Write(&buf, binary.LittleEndian, uint16(0))          // method: store
	binary.Write(&buf, binary.LittleEndian, uint16(0))          // time
	binary.Write(&buf, binary.LittleEndian, uint16(0))          // date
	binary.Write(&buf, binary.LittleEndian, crc)
	binary.Write(&buf, binary.LittleEndian, declared)
	binary.Write(&buf, binary.LittleEndian, uint32(len(data)))
	binary.Write(&buf, binary.LittleEndian, uint16(len(name)))
	binary.Write(&buf, binary.LittleEndian, uint16(0)) // extra
	binary.Write(&buf, binary.LittleEndian, uint16(0)) // comment
	binary.Write(&buf, binary.LittleEndian, uint16(0)) // disk
	binary.Write(&buf, binary.LittleEndian, uint16(0)) // internal attrs
	binary.Write(&buf, binary.LittleEndian, uint32(0)) // external attrs
	binary.Write(&buf, binary.LittleEndian, uint32(0)) // local header offset
	buf.WriteString(name)

	// End of central directory.
	cdSize := buf.Len() - cdOffset
	binary.Write(&buf, binary.LittleEndian, uint32(0x06054b50)) // PK\x05\x06
	binary.Write(&buf, binary.LittleEndian, uint16(0))          // disk
	binary.Write(&buf, binary.LittleEndian, uint16(0))          // cd disk
	binary.Write(&buf, binary.LittleEndian, uint16(1))          // entries this disk
	binary.Write(&buf, binary.LittleEndian, uint16(1))          // entries total
	binary.Write(&buf, binary.LittleEndian, uint32(cdSize))
	binary.Write(&buf, binary.LittleEndian, uint32(cdOffset))
	binary.Write(&buf, binary.LittleEndian, uint16(0)) // comment length
	return buf.Bytes()
}
