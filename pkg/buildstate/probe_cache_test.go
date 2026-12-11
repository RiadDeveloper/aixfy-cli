package buildstate

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestCachedProbeHitAndInvalidation (T6): a successful probe is
// stored in the shared fingerprint cache and served without
// re-running while the probed exe keeps its size+mtime; changing
// the exe re-probes instead of serving the stale output.
func TestCachedProbeHitAndInvalidation(t *testing.T) {
	fs, _ := fingerprintTestFS(t)
	dir := t.TempDir()
	exe := filepath.Join(dir, "java")
	if err := os.WriteFile(exe, []byte("fake java v1"), 0755); err != nil {
		t.Fatal(err)
	}
	runs := 0
	probe := func() (string, bool) {
		runs++
		return "openjdk version \"17.0.21\"", true
	}
	v, ok := CachedProbe(fs, "java-version:"+exe, exe, probe)
	if !ok || v != "openjdk version \"17.0.21\"" || runs != 1 {
		t.Fatalf("first CachedProbe = %q, %v, runs %d", v, ok, runs)
	}
	v, ok = CachedProbe(fs, "java-version:"+exe, exe, probe)
	if !ok || v != "openjdk version \"17.0.21\"" || runs != 1 {
		t.Fatalf("second CachedProbe = %q, %v, runs %d — want a cache hit with no re-probe", v, ok, runs)
	}
	// A different key for the same exe is a different probe.
	if _, ok := CachedProbe(fs, "tool-version:"+exe, exe, probe); !ok || runs != 2 {
		t.Fatalf("different key: runs %d, want 2", runs)
	}
	// Change the exe (size and mtime): the cached output must not
	// survive.
	if err := os.WriteFile(exe, []byte("fake java v2, longer"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(exe, time.Now(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, ok := CachedProbe(fs, "java-version:"+exe, exe, probe); !ok || runs != 3 {
		t.Fatalf("changed exe: runs %d, want 3 (re-probe)", runs)
	}
}

// TestCachedProbeFailureNotCached (T6): a failed probe stores
// nothing, so the next build retries exactly like the uncached
// path.
func TestCachedProbeFailureNotCached(t *testing.T) {
	fs, _ := fingerprintTestFS(t)
	dir := t.TempDir()
	exe := filepath.Join(dir, "cmake")
	if err := os.WriteFile(exe, []byte("fake cmake"), 0755); err != nil {
		t.Fatal(err)
	}
	runs := 0
	probe := func() (string, bool) {
		runs++
		return "", false
	}
	for i := 0; i < 2; i++ {
		if v, ok := CachedProbe(fs, "tool-version:"+exe, exe, probe); ok || v != "" {
			t.Fatalf("CachedProbe failure = %q, %v", v, ok)
		}
	}
	if runs != 2 {
		t.Fatalf("failed probe ran %d times, want 2 (never cached)", runs)
	}
	// Nil fs: the probe always runs.
	if _, ok := CachedProbe(nil, "k", exe, probe); ok || runs != 3 {
		t.Fatalf("nil fs: runs %d, want 3", runs)
	}
}

// TestFingerprintMemoSeedJavaVersion (T6): a disk-cached probe
// output seeded into the memo is served by JavaVersion with no
// spawn, and a real probe already in the memo wins over a seed.
func TestFingerprintMemoSeedJavaVersion(t *testing.T) {
	m := &FingerprintMemo{}
	m.SeedJavaVersion("/no/such/java", "openjdk version \"17.0.21\"")
	out, ok := m.JavaVersion("/no/such/java")
	if !ok || out != "openjdk version \"17.0.21\"" {
		t.Fatalf("JavaVersion after seed = %q, %v", out, ok)
	}
	m.SeedJavaVersion("/no/such/java", "openjdk version \"21\"")
	out, _ = m.JavaVersion("/no/such/java")
	if out != "openjdk version \"17.0.21\"" {
		t.Fatalf("second seed overwrote the memo: %q", out)
	}
}

// TestFingerprintCacheSaveSkipsWhenClean (T7 audit): save() with
// no new or changed entries must not rewrite the ~1 MB cache
// file — ComputeFingerprint runs twice per build, skip path
// included. A stored probe makes it dirty and the next save
// writes.
func TestFingerprintCacheSaveSkipsWhenClean(t *testing.T) {
	fs, _ := fingerprintTestFS(t)
	dir := t.TempDir()
	exe := filepath.Join(dir, "java")
	if err := os.WriteFile(exe, []byte("fake java"), 0755); err != nil {
		t.Fatal(err)
	}
	fc := loadFingerprintCache(fs)
	fc.storeProbe("java-version:"+exe, exe, "openjdk version \"17\"")
	fc.save()
	st1, err := os.Stat(fc.path)
	if err != nil {
		t.Fatalf("cache file not written after a dirty save: %v", err)
	}
	// Reload and save clean: the file must be untouched.
	fc2 := loadFingerprintCache(fs)
	if fc2.dirty {
		t.Fatal("freshly loaded cache must be clean")
	}
	fc2.save()
	st2, err := os.Stat(fc.path)
	if err != nil {
		t.Fatal(err)
	}
	if !st1.ModTime().Equal(st2.ModTime()) || st1.Size() != st2.Size() {
		t.Fatal("clean save rewrote the cache file")
	}
	// Re-storing the identical probe stays clean.
	fc2.storeProbe("java-version:"+exe, exe, "openjdk version \"17\"")
	if fc2.dirty {
		t.Fatal("storing an identical probe entry must not dirty the cache")
	}
}
