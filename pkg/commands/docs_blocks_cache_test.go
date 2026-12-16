package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Docs/blocks cache tests: a hit must skip regeneration only
// when the key covers the inputs AND every output on disk is
// byte-identical to the manifest; anything else regenerates.

const docsBlocksCacheComponents = `[{"name":"Demo","type":"com.example.Demo","version":"1","versionName":"1.0","author":"Tester","helpString":"does demo things","methods":[{"name":"Greet","description":"greets","params":[{"name":"message","type":"text"}]}],"events":[],"blockProperties":[],"properties":[]}]`

func docsBlocksCacheFixture(t *testing.T) (rawDir, cwd string) {
	t.Helper()
	cwd = t.TempDir()
	rawDir = filepath.Join(cwd, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(rawDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rawDir, "components.json"), []byte(docsBlocksCacheComponents), 0644); err != nil {
		t.Fatal(err)
	}
	return rawDir, cwd
}

func docsBlocksPNG(t *testing.T, cwd string) string {
	t.Helper()
	return filepath.Join(cwd, "out", "blocks", "appinventor", "Demo", "Method", "Greet.png")
}

// ageOutputs back-dates every generated output so a rewrite is
// visible in mtimes regardless of filesystem timestamp grain.
func ageOutputs(t *testing.T, cwd string) time.Time {
	t.Helper()
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	err := filepath.Walk(filepath.Join(cwd, "out"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			return os.Chtimes(path, old, old)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return old
}

func mtime(t *testing.T, path string) time.Time {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ModTime()
}

func TestDocsBlocksCacheHitSkipsAndRestoresPlaceholder(t *testing.T) {
	raw, cwd := docsBlocksCacheFixture(t)
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), true, false, "", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".AIXFY", docsBlocksCacheFileName)); err != nil {
		t.Fatalf("manifest not stored: %v", err)
	}
	// Simulate assemble() stamping the .aix size into the docs.
	docPath := filepath.Join(cwd, "out", "documentation.md")
	doc, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatal(err)
	}
	stamped := strings.Replace(string(doc), ":aix-size: KB", "12.34 KB", 1)
	if stamped == string(doc) {
		t.Fatal("generated docs carry no size placeholder")
	}
	if err := os.WriteFile(docPath, []byte(stamped), 0644); err != nil {
		t.Fatal(err)
	}
	old := ageOutputs(t, cwd)

	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), true, false, "", false, false); err != nil {
		t.Fatal(err)
	}
	if got := mtime(t, docsBlocksPNG(t, cwd)); !got.Equal(old) {
		t.Errorf("cache hit rewrote block PNG (mtime %v, want %v)", got, old)
	}
	doc, err = os.ReadFile(docPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "Extension Size: :aix-size: KB") {
		t.Errorf("cache hit must restore the size placeholder for assemble, got:\n%s", doc)
	}
	if strings.Contains(string(doc), "12.34 KB") {
		t.Error("stale stamped size survived the cache hit")
	}
}

