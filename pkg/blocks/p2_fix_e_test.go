package blocks

// P2 fix-E repro tests (2026-11-21, T4 blocks):
// 1a — two helpers sharing one tag with different DefaultOpt values
//      silently render the last one; the conflict must fail loudly.
// 1d — RasterizeSVGToPNG writes straight to destPath, so a failed
//      encode/write leaves a partial PNG behind (and a killed build
//      leaves a truncated one). The write must be atomic: a failure
//      must leave the previous good PNG untouched and no partial file.

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const fixEHelperCompsJSON = `[{"name":"Comp","type":"com.x.Comp","iconName":"",
"events":[],
"methods":[{"name":"Pick","description":"Pick one.","returnType":"text","params":[
 {"name":"mode","type":"text","helper":{"type":"OPTION_LIST","data":{"tag":"Mode","defaultOpt":"B"}}}
]}],
"blockProperties":[{"name":"Level","type":"text","rw":"read-write","helper":{"type":"OPTION_LIST","data":{"tag":"Mode","defaultOpt":"A"}}}],
"properties":[]}]`

const fixEHelperSameDefaultJSON = `[{"name":"Comp","type":"com.x.Comp","iconName":"",
"events":[],
"methods":[{"name":"Pick","description":"Pick one.","returnType":"text","params":[
 {"name":"mode","type":"text","helper":{"type":"OPTION_LIST","data":{"tag":"Mode","defaultOpt":"A"}}}
]}],
"blockProperties":[{"name":"Level","type":"text","rw":"read-write","helper":{"type":"OPTION_LIST","data":{"tag":"Mode","defaultOpt":"A"}}}],
"properties":[]}]`

func TestFixE_HelperTagDefaultConflict(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(fixEHelperCompsJSON), 0644); err != nil {
		t.Fatal(err)
	}
	err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir)
	if err == nil {
		t.Fatalf("same tag %q with defaults %q (property) and %q (method param) must fail, but generation succeeded silently", "Mode", "A", "B")
	}
	if !strings.Contains(err.Error(), "Mode") {
		t.Fatalf("conflict error must name the tag: %v", err)
	}
}

func TestFixE_HelperTagSameDefaultOK(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(fixEHelperSameDefaultJSON), 0644); err != nil {
		t.Fatal(err)
	}
	if err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir); err != nil {
		t.Fatalf("same tag with the SAME default must still generate: %v", err)
	}
}

const fixERasterSVG = `<svg width="240" height="40" xmlns="http://www.w3.org/2000/svg"><text x="10" y="18" font-size="11">Hi</text></svg>`

func writeFixEPNG(t *testing.T, path string) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{200, 30, 30, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestFixE_RasterizeKeepsOldPNGOnWriteFailure: with the file-size
// limit set tiny, the PNG bytes cannot be written out — the old code
// truncated destPath with os.Create first and then failed mid-encode,
// leaving a partial file; the atomic write must leave the previous
// good PNG byte-identical and return an error.
func TestFixE_RasterizeKeepsOldPNGOnWriteFailure(t *testing.T) {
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
	t.Cleanup(func() {
		signal.Reset(syscall.SIGXFSZ)
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &oldLimit); err != nil {
			t.Logf("restore RLIMIT_FSIZE: %v", err)
		}
	})
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 64, Max: oldLimit.Max}); err != nil {
		t.Skipf("cannot set RLIMIT_FSIZE: %v", err)
	}
	err := RasterizeSVGToPNG([]byte(fixERasterSVG), dest)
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

func TestFixE_RasterizeSuccessWritesValidPNG(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "block.png")
	if err := RasterizeSVGToPNG([]byte(fixERasterSVG), dest); err != nil {
		t.Fatalf("rasterize failed: %v", err)
	}
	f, err := os.Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := png.Decode(f); err != nil {
		t.Fatalf("rasterized output is not a valid PNG: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "block.png" {
			t.Fatalf("stray file left after successful rasterize: %s", e.Name())
		}
	}
}
