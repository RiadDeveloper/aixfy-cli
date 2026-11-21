package commands

// P2 fix-E repro test (2026-11-21, T4 app_assets collision): the
// collision check compared the full `assets:` path against the app
// asset's basename, so a nested `assets:` entry (img/logo.png)
// never collided with app asset logo.png.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFixE_AppAssetsNestedCollision(t *testing.T) {
	dir := t.TempDir()
	// Both files exist, so the collision check itself is reached.
	// assets: holds a nested entry (unvalidated at this point — the
	// collision check runs before ValidateAssets in Run). Its base
	// name collides with the app_assets entry's staged name.
	for _, p := range []string{"other/file.json", "data/nested/file.json"} {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("{}"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	_, err := ValidateAppAssets(dir, []string{"other/file.json"}, []string{"data/nested/file.json"})
	if err == nil {
		t.Fatalf("app_assets other/file.json must collide with assets: data/nested/file.json (both stage as assets/file.json)")
	}
	if !strings.Contains(err.Error(), "file.json") {
		t.Fatalf("the collision error must name the file: %v", err)
	}
}