func TestDocsBlocksCacheMissOnOutputDamage(t *testing.T) {
	cases := map[string]func(t *testing.T, cwd string){
		"deleted PNG": func(t *testing.T, cwd string) {
			if err := os.Remove(docsBlocksPNG(t, cwd)); err != nil {
				t.Fatal(err)
			}
		},
		"same-size corrupt PNG": func(t *testing.T, cwd string) {
			p := docsBlocksPNG(t, cwd)
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			data[0] ^= 0xff
			if err := os.WriteFile(p, data, 0644); err != nil {
				t.Fatal(err)
			}
		},
		"extra PNG": func(t *testing.T, cwd string) {
			p := filepath.Join(cwd, "out", "blocks", "appinventor", "Demo", "Method", "Stale.png")
			if err := os.WriteFile(p, []byte("stale"), 0644); err != nil {
				t.Fatal(err)
			}
		},
		"edited docs": func(t *testing.T, cwd string) {
			p := filepath.Join(cwd, "out", "documentation.md")
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, append(data, []byte("\nuser edit\n")...), 0644); err != nil {
				t.Fatal(err)
			}
		},
		"corrupt manifest": func(t *testing.T, cwd string) {
			p := filepath.Join(cwd, ".AIXFY", docsBlocksCacheFileName)
			if err := os.WriteFile(p, []byte("{not json"), 0644); err != nil {
				t.Fatal(err)
			}
		},
		"missing manifest": func(t *testing.T, cwd string) {
			if err := os.Remove(filepath.Join(cwd, ".AIXFY", docsBlocksCacheFileName)); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			raw, cwd := docsBlocksCacheFixture(t)
			if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), true, false, "", false, false); err != nil {
				t.Fatal(err)
			}
			wantPNG, err := os.ReadFile(docsBlocksPNG(t, cwd))
			if err != nil {
				t.Fatal(err)
			}
			damage(t, cwd)
			old := ageOutputs(t, cwd)
			if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), true, false, "", false, false); err != nil {
				t.Fatal(err)
			}
			if got := mtime(t, docsBlocksPNG(t, cwd)); got.Equal(old) {
				t.Error("damaged outputs must regenerate, PNG was not rewritten")
			}
			gotPNG, err := os.ReadFile(docsBlocksPNG(t, cwd))
			if err != nil {
				t.Fatal(err)
			}
			if string(gotPNG) != string(wantPNG) {
				t.Error("regenerated PNG differs from the original generation")
			}
			stale := filepath.Join(cwd, "out", "blocks", "appinventor", "Demo", "Method", "Stale.png")
			if _, err := os.Stat(stale); !os.IsNotExist(err) {
				t.Error("extra stale PNG must be wiped by regeneration")
			}
			// And the next call hits again.
			old = ageOutputs(t, cwd)
			if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), true, false, "", false, false); err != nil {
				t.Fatal(err)
			}
			if got := mtime(t, docsBlocksPNG(t, cwd)); !got.Equal(old) {
				t.Error("call after regeneration must hit the cache")
			}
		})
	}
}

func TestDocsBlocksCacheInvalidation(t *testing.T) {
	raw, cwd := docsBlocksCacheFixture(t)
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), true, false, "", false, false); err != nil {
		t.Fatal(err)
	}

	// components.json change (a renamed method) regenerates and
	// the old block image is gone.
	changed := strings.Replace(docsBlocksCacheComponents, "Greet", "Salute", 1)
	if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(changed), 0644); err != nil {
		t.Fatal(err)
	}
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), true, false, "", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cwd, "out", "blocks", "appinventor", "Demo", "Method", "Salute.png")); err != nil {
		t.Errorf("renamed method block not generated: %v", err)
	}
	if _, err := os.Stat(docsBlocksPNG(t, cwd)); !os.IsNotExist(err) {
		t.Error("old method block must be wiped")
	}

	// shadow_blocks toggle regenerates (different PNG bytes).
	old := ageOutputs(t, cwd)
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), true, false, "", true, false); err != nil {
		t.Fatal(err)
	}
	salute := filepath.Join(cwd, "out", "blocks", "appinventor", "Demo", "Method", "Salute.png")
	if got := mtime(t, salute); got.Equal(old) {
		t.Error("shadow_blocks toggle must regenerate")
	}

	// target_platform change regenerates the docs for that builder.
	old = ageOutputs(t, cwd)
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), true, false, "kodular", true, false); err != nil {
		t.Fatal(err)
	}
	if got := mtime(t, salute); got.Equal(old) {
		t.Error("target_platform change must regenerate")
	}
	doc, err := os.ReadFile(filepath.Join(cwd, "out", "documentation.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "Kodular") {
		t.Error("docs must be regenerated for the new target platform")
	}

	// The key carries no binary hash: an Aixfy release whose
	// generators did not change keeps hitting (the generator
	// version constant is the invalidation lever, covered in
	// TestDocsBlocksCacheKeyCoverage).
	old = ageOutputs(t, cwd)
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), true, false, "kodular", true, false); err != nil {
		t.Fatal(err)
	}
	if got := mtime(t, salute); !got.Equal(old) {
		t.Error("unchanged inputs must hit regardless of the binary")
	}
}

