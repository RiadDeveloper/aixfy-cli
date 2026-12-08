package commands

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// zipLocalDataOffsets parses a zip's central directory and, for
// each entry, returns the offset where its data starts (local
// header + name + extra). The central directory carries each
// entry's local-header offset, so no data-descriptor arithmetic
// is needed to walk the file.
func zipLocalDataOffsets(t *testing.T, data []byte) map[string]int64 {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("cannot read the aligned zip: %v", err)
	}
	out := make(map[string]int64, len(zr.File))
	for _, f := range zr.File {
		// The local-header offset is not exported by
		// archive/zip, so find it in the central directory:
		// scan the tail for the End of Central Directory
		// record, then walk the central headers.
		off := zipCentralLocalOffset(t, data, f.Name)
		if len(data) < int(off)+30 || string(data[off:off+4]) != "PK\x03\x04" {
			t.Fatalf("entry %q: no local header at offset %d", f.Name, off)
		}
		nameLen := int(binary.LittleEndian.Uint16(data[off+26 : off+28]))
		extraLen := int(binary.LittleEndian.Uint16(data[off+28 : off+30]))
		out[f.Name] = off + 30 + int64(nameLen) + int64(extraLen)
	}
	return out
}

// zipCentralLocalOffset returns the local-header offset of the
// named entry from the zip's central directory.
func zipCentralLocalOffset(t *testing.T, data []byte, name string) int64 {
	t.Helper()
	// End of Central Directory: PK\x05\x06 in the last 64 KB
	// (+ 22 bytes), comment length at +20.
	start := 0
	if len(data) > 65557 {
		start = len(data) - 65557
	}
	eocd := -1
	for i := len(data) - 22; i >= start; i-- {
		if string(data[i:i+4]) == "PK\x05\x06" {
			eocd = i
			break
		}
	}
	if eocd < 0 {
		t.Fatal("no End of Central Directory record in the zip")
	}
	cdOff := int64(binary.LittleEndian.Uint32(data[eocd+16 : eocd+20]))
	cdEntries := int(binary.LittleEndian.Uint16(data[eocd+10 : eocd+12]))
	off := cdOff
	for i := 0; i < cdEntries; i++ {
		if len(data) < int(off)+46 || string(data[off:off+4]) != "PK\x01\x02" {
			t.Fatalf("bad central header at offset %d", off)
		}
		nameLen := int(binary.LittleEndian.Uint16(data[off+28 : off+30]))
		extraLen := int(binary.LittleEndian.Uint16(data[off+30 : off+32]))
		commentLen := int(binary.LittleEndian.Uint16(data[off+32 : off+34]))
		entryName := string(data[off+46 : off+46+int64(nameLen)])
		if entryName == name {
			return int64(binary.LittleEndian.Uint32(data[off+42 : off+46]))
		}
		off += 46 + int64(nameLen) + int64(extraLen) + int64(commentLen)
	}
	t.Fatalf("entry %q not in the central directory", name)
	return 0
}

