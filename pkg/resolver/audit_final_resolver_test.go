package resolver

// Regression tests for the final-round audit (2026-11-23), slice
// ANALYZER + RESOLVER: CacheBox cross-process behaviour.

import "testing"

// Two CacheBox handles on the same file (two processes — watch mode
// + a manual build) must not lose each other's Put/PutAll entries:
// the old save overwrote the file with the handle's stale in-memory
// map, so the second writer silently dropped the first writer's
// entries.
func TestFinalResolverCacheBoxConcurrentPuts(t *testing.T) {
	dir := t.TempDir()
	a, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.PutAll(map[string]Artifact{"com.example:aaa:1.0": {Coordinate: "com.example:aaa:1.0", Packaging: "jar"}}); err != nil {
		t.Fatal(err)
	}
	if err := b.PutAll(map[string]Artifact{"com.example:bbb:2.0": {Coordinate: "com.example:bbb:2.0", Packaging: "jar"}}); err != nil {
		t.Fatal(err)
	}
	c, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Get("com.example:aaa:1.0"); got == nil {
		t.Errorf("aaa entry lost by concurrent PutAll")
	}
	if got, _ := c.Get("com.example:bbb:2.0"); got == nil {
		t.Errorf("bbb entry lost by concurrent PutAll")
	}
	// The second handle's in-memory view picks the merge up too.
	if got, _ := b.Get("com.example:aaa:1.0"); got == nil {
		t.Errorf("second handle does not see the first handle's entry after its own save")
	}
}

// A merged save must not resurrect keys a concurrent Retain
// deleted: only keys this handle itself wrote are overlaid on the
// on-disk state, never keys it merely loaded.
func TestFinalResolverCacheBoxMergeKeepsRetain(t *testing.T) {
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
	// A opens before the Retain, so its in-memory map still holds
	// "old"; B prunes it; A then adds a new entry.
	a, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Retain(map[string]bool{"com.example:aaa:1.0": true}); err != nil {
		t.Fatal(err)
	}
	if err := a.PutAll(map[string]Artifact{"com.example:ccc:1.0": {Coordinate: "com.example:ccc:1.0", Packaging: "jar"}}); err != nil {
		t.Fatal(err)
	}
	c, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Get("com.example:old:1.0"); got != nil {
		t.Errorf("merged save resurrected the key a concurrent Retain deleted")
	}
	if got, _ := c.Get("com.example:aaa:1.0"); got == nil {
		t.Errorf("aaa entry lost")
	}
	if got, _ := c.Get("com.example:ccc:1.0"); got == nil {
		t.Errorf("ccc entry lost")
	}
}
