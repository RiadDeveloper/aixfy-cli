package blocks

// P2 fix-E repro tests (2026-11-21, T4 blocks):
// 1a — two helpers sharing one tag with different DefaultOpt values
//      silently render the last one; the conflict must fail loudly.
// 1d — RasterizeSVGToPNG writes straight to destPath, so a failed
//      encode/write leaves a partial PNG behind (and a killed build
//      leaves a truncated one). The write must be atomic: a failure
//      must leave the previous good PNG untouched and no partial file.
//      (The RLIMIT failure test for it moved to
//      p2_fix_f_rlimit_test.go — it now runs in a helper subprocess.)

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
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
	err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir, false)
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
	if err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir, false); err != nil {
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

// TestFixE_RasterizeKeepsOldPNGOnWriteFailure moved to
// p2_fix_f_rlimit_test.go: it now runs in a helper subprocess so
// the file-size limit can never break the test binary's own log
// writes.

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