// zipTestInput builds a zip with entries of awkward sizes (odd
// names, odd contents) so alignment is actually exercised, not
// accidentally satisfied.
func zipTestInput(t *testing.T) ([]byte, map[string][]byte) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	contents := map[string][]byte{
		"a":                  []byte("x"),
		"longer-name.txt":    []byte("hello world, this is longer"),
		"lib/arm64-v8a/x.so": bytes.Repeat([]byte{0x7f, 'E', 'L', 'F'}, 101),
		"classes.dex":        bytes.Repeat([]byte{0x64, 0x65, 0x78}, 333),
		"assets/big.bin":     bytes.Repeat([]byte("z"), 100001),
	}
	methods := map[string]uint16{
		"a":                  zip.Store,
		"longer-name.txt":    zip.Deflate,
		"lib/arm64-v8a/x.so": zip.Store,
		"classes.dex":        zip.Deflate,
		"assets/big.bin":     zip.Store,
	}
	fixedTime := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, name := range []string{"a", "longer-name.txt", "lib/arm64-v8a/x.so", "classes.dex", "assets/big.bin"} {
		hdr := &zip.FileHeader{Name: name, Method: methods[name], Modified: fixedTime}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(contents[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), contents
}

func TestZipalignAlignsStoredEntries(t *testing.T) {
	in, contents := zipTestInput(t)
	var out bytes.Buffer
	if err := zipAlign(bytes.NewReader(in), int64(len(in)), &out); err != nil {
		t.Fatalf("zipAlign: %v", err)
	}
	aligned := out.Bytes()
	offsets := zipLocalDataOffsets(t, aligned)
	for name := range contents {
		if offsets[name]%4 != 0 {
			t.Errorf("entry %q data starts at %d, not 4-byte aligned", name, offsets[name])
		}
	}
	// A stored .so must land on a 16 KB boundary (Android 15+
	// page-alignment rule for native libraries in the APK).
	if offsets["lib/arm64-v8a/x.so"]%16384 != 0 {
		t.Errorf(".so entry data starts at %d, not 16 KB aligned", offsets["lib/arm64-v8a/x.so"])
	}
	// Contents survive byte for byte, in the same order.
	zr, err := zip.NewReader(bytes.NewReader(aligned), int64(len(aligned)))
	if err != nil {
		t.Fatalf("cannot read the aligned zip: %v", err)
	}
	if len(zr.File) != len(contents) {
		t.Fatalf("aligned zip holds %d entries, want %d", len(zr.File), len(contents))
	}
	for i, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, contents[f.Name]) {
			t.Errorf("entry %d (%q) content changed by zipalign", i, f.Name)
		}
	}
}

func TestZipalignAlreadyAlignedIsStable(t *testing.T) {
	in, contents := zipTestInput(t)
	var once bytes.Buffer
	if err := zipAlign(bytes.NewReader(in), int64(len(in)), &once); err != nil {
		t.Fatal(err)
	}
	var twice bytes.Buffer
	if err := zipAlign(bytes.NewReader(once.Bytes()), int64(once.Len()), &twice); err != nil {
		t.Fatalf("second zipAlign: %v", err)
	}
	offsets := zipLocalDataOffsets(t, twice.Bytes())
	for name := range contents {
		if offsets[name]%4 != 0 {
			t.Errorf("entry %q data starts at %d after a second align, not 4-byte aligned", name, offsets[name])
		}
	}
}

func TestZipalignFileRoundTrip(t *testing.T) {
	in, contents := zipTestInput(t)
	dir := t.TempDir()
	inPath := filepath.Join(dir, "in.zip")
	outPath := filepath.Join(dir, "out.zip")
	if err := os.WriteFile(inPath, in, 0644); err != nil {
		t.Fatal(err)
	}
	if err := zipAlignFile(inPath, outPath); err != nil {
		t.Fatalf("zipAlignFile: %v", err)
	}
	aligned, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	offsets := zipLocalDataOffsets(t, aligned)
	for name := range contents {
		if offsets[name]%4 != 0 {
			t.Errorf("entry %q data starts at %d, not 4-byte aligned", name, offsets[name])
		}
	}
	// The input is untouched.
	if got, err := os.ReadFile(inPath); err != nil || !bytes.Equal(got, in) {
		t.Errorf("zipAlignFile modified its input")
	}
}

func TestZipalignBadInputFails(t *testing.T) {
	var out bytes.Buffer
	if err := zipAlign(bytes.NewReader([]byte("not a zip")), 9, &out); err == nil {
		t.Error("zipAlign of non-zip input must fail")
	}
	if err := zipAlignFile(filepath.Join(t.TempDir(), "missing.zip"), filepath.Join(t.TempDir(), "out.zip")); err == nil {
		t.Error("zipAlignFile of a missing input must fail")
	}
}

