package resolver

import "testing"

// D-P2-19: Retain/Clear used a plain save() — they overwrote the file
// with this handle's stale in-memory map, so a key another process
// wrote between this handle's open and the save was silently lost
// (TOCTOU: watch mode + a manual build/sync racing). They now use
// the merged save, which applies this handle's deletions to the
// on-disk state instead of replacing it, so a concurrent writer's
// keys survive while the pruned keys stay pruned.
func TestDP2_19_RetainKeepsConcurrentPut(t *testing.T) {
	dir := t.TempDir()
	seed, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.PutAll(map[string]Artifact{
		"com.example:aaa:1.0": {Coordinate: "com.example:aaa:1.0", Packaging: "jar"},
		"com.example:old:1.0": {Coordinate: "com.example:old:1.0", Packaging: "jar"},
	}); err != nil {
		t.Fatal(err)
	}
	// A opens before B's Put, so A's in-memory map lacks ccc.
	a, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.PutAll(map[string]Artifact{
		"com.example:ccc:1.0": {Coordinate: "com.example:ccc:1.0", Packaging: "jar"},
	}); err != nil {
		t.Fatal(err)
	}
	// A's Retain must prune "old" without dropping B's "ccc".
	if err := a.Retain(map[string]bool{"com.example:aaa:1.0": true}); err != nil {
		t.Fatal(err)
	}
	c, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Get("com.example:old:1.0"); got != nil {
		t.Errorf("Retain did not prune old")
	}
	if got, _ := c.Get("com.example:aaa:1.0"); got == nil {
		t.Errorf("aaa entry lost by Retain")
	}
	if got, _ := c.Get("com.example:ccc:1.0"); got == nil {
		t.Errorf("concurrent writer's ccc entry lost by Retain (TOCTOU)")
	}
}

// Clear has the same TOCTOU: it wipes the keys this handle knows,
// but must not wipe a key another process wrote concurrently.
func TestDP2_19_ClearKeepsConcurrentPut(t *testing.T) {
	dir := t.TempDir()
	seed, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.PutAll(map[string]Artifact{
		"com.example:aaa:1.0": {Coordinate: "com.example:aaa:1.0", Packaging: "jar"},
	}); err != nil {
		t.Fatal(err)
	}
	a, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.PutAll(map[string]Artifact{
		"com.example:ccc:1.0": {Coordinate: "com.example:ccc:1.0", Packaging: "jar"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.Clear(); err != nil {
		t.Fatal(err)
	}
	c, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Get("com.example:aaa:1.0"); got != nil {
		t.Errorf("Clear did not wipe aaa")
	}
	if got, _ := c.Get("com.example:ccc:1.0"); got == nil {
		t.Errorf("concurrent writer's ccc entry lost by Clear (TOCTOU)")
	}
}
