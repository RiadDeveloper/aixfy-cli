package blocks

import (
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Tests for the round-3 P2 Auditor C fixes (C7/C8/C11/C12/C19/C22).

// C12: a corrupt block PNG must fail the combined image with the
// file named — not silently disappear from blocks.png.
func TestFix_CombinedErrorsOnUnreadablePNG(t *testing.T) {
	dir := t.TempDir()
	comp := filepath.Join(dir, "Comp")
	mkFixPNG(t, filepath.Join(comp, "Event", "Good.png"), 100, 60, color.RGBA{0, 255, 0, 255})
	if err := os.MkdirAll(filepath.Join(comp, "Event"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(comp, "Event", "Broken.png"), []byte("this is not a png"), 0644); err != nil {
		t.Fatal(err)
	}
	ordered := []string{
		filepath.Join("Event", "Good.png"),
		filepath.Join("Event", "Broken.png"),
	}
	err := WriteCombinedBlocksImageOrdered(comp, ordered)
	if err == nil {
		t.Fatal("combined image must fail on an unreadable PNG")
	}
	if !strings.Contains(err.Error(), "Broken.png") {
		t.Fatalf("error must name the unreadable PNG, got: %v", err)
	}
	// The good-only run still works, and leaves no temp files behind.
	if err := WriteCombinedBlocksImageOrdered(comp, []string{filepath.Join("Event", "Good.png")}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(comp)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temp file left behind after combined write: %s", e.Name())
		}
	}
}

// C22: duplicate component names in components.json must fail up
// front instead of racing goroutines on the same output files.
func TestFix_DuplicateComponentNamesError(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	j := `[{"name":"Comp","type":"com.x.Comp","events":[],"methods":[],"blockProperties":[],"properties":[]},{"name":"Comp","type":"com.y.Comp","events":[],"methods":[],"blockProperties":[],"properties":[]}]`
	if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(j), 0644); err != nil {
		t.Fatal(err)
	}
	err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir, false)
	if err == nil {
		t.Fatal("duplicate component names must fail")
	}
	if !strings.Contains(err.Error(), "duplicate") || !strings.Contains(err.Error(), "Comp") {
		t.Fatalf("error must name the duplicate component, got: %v", err)
	}
}

// C11: an empty components.json must still wipe stale block images.
func TestFix_EmptyComponentsWipesStaleImages(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(dir, "out", "blocks", "appinventor", "OldComp")
	mkFixPNG(t, filepath.Join(stale, "blocks.png"), 50, 30, color.RGBA{255, 0, 0, 255})
	if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(`[]`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir, false); err != nil {
		t.Fatalf("empty components.json must not fail: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out", "blocks", "appinventor")); !os.IsNotExist(err) {
		t.Fatal("stale platform block images must be wiped for an empty components.json")
	}
}

// C7/C8: Niotron colour text is #RRGGBBFF (full opacity, like the
// Kodular/Android Builder branches — not the old #01 prefix), and
// colour values that are not hex fall back to black instead of
// breaking the SVG.
func TestFix_DesignerColourValidation(t *testing.T) {
	niotron := GenerateDesignerSVG("niotron", &ComponentDesignerProperty{Name: "Background", EditorType: "color", DefaultValue: "0xFFFF0000"})
	if strings.Contains(niotron, "#01") {
		t.Fatalf("niotron colour must not use the #01 alpha prefix: %s", niotron)
	}
	if !strings.Contains(niotron, "#FF0000FF") {
		t.Fatalf("niotron colour text must be #FF0000FF, got: %s", niotron)
	}
	if !strings.Contains(niotron, `fill="#FF0000"`) {
		t.Fatalf("niotron fill circle must use the same 6-digit hex: %s", niotron)
	}

	// A decimal integer default is not a colour: black, not raw text.
	ai := GenerateDesignerSVG("appinventor", &ComponentDesignerProperty{Name: "Background", EditorType: "color", DefaultValue: "-16777216"})
	if !strings.Contains(ai, `fill="#000000"`) {
		t.Fatalf("non-hex colour must fall back to #000000: %s", ai)
	}
	if strings.Contains(ai, "-16777216") {
		t.Fatalf("raw default must not leak into the SVG: %s", ai)
	}

	// A quote/bracket in the default must not escape the attribute.
	evil := GenerateDesignerSVG("appinventor", &ComponentDesignerProperty{Name: "Background", EditorType: "color", DefaultValue: `"><script>alert(1)</script>`})
	if strings.Contains(evil, "<script>") {
		t.Fatalf("colour value must be validated/escaped, not interpolated raw: %s", evil)
	}
	if !strings.Contains(evil, `fill="#000000"`) {
		t.Fatalf("hostile colour value must fall back to #000000: %s", evil)
	}

	// Kodular keeps its #RRGGBBFF text form.
	kod := GenerateDesignerSVG("kodular", &ComponentDesignerProperty{Name: "Background", EditorType: "color", DefaultValue: "FF0000"})
	if !strings.Contains(kod, "#FF0000FF") {
		t.Fatalf("kodular colour text must be #FF0000FF, got: %s", kod)
	}
}

// C19: concurrent rasterization must succeed (the font-face cache
// is locked, the draw loop serialised, encode/write outside it).
func TestFix_RasterizeConcurrent(t *testing.T) {
	svg := GenerateDesignerSVG("appinventor", &ComponentDesignerProperty{Name: "Text", EditorType: "text", DefaultValue: "hello"})
	dir := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Each goroutine writes its own file: the point is
			// the shared font state, not the destination.
			dest := filepath.Join(dir, "b"+string(rune('0'+i))+".svg")
			if err := RasterizeSVGToPNG([]byte(svg), dest); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent rasterize failed: %v", err)
	}
}