func TestDocsBlocksCacheModes(t *testing.T) {
	raw, cwd := docsBlocksCacheFixture(t)

	// Blocks only: no docs, and a second call hits.
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), false, true, "", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cwd, "out", "documentation.md")); !os.IsNotExist(err) {
		t.Error("blocks-only build must not write documentation.md")
	}
	old := ageOutputs(t, cwd)
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), false, true, "", false, false); err != nil {
		t.Fatal(err)
	}
	if got := mtime(t, docsBlocksPNG(t, cwd)); !got.Equal(old) {
		t.Error("blocks-only second call must hit")
	}

	// Neither: stale images removed (existing behaviour), and
	// re-enabling regenerates rather than trusting the manifest.
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), false, false, "", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cwd, "out", "blocks")); !os.IsNotExist(err) {
		t.Error("neither-mode must remove out/blocks")
	}
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), false, true, "", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(docsBlocksPNG(t, cwd)); err != nil {
		t.Errorf("re-enabled blocks must regenerate: %v", err)
	}

	// Docs on top of a blocks-only manifest regenerates both.
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), true, false, "", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cwd, "out", "documentation.md")); err != nil {
		t.Errorf("docs must generate after blocks-only: %v", err)
	}
}

func TestDocsBlocksCachePreservesErrorSemantics(t *testing.T) {
	cwd := t.TempDir()
	raw := filepath.Join(cwd, "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	// Missing components.json: docs fail loudly, blocks-only no-op.
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), true, false, "", false, false); err == nil {
		t.Error("docs without components.json must fail")
	}
	if err := generateDocsAndBlocks(raw, cwd, filepath.Join(cwd, "shared-cache"), filepath.Join(cwd, "block-png-cache"), false, true, "", false, false); err != nil {
		t.Errorf("blocks-only without components.json must be a no-op: %v", err)
	}
	// Unknown target platform fails loudly even with a manifest
	// from a previous good build present.
	raw2, cwd2 := docsBlocksCacheFixture(t)
	if err := generateDocsAndBlocks(raw2, cwd2, filepath.Join(cwd2, "shared-cache"), filepath.Join(cwd2, "block-png-cache"), true, false, "", false, false); err != nil {
		t.Fatal(err)
	}
	if err := generateDocsAndBlocks(raw2, cwd2, filepath.Join(cwd2, "shared-cache"), filepath.Join(cwd2, "block-png-cache"), true, false, "no-such-builder", false, false); err == nil {
		t.Error("unknown target platform must fail")
	}
	// Empty component set wipes stale images and is not cached.
	if err := os.WriteFile(filepath.Join(raw2, "components.json"), []byte("[]"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := generateDocsAndBlocks(raw2, cwd2, filepath.Join(cwd2, "shared-cache"), filepath.Join(cwd2, "block-png-cache"), true, false, "", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cwd2, "out", "blocks", "appinventor")); !os.IsNotExist(err) {
		t.Error("empty components must wipe platform block images")
	}
}

