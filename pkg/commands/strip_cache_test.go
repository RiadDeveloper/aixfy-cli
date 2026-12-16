package commands

import (
	"os"
	"path/filepath"
	"testing"
)

// stripCacheTestKey computes a key for the r8 fixture tree (it
// already carries the ASM jar + StripDebug classes the strip key
// hashes), failing the test on error.
func stripCacheTestKey(t *testing.T, bc *BuildCommand, jar string) string {
	t.Helper()
	key, err := bc.computeStripCacheKey(jar, "jdk-17-test")
	if err != nil {
		t.Fatalf("computeStripCacheKey: %v", err)
	}
	if len(key) != 64 {
		t.Fatalf("key = %q, want 64 hex chars", key)
	}
	return key
}

func TestStripCacheKeyDeterministicAndSensitive(t *testing.T) {
	bc, dir, merged, _, _, _ := r8CacheTestTree(t)
	base := stripCacheTestKey(t, bc, merged)
	if again := stripCacheTestKey(t, bc, merged); again != base {
		t.Fatalf("same inputs produced different keys: %s vs %s", base, again)
	}

	// A changed merged jar must move the key.
	other := filepath.Join(dir, "other.jar")
	if err := os.WriteFile(other, []byte("different merged bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if key := stripCacheTestKey(t, bc, other); key == base {
		t.Fatal("key did not change with the merged jar bytes")
	}

	// A ref-only jar (the kotlin-reflect hatch input) must move
	// the key, and so must its contents.
	ref := filepath.Join(dir, "ref.jar")
	if err := os.WriteFile(ref, []byte("ref only"), 0644); err != nil {
		t.Fatal(err)
	}
	bc.refOnlyJars = []string{ref}
	withRef := stripCacheTestKey(t, bc, merged)
	if withRef == base {
		t.Fatal("key did not change when a ref-only jar was added")
	}
	if err := os.WriteFile(ref, []byte("ref only, changed"), 0644); err != nil {
		t.Fatal(err)
	}
	if key := stripCacheTestKey(t, bc, merged); key == withRef {
		t.Fatal("key did not change with the ref-only jar bytes")
	}
	bc.refOnlyJars = nil

	// A changed strip tool class must move the key.
	stripClass := filepath.Join(dir, "tools", "strip-debug", "StripDebug.class")
	if err := os.WriteFile(stripClass, []byte("fake strip class v2"), 0644); err != nil {
		t.Fatal(err)
	}
	if key := stripCacheTestKey(t, bc, merged); key == base {
		t.Fatal("key did not change with the strip tool class")
	}
}

func TestStripCacheRoundTripHitInstallsAndReplays(t *testing.T) {
	bc, dir, merged, _, _, _ := r8CacheTestTree(t)
	key := stripCacheTestKey(t, bc, merged)

	// Miss before anything is stored; the jar is untouched.
	if bc.tryStripCacheHit(key, merged) {
		t.Fatal("hit before store")
	}

	stripped := []byte("stripped jar bytes")
	lines := []string{"Dropped kotlin.Metadata from 3 classes: 100 -> 90 bytes"}
	if err := os.WriteFile(merged, stripped, 0644); err != nil {
		t.Fatal(err)
	}
	bc.storeStripCacheResult(key, merged, lines)

	// A fresh merged jar with the original bytes gets the
	// stripped bytes installed on a hit.
	if err := os.WriteFile(merged, []byte("fake merged jar bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if !bc.tryStripCacheHit(key, merged) {
		t.Fatal("miss after store")
	}
	got, err := os.ReadFile(merged)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(stripped) {
		t.Fatalf("installed jar = %q, want %q", got, stripped)
	}
	_ = dir
}

func TestStripCacheCorruptEntryIsMiss(t *testing.T) {
	bc, _, merged, _, _, _ := r8CacheTestTree(t)
	key := stripCacheTestKey(t, bc, merged)
	bc.storeStripCacheResult(key, merged, nil)
	bc.flushStripStores() // the store is deferred; land it before tampering

	jarPath, _ := stripCacheFilePaths(stripCacheDir(bc.fs), key)
	if err := os.WriteFile(jarPath, []byte("tampered"), 0644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(merged)
	if bc.tryStripCacheHit(key, merged) {
		t.Fatal("corrupt entry reported as hit")
	}
	after, _ := os.ReadFile(merged)
	if string(before) != string(after) {
		t.Fatal("corrupt entry modified the merged jar")
	}
}
