package blocks

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

const pngCacheFixtureJSON = `[{
  "name": "CacheProbe",
  "type": "com.example.CacheProbe",
  "version": 1,
  "versionName": "1.0",
  "description": "probe",
  "events": [{"name": "Fired", "description": "f", "params": [{"name": "msg", "type": "text"}]}],
  "methods": [{"name": "Add", "description": "a", "returnType": "number",
    "params": [{"name": "a", "type": "number"}, {"name": "b", "type": "number"}]}],
  "blockProperties": [{"name": "Title", "type": "text", "rw": "read-write"}],
  "properties": [{"name": "Enabled", "editorType": "boolean", "defaultValue": "True"}]
}]`

func pngTreeHashes(t *testing.T, root string) map[string]string {
	t.Helper()
	hashes := make(map[string]string)
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		rel, _ := filepath.Rel(root, path)
		hashes[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hashes
}

// The per-block PNG cache must serve byte-identical output on a
// hit, and a corrupt entry must be a miss that re-renders the
// same bytes — never a wrong image.
func TestBlockPNGCacheHitAndCorruption(t *testing.T) {
	dir := t.TempDir()
	components := filepath.Join(dir, "components.json")
	if err := os.WriteFile(components, []byte(pngCacheFixtureJSON), 0644); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(dir, "block-png-cache")

	proj1 := filepath.Join(dir, "p1")
	if err := GenerateBlocksImagesCached(components, proj1, false, cacheDir); err != nil {
		t.Fatal(err)
	}
	want := pngTreeHashes(t, filepath.Join(proj1, "out", "blocks"))
	if len(want) == 0 {
		t.Fatal("no PNGs generated")
	}

	// Second project, warm cache: identical bytes.
	proj2 := filepath.Join(dir, "p2")
	if err := GenerateBlocksImagesCached(components, proj2, false, cacheDir); err != nil {
		t.Fatal(err)
	}
	got := pngTreeHashes(t, filepath.Join(proj2, "out", "blocks"))
	if len(got) != len(want) {
		t.Fatalf("warm-cache tree has %d files, want %d", len(got), len(want))
	}
	for rel, sum := range want {
		if got[rel] != sum {
			t.Fatalf("warm-cache %s differs from rendered bytes", rel)
		}
	}

	// Corrupt every cache entry: still identical bytes (miss +
	// re-render), never the corrupt bytes.
	var entries []string
	_ = filepath.Walk(cacheDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			entries = append(entries, path)
		}
		return nil
	})
	if len(entries) == 0 {
		t.Fatal("cache stored nothing")
	}
	sort.Strings(entries)
	for _, e := range entries {
		if err := os.WriteFile(e, []byte("corrupt"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	proj3 := filepath.Join(dir, "p3")
	if err := GenerateBlocksImagesCached(components, proj3, false, cacheDir); err != nil {
		t.Fatal(err)
	}
	got = pngTreeHashes(t, filepath.Join(proj3, "out", "blocks"))
	for rel, sum := range want {
		if got[rel] != sum {
			t.Fatalf("corrupt-cache %s differs from rendered bytes", rel)
		}
	}

	// No cache at all: identical bytes too.
	proj4 := filepath.Join(dir, "p4")
	if err := GenerateBlocksImages(components, proj4, false); err != nil {
		t.Fatal(err)
	}
	got = pngTreeHashes(t, filepath.Join(proj4, "out", "blocks"))
	for rel, sum := range want {
		if got[rel] != sum {
			t.Fatalf("uncached %s differs from cached bytes", rel)
		}
	}
}
