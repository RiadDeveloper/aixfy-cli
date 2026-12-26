package blocks

import (
	"os"
	"path/filepath"
	"testing"
)

// Generated block PNGs sit in shared storage on a phone, so out/
// and the PNG cache must carry .nomedia or every block image
// lands in the gallery.
func TestGenerateBlocksImagesWritesNoMedia(t *testing.T) {
	dir := t.TempDir()
	components := filepath.Join(dir, "components.json")
	if err := os.WriteFile(components, []byte(pngCacheFixtureJSON), 0644); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(dir, "block-png-cache")
	proj := filepath.Join(dir, "proj")
	if err := GenerateBlocksImagesCached(components, proj, false, cacheDir); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(proj, "out", ".nomedia"),
		filepath.Join(cacheDir, ".nomedia"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s must exist: %v", path, err)
		}
	}
	// The marker stays out of out/blocks itself: that tree's exact
	// file set is verified by the docs/blocks cache.
	if _, err := os.Stat(filepath.Join(proj, "out", "blocks", ".nomedia")); !os.IsNotExist(err) {
		t.Errorf("out/blocks/.nomedia must not be written, stat err=%v", err)
	}
}
