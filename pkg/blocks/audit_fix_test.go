package blocks

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Folded repros for the audit round-3 blocks fixes.

func mkFixPNG(t *testing.T, path string, w, h int, c color.Color) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func topLeftPixel(t *testing.T, path string) (r, g, b uint8) {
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
	cr, cg, cb, _ := img.At(5, 5).RGBA()
	return uint8(cr >> 8), uint8(cg >> 8), uint8(cb >> 8)
}

func TestFix_CombinedRemovesStaleBlocks(t *testing.T) {
	dir := t.TempDir()
	comp := filepath.Join(dir, "Comp")
	mkFixPNG(t, filepath.Join(comp, "Event", "OldEvent.png"), 100, 60, color.RGBA{255, 0, 0, 255})
	mkFixPNG(t, filepath.Join(comp, "Method", "DoThing.png"), 80, 30, color.RGBA{0, 255, 0, 255})
	if err := WriteCombinedBlocksImage(comp); err != nil {
		t.Fatal(err)
	}
	// Rename the block: OldEvent removed, NewEvent added. The stale
	// red OldEvent must not survive in the combined image.
	os.Remove(filepath.Join(comp, "Event", "OldEvent.png"))
	mkFixPNG(t, filepath.Join(comp, "Event", "NewEvent.png"), 100, 60, color.RGBA{0, 0, 255, 255})
	if err := WriteCombinedBlocksImage(comp); err != nil {
		t.Fatal(err)
	}
	if r, g, b := topLeftPixel(t, filepath.Join(comp, "blocks.png")); r != 0 || g != 0 || b != 255 {
		t.Fatalf("top of combined image must be the blue NewEvent, got R=%d G=%d B=%d", r, g, b)
	}
	// Remove ALL block PNGs: the old blocks.png must go, not linger.
	os.Remove(filepath.Join(comp, "Event", "NewEvent.png"))
	os.Remove(filepath.Join(comp, "Method", "DoThing.png"))
	if err := WriteCombinedBlocksImage(comp); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(comp, "blocks.png")); !os.IsNotExist(err) {
		t.Fatalf("blocks.png must be removed when no blocks remain")
	}
}

func TestFix_GenerateRemovesStalePNGs(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	writeComps := func(json string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(json), 0644); err != nil {
			t.Fatal(err)
		}
		if err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir, false); err != nil {
			t.Fatal(err)
		}
	}
	j1 := `[{"name":"Comp","type":"com.x.Comp","iconName":"","events":[{"name":"OldEvent","description":"x","params":[]}],"methods":[],"blockProperties":[],"properties":[]}]`
	writeComps(j1)
	evDir := filepath.Join(dir, "out", "blocks", "appinventor", "Comp", "Event")
	if _, err := os.Stat(filepath.Join(evDir, "OldEvent.png")); err != nil {
		t.Fatalf("OldEvent.png missing after build 1: %v", err)
	}
	j2 := `[{"name":"Comp","type":"com.x.Comp","iconName":"","events":[{"name":"NewEvent","description":"x","params":[]}],"methods":[],"blockProperties":[],"properties":[]}]`
	writeComps(j2)
	if _, err := os.Stat(filepath.Join(evDir, "OldEvent.png")); !os.IsNotExist(err) {
		t.Fatalf("OldEvent.png must be gone after the rename + rebuild")
	}
	if _, err := os.Stat(filepath.Join(evDir, "NewEvent.png")); err != nil {
		t.Fatalf("NewEvent.png missing after build 2: %v", err)
	}
}

func TestFix_DuplicateGetterDecodes(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	j := `[{"name":"Comp","type":"com.x.Comp","iconName":"","events":[],"methods":[],"blockProperties":[{"name":"Text","type":"text","rw":"read-only"},{"name":"Text","type":"text","rw":"read-write"}],"properties":[]}]`
	for i := 0; i < 5; i++ {
		if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(j), 0644); err != nil {
			t.Fatal(err)
		}
		if err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir, false); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Open(filepath.Join(dir, "out", "blocks", "appinventor", "Comp", "Getter", "Text.png"))
	if err != nil {
		t.Fatalf("getter png missing: %v", err)
	}
	defer f.Close()
	if _, err := png.Decode(f); err != nil {
		t.Fatalf("getter png must decode after repeated duplicate writes: %v", err)
	}
}

func TestFix_SetterShortAmpersandNoPanic(t *testing.T) {
	for _, def := range []string{"&", "&H1", "&H"} {
		prop := &ComponentProperty{Name: "Count", Type: "number", RW: "read-write", DefaultValue: def}
		svg := GenerateSetterSVG("appinventor", "Comp", prop, nil, false)
		if len(svg) == 0 {
			t.Fatalf("empty SVG for default %q", def)
		}
	}
}

// C-P2-3: a number default written as a 6-digit "&HRRGGBB" colour
// must render all six digits ("#112233"), not the "#5566" the old
// defaultValue[4:] slice produced; an 8-digit "&HAARRGGBB" still
// drops its alpha pair.
func TestFix_SetterNumberHexColorSixDigits(t *testing.T) {
	for _, tc := range []struct{ def, want string }{
		{"&H112233", "#112233"},
		{"&HFF112233", "#112233"},
	} {
		prop := &ComponentProperty{Name: "Count", Type: "number", RW: "read-write", DefaultValue: tc.def}
		svg := GenerateSetterSVG("appinventor", "Comp", prop, nil, false)
		if !strings.Contains(svg, tc.want) {
			t.Fatalf("setter for default %q must show %q, got:\n%s", tc.def, tc.want, svg)
		}
	}
	prop := &ComponentProperty{Name: "Count", Type: "number", RW: "read-write", DefaultValue: "&H112233"}
	if svg := GenerateSetterSVG("appinventor", "Comp", prop, nil, false); strings.Contains(svg, "#5566") {
		t.Fatalf("6-digit &H colour must not render as #5566, got:\n%s", svg)
	}
}

func TestFix_CombinedOrderFollowsComponentsJSON(t *testing.T) {
	comp := ComponentMetadata{
		Name: "Comp",
		Events: []ComponentEvent{
			{Name: "Zebra"}, {Name: "Alpha"},
		},
		Methods: []ComponentMethod{{Name: "M1"}},
	}
	ordered := combinedOrder(comp)
	want := []string{
		filepath.Join("Event", "Zebra.png"),
		filepath.Join("Event", "Alpha.png"),
		filepath.Join("Method", "M1.png"),
	}
	if len(ordered) != len(want) {
		t.Fatalf("ordered=%v, want %v", ordered, want)
	}
	for i := range want {
		if ordered[i] != want[i] {
			t.Fatalf("ordered[%d]=%q, want %q (components.json order, not alphabetical)", i, ordered[i], want[i])
		}
	}
}

func TestFix_GeneratePropagatesErrors(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(`[{"name":"Comp","type":"com.x.Comp","events":[],"methods":[],"blockProperties":[],"properties":[]}]`), 0644); err != nil {
		t.Fatal(err)
	}
	// Block the output directory with a plain file so the wipe fails.
	if err := os.MkdirAll(filepath.Join(dir, "out"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "out", "blocks"), []byte("not a dir"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir, false); err == nil {
		t.Fatalf("GenerateBlocksImages must return an error when it cannot clear/write the output")
	}
}