func TestNormalizeDocsSizeLine(t *testing.T) {
	cases := []struct{ in, want string }{
		{"x\nExtension Size: 12.34 KB\ny\n", "x\nExtension Size: :aix-size: KB\ny\n"},
		{"x\nExtension Size: 1.23 MB\ny\n", "x\nExtension Size: :aix-size: KB\ny\n"},
		{"x\nExtension Size: :aix-size: KB\ny\n", "x\nExtension Size: :aix-size: KB\ny\n"},
		// A description containing the pattern earlier in the
		// file is untouched; only the footer (last) line moves.
		{"Extension Size: 9.99 KB in prose\nExtension Size: 12.34 KB\n",
			"Extension Size: 9.99 KB in prose\nExtension Size: :aix-size: KB\n"},
		{"x\nExtension Size: 12.34 KB", "x\nExtension Size: :aix-size: KB"},
		{"no size line\n", "no size line\n"},
		{"x\nExtension Size: big KB\ny\n", "x\nExtension Size: big KB\ny\n"},
	}
	for _, c := range cases {
		if got := string(normalizeDocsSizeLine([]byte(c.in))); got != c.want {
			t.Errorf("normalizeDocsSizeLine(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestDocsBlocksCacheKeyCoverage(t *testing.T) {
	base := docsBlocksCacheKey([]byte("[]"), true, false, "appinventor", false, "font-a")
	variants := map[string]string{
		"components": docsBlocksCacheKey([]byte("[ ]"), true, false, "appinventor", false, "font-a"),
		"genDocs":    docsBlocksCacheKey([]byte("[]"), false, true, "", false, "font-a"),
		"platform":   docsBlocksCacheKey([]byte("[]"), true, false, "kodular", false, "font-a"),
		"shadow":     docsBlocksCacheKey([]byte("[]"), true, false, "appinventor", true, "font-a"),
		"font":       docsBlocksCacheKey([]byte("[]"), true, false, "appinventor", false, "font-b"),
	}
	for name, key := range variants {
		if key == base {
			t.Errorf("cache key must change with %s", name)
		}
	}
}

// A fresh project copy (no .AIXFY, no out/) restores the exact
// outputs from the shared store instead of re-rendering (the
// no-block-PNG-cache configuration; with the PNG cache on the
// shared store is no longer packed, see generateDocsAndBlocks);
// the
// restored docs carry the size placeholder, stale extras in a
// pre-existing out/blocks are wiped, and a corrupt shared entry
// regenerates rather than failing or serving bad bytes.
func TestDocsBlocksSharedStoreFreshCopyRestore(t *testing.T) {
	raw, cwd := docsBlocksCacheFixture(t)
	shared := filepath.Join(t.TempDir(), "docs-blocks-cache")
	if err := generateDocsAndBlocks(raw, cwd, shared, "", true, false, "", false, false); err != nil {
		t.Fatal(err)
	}
	wantPNG, err := os.ReadFile(docsBlocksPNG(t, cwd))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := filepath.Glob(filepath.Join(shared, "*.zip"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("shared store must hold one entry, got %v (%v)", entries, err)
	}

	// Fresh copy: same components.json, no manifest, no out/,
	// plus a stale extra PNG sitting in out/blocks.
	raw2, cwd2 := docsBlocksCacheFixture(t)
	stale := filepath.Join(cwd2, "out", "blocks", "appinventor", "Demo", "Method", "Stale.png")
	if err := os.MkdirAll(filepath.Dir(stale), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("stale"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := generateDocsAndBlocks(raw2, cwd2, shared, "", true, false, "", false, false); err != nil {
		t.Fatal(err)
	}
	gotPNG, err := os.ReadFile(docsBlocksPNG(t, cwd2))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotPNG) != string(wantPNG) {
		t.Error("restored PNG differs from the generated original")
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("stale extra PNG must be wiped by the restore")
	}
	doc, err := os.ReadFile(filepath.Join(cwd2, "out", "documentation.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "Extension Size: :aix-size: KB") {
		t.Error("restored docs must carry the size placeholder")
	}
	if _, err := os.Stat(filepath.Join(cwd2, ".AIXFY", docsBlocksCacheFileName)); err != nil {
		t.Errorf("restore must record the project manifest: %v", err)
	}

	// Corrupt the shared zip: a third fresh copy regenerates
	// byte-identical outputs instead of failing.
	zipBytes, err := os.ReadFile(entries[0])
	if err != nil {
		t.Fatal(err)
	}
	zipBytes[len(zipBytes)/2] ^= 0xff
	if err := os.WriteFile(entries[0], zipBytes, 0644); err != nil {
		t.Fatal(err)
	}
	raw3, cwd3 := docsBlocksCacheFixture(t)
	if err := generateDocsAndBlocks(raw3, cwd3, shared, "", true, false, "", false, false); err != nil {
		t.Fatal(err)
	}
	gotPNG, err = os.ReadFile(docsBlocksPNG(t, cwd3))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotPNG) != string(wantPNG) {
		t.Error("regenerated PNG after corrupt shared entry differs")
	}
}
