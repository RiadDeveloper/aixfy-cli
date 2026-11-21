package blocks

import (
	"bytes"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func decodeSize(t *testing.T, path string) (int, int) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return img.Bounds().Dx(), img.Bounds().Dy()
}

func pixelAt(t *testing.T, path string, x, y int) (r, g, b uint8) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	cr, cg, cb, _ := img.At(x, y).RGBA()
	return uint8(cr >> 8), uint8(cg >> 8), uint8(cb >> 8)
}

// Two components stack in order with the same 8px gap as between
// blocks, on a white background.
func TestComponentsImage_StacksInOrder(t *testing.T) {
	dir := t.TempDir()
	platformDir := filepath.Join(dir, "appinventor")
	mkFixPNG(t, filepath.Join(platformDir, "CompA", "blocks.png"), 100, 30, color.RGBA{255, 0, 0, 255})
	mkFixPNG(t, filepath.Join(platformDir, "CompB", "blocks.png"), 80, 50, color.RGBA{0, 0, 255, 255})
	if err := WriteComponentsImage(platformDir, []string{"CompA", "CompB"}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(platformDir, "components.png")
	w, h := decodeSize(t, out)
	if w != 100 || h != 30+8+50 {
		t.Fatalf("components.png is %dx%d, want 100x88", w, h)
	}
	if r, g, b := pixelAt(t, out, 5, 5); r != 255 || g != 0 || b != 0 {
		t.Fatalf("top must be CompA (red), got R=%d G=%d B=%d", r, g, b)
	}
	// The 8px gap between components stays white.
	if r, g, b := pixelAt(t, out, 5, 34); r != 255 || g != 255 || b != 255 {
		t.Fatalf("gap between components must be white, got R=%d G=%d B=%d", r, g, b)
	}
	if r, g, b := pixelAt(t, out, 5, 43); r != 0 || g != 0 || b != 255 {
		t.Fatalf("bottom must be CompB (blue), got R=%d G=%d B=%d", r, g, b)
	}
}

// A single-component extension's components.png is its blocks.png.
func TestComponentsImage_SingleMatchesBlocks(t *testing.T) {
	dir := t.TempDir()
	platformDir := filepath.Join(dir, "appinventor")
	mkFixPNG(t, filepath.Join(platformDir, "Comp", "blocks.png"), 120, 40, color.RGBA{0, 200, 0, 255})
	if err := WriteComponentsImage(platformDir, []string{"Comp"}); err != nil {
		t.Fatal(err)
	}
	blocks, err := os.ReadFile(filepath.Join(platformDir, "Comp", "blocks.png"))
	if err != nil {
		t.Fatal(err)
	}
	combined, err := os.ReadFile(filepath.Join(platformDir, "components.png"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(blocks, combined) {
		t.Fatalf("single-component components.png must be byte-identical to blocks.png")
	}
}

// A component with no blocks is skipped, and a stale
// components.png is removed when no component has blocks.
func TestComponentsImage_SkipsEmptyAndRemovesStale(t *testing.T) {
	dir := t.TempDir()
	platformDir := filepath.Join(dir, "appinventor")
	mkFixPNG(t, filepath.Join(platformDir, "CompA", "blocks.png"), 60, 20, color.RGBA{255, 0, 0, 255})
	// CompB has a directory but no blocks.png (no blocks).
	if err := os.MkdirAll(filepath.Join(platformDir, "CompB"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := WriteComponentsImage(platformDir, []string{"CompA", "CompB"}); err != nil {
		t.Fatal(err)
	}
	w, h := decodeSize(t, filepath.Join(platformDir, "components.png"))
	if w != 60 || h != 20 {
		t.Fatalf("components.png with one empty component is %dx%d, want 60x20", w, h)
	}

	if err := os.Remove(filepath.Join(platformDir, "CompA", "blocks.png")); err != nil {
		t.Fatal(err)
	}
	if err := WriteComponentsImage(platformDir, []string{"CompA", "CompB"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(platformDir, "components.png")); !os.IsNotExist(err) {
		t.Fatalf("components.png must be removed when no component has blocks")
	}
}

// End to end: GenerateBlocksImages writes components.png for every
// builder, containing all components' blocks in order, and the
// single-component case matches blocks.png.
func TestGenerate_WritesComponentsImagePerBuilder(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	comps := `[{"name":"CompA","type":"com.x.CompA","iconName":"","events":[{"name":"Started","description":"x","params":[]}],"methods":[{"name":"DoIt","description":"d","returnType":"void","params":[]}],"blockProperties":[],"properties":[]},{"name":"CompB","type":"com.x.CompB","iconName":"","events":[{"name":"Done","description":"x","params":[]}],"methods":[],"blockProperties":[{"name":"Text","type":"text","rw":"read-write"}],"properties":[]}]`
	if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(comps), 0644); err != nil {
		t.Fatal(err)
	}
	if err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir, false); err != nil {
		t.Fatal(err)
	}
	for _, platform := range []string{"appinventor", "kodular", "niotron", "androidbuilder"} {
		base := filepath.Join(dir, "out", "blocks", platform)
		aW, aH := decodeSize(t, filepath.Join(base, "CompA", "blocks.png"))
		bW, bH := decodeSize(t, filepath.Join(base, "CompB", "blocks.png"))
		w, h := decodeSize(t, filepath.Join(base, "components.png"))
		maxW := aW
		if bW > maxW {
			maxW = bW
		}
		if w != maxW || h != aH+8+bH {
			t.Fatalf("%s components.png is %dx%d, want %dx%d (CompA %dx%d + gap + CompB %dx%d)", platform, w, h, maxW, aH+8+bH, aW, aH, bW, bH)
		}
		// CompA's blocks come first: the top of components.png
		// matches the top of CompA's blocks.png.
		ar, ag, ab := pixelAt(t, filepath.Join(base, "CompA", "blocks.png"), 5, 5)
		cr, cg, cb := pixelAt(t, filepath.Join(base, "components.png"), 5, 5)
		if ar != cr || ag != cg || ab != cb {
			t.Fatalf("%s components.png top pixel (%d,%d,%d) != CompA blocks.png top pixel (%d,%d,%d)", platform, cr, cg, cb, ar, ag, ab)
		}
	}

	// Single-component project: components.png == blocks.png.
	dir2 := t.TempDir()
	raw2 := filepath.Join(dir2, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw2, 0755); err != nil {
		t.Fatal(err)
	}
	single := `[{"name":"Solo","type":"com.x.Solo","iconName":"","events":[{"name":"Started","description":"x","params":[]}],"methods":[],"blockProperties":[],"properties":[]}]`
	if err := os.WriteFile(filepath.Join(raw2, "components.json"), []byte(single), 0644); err != nil {
		t.Fatal(err)
	}
	if err := GenerateBlocksImages(filepath.Join(raw2, "components.json"), dir2, false); err != nil {
		t.Fatal(err)
	}
	for _, platform := range []string{"appinventor", "kodular", "niotron", "androidbuilder"} {
		blocks, err := os.ReadFile(filepath.Join(dir2, "out", "blocks", platform, "Solo", "blocks.png"))
		if err != nil {
			t.Fatal(err)
		}
		combined, err := os.ReadFile(filepath.Join(dir2, "out", "blocks", platform, "components.png"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(blocks, combined) {
			t.Fatalf("%s single-component components.png must equal blocks.png", platform)
		}
	}
}
