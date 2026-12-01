package blocks

import (
	"image"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// C-P2-26: writePNGAtomic wrote via a CreateTemp file and renamed it
// without a chmod, so the PNG ended up 0600.
func TestP2C26_WritePNGAtomicPreservesMode(t *testing.T) {
	dir := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	path := filepath.Join(dir, "x.png")
	if err := os.WriteFile(path, []byte("old"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := writePNGAtomic(dir, "x.png", img); err != nil {
		t.Fatalf("writePNGAtomic: %v", err)
	}
	// Windows has no Unix permission bits: a file's mode always
	// reads back 0666 there, so the mode assertion only runs on
	// Unix. The content check below runs everywhere.
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0640 {
			t.Fatalf("replaced PNG mode = %v, want 0640", st.Mode())
		}
	}
	if f, err := os.Open(path); err != nil {
		t.Fatal(err)
	} else {
		defer f.Close()
		if _, _, err := image.DecodeConfig(f); err != nil {
			t.Fatalf("replaced file is not a PNG: %v", err)
		}
	}
	if err := writePNGAtomic(dir, "fresh.png", img); err != nil {
		t.Fatalf("writePNGAtomic (new): %v", err)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(filepath.Join(dir, "fresh.png")); err != nil || st.Mode().Perm() != 0644 {
			t.Fatalf("new PNG mode = %v, want 0644", st.Mode())
		}
	}
}
