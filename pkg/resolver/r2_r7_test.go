package resolver

import (
	"testing"
)

// R2-R7: a merged save with nothing dirty fell back to a plain
// overwrite with this handle's stale in-memory map, wiping keys a
// concurrent writer added since this handle opened. Live via
// PutAll({}) — e.g. a sync that resolved zero new artifacts —
// which marks nothing dirty and then overwrote the box. A merged
// save must always merge against the on-disk file, even when this
// handle changed nothing.
func TestCacheBoxEmptyPutAllKeepsConcurrentKeys(t *testing.T) {
	dir := t.TempDir()
	// Two handles on the same box file, both opened while it is
	// empty — so the first handle's in-memory map is stale the
	// moment the second handle writes.
	boxA, err := OpenCacheBox(dir, "test")
	if err != nil {
		t.Fatalf("OpenCacheBox A: %v", err)
	}
	boxB, err := OpenCacheBox(dir, "test")
	if err != nil {
		t.Fatalf("OpenCacheBox B: %v", err)
	}
	if err := boxB.Put("org.example:concurrent:1.0", Artifact{Coordinate: "org.example:concurrent:1.0", Scope: ScopeCompile}); err != nil {
		t.Fatalf("concurrent Put: %v", err)
	}
	// The empty PutAll marks nothing dirty — pre-fix it overwrote
	// the file with boxA's stale empty map and wiped the key.
	if err := boxA.PutAll(map[string]Artifact{}); err != nil {
		t.Fatalf("empty PutAll: %v", err)
	}
	reopened, err := OpenCacheBox(dir, "test")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, err := reopened.Get("org.example:concurrent:1.0")
	if err != nil || got == nil {
		t.Fatalf("concurrent key lost after an empty PutAll from a stale handle (got %v, err %v)", got, err)
	}
}

// TestCacheBoxNoOpSaveRefreshesStaleHandle: the same shape without
// PutAll — a handle that only re-saves (e.g. after a Retain that
// changed nothing elsewhere) must pick up the concurrent keys
// into its own in-memory map instead of overwriting them.
func TestCacheBoxMergedSaveWithDirtyKeysKeepsConcurrentKeys(t *testing.T) {
	dir := t.TempDir()
	boxA, err := OpenCacheBox(dir, "test")
	if err != nil {
		t.Fatalf("OpenCacheBox A: %v", err)
	}
	boxB, err := OpenCacheBox(dir, "test")
	if err != nil {
		t.Fatalf("OpenCacheBox B: %v", err)
	}
	if err := boxB.Put("org.example:concurrent:1.0", Artifact{Coordinate: "org.example:concurrent:1.0", Scope: ScopeCompile}); err != nil {
		t.Fatalf("concurrent Put: %v", err)
	}
	// boxA writes its own key: the merged save must keep BOTH.
	if err := boxA.Put("org.example:own:1.0", Artifact{Coordinate: "org.example:own:1.0", Scope: ScopeCompile}); err != nil {
		t.Fatalf("own Put: %v", err)
	}
	reopened, err := OpenCacheBox(dir, "test")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	for _, key := range []string{"org.example:concurrent:1.0", "org.example:own:1.0"} {
		got, err := reopened.Get(key)
		if err != nil || got == nil {
			t.Fatalf("key %s missing after merged save (got %v, err %v)", key, got, err)
		}
	}
}