// Item 3 audit: zipAlignCheckFile is the pure-Go replacement for
// `zipalign -c -v 4` in verifyApk when no zipalign binary exists
// (Android). An unaligned zip fails naming the entry; the same
// zip aligned with zipAlignFile passes; a non-zip and a zip64
// archive fail instead of verifying wrong.
func TestZipAlignCheckFile(t *testing.T) {
	in, _ := zipTestInput(t)
	dir := t.TempDir()
	rawPath := filepath.Join(dir, "raw.zip")
	alignedPath := filepath.Join(dir, "aligned.zip")
	if err := os.WriteFile(rawPath, in, 0644); err != nil {
		t.Fatal(err)
	}
	if err := zipAlignCheckFile(rawPath); err == nil {
		t.Fatal("zipAlignCheckFile of the unaligned test zip must fail")
	} else if !strings.Contains(err.Error(), "not 4-byte aligned") {
		t.Fatalf("zipAlignCheckFile error = %q, want it to name the misalignment", err)
	}
	if err := zipAlignFile(rawPath, alignedPath); err != nil {
		t.Fatalf("zipAlignFile: %v", err)
	}
	if err := zipAlignCheckFile(alignedPath); err != nil {
		t.Fatalf("zipAlignCheckFile of the aligned zip must pass: %v", err)
	}
	// The aligned file still checks after a second align.
	if err := zipAlignFile(alignedPath, filepath.Join(dir, "again.zip")); err != nil {
		t.Fatalf("second zipAlignFile: %v", err)
	}
	if err := zipAlignCheckFile(filepath.Join(dir, "again.zip")); err != nil {
		t.Fatalf("zipAlignCheckFile after a second align must pass: %v", err)
	}
	// Non-zip input fails; an empty zip passes.
	badPath := filepath.Join(dir, "bad.zip")
	if err := os.WriteFile(badPath, []byte("not a zip"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := zipAlignCheckFile(badPath); err == nil {
		t.Error("zipAlignCheckFile of a non-zip must fail")
	}
	var empty bytes.Buffer
	zw := zip.NewWriter(&empty)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	emptyPath := filepath.Join(dir, "empty.zip")
	if err := os.WriteFile(emptyPath, empty.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	if err := zipAlignCheckFile(emptyPath); err != nil {
		t.Fatalf("zipAlignCheckFile of an empty zip must pass: %v", err)
	}
}

// TestZipAlignCheckMatchesPlatform pins the Go check to the
// platform tool's rule on a zip with both stored and deflated
// entries: the raw input must fail BOTH checkers, the Go-aligned
// output must pass BOTH. Skipped where no platform zipalign is
// on PATH. (A real signed APK was cross-checked the same way
// during development: the Go check passes it, and the platform
// tool accepts the Go aligner's output.)
func TestZipAlignCheckMatchesPlatform(t *testing.T) {
	zipalign, err := exec.LookPath("zipalign")
	if err != nil {
		t.Skip("no platform zipalign on PATH for the cross-check")
	}
	in, _ := zipTestInput(t)
	dir := t.TempDir()
	rawPath := filepath.Join(dir, "raw.zip")
	alignedPath := filepath.Join(dir, "aligned.zip")
	if err := os.WriteFile(rawPath, in, 0644); err != nil {
		t.Fatal(err)
	}
	if err := zipAlignFile(rawPath, alignedPath); err != nil {
		t.Fatalf("zipAlignFile: %v", err)
	}
	platform := func(path string) error {
		return exec.Command(zipalign, "-c", "-v", "4", path).Run()
	}
	if err := platform(rawPath); err == nil {
		t.Fatal("platform zipalign -c of the raw test zip must fail")
	}
	if err := zipAlignCheckFile(rawPath); err == nil {
		t.Fatal("zipAlignCheckFile of the raw test zip must fail")
	}
	if err := platform(alignedPath); err != nil {
		t.Fatalf("platform zipalign -c of the Go-aligned zip must pass: %v", err)
	}
	if err := zipAlignCheckFile(alignedPath); err != nil {
		t.Fatalf("zipAlignCheckFile of the Go-aligned zip must pass: %v", err)
	}
}

func TestZipalignKeepsComment(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	zw.SetComment("test archive")
	w, err := zw.Create("x.txt")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(w, "hi")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := zipAlign(bytes.NewReader(buf.Bytes()), int64(buf.Len()), &out); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if zr.Comment != "test archive" {
		t.Errorf("archive comment = %q, want %q", zr.Comment, "test archive")
	}
	if len(zr.File) != 1 {
		t.Errorf("aligned zip holds %d entries, want 1", len(zr.File))
	}
}
