package buildstate

import (
	"os"
	"path/filepath"
	"testing"
)

// TestFileHashCacheNilFS: without a file service the cache is empty
// and every lookup hashes the file directly.
func TestFileHashCacheNilFS(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tool.jar")
	if err := os.WriteFile(path, []byte("fake jar bytes"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	wantSize, wantSHA, err := HashFile(path)
	if err != nil {
		t.Fatalf("HashFile: %v", err)
	}
	got, err := LoadFileHashCache(nil).Hash(path)
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if got != wantSHA {
		t.Fatalf("Hash = %s, want %s (size %d)", got, wantSHA, wantSize)
	}
	if _, err := LoadFileHashCache(nil).Hash(filepath.Join(dir, "missing.jar")); err == nil {
		t.Fatalf("Hash of a missing file should error")
	}
}

// TestFileHashCacheHitAndInvalidation: a hash saved by the
// fingerprint cache is reused on a later load, and a changed file
// (size+mtime) re-hashes instead of serving the stale value.
func TestFileHashCacheHitAndInvalidation(t *testing.T) {
	fs, _ := fingerprintTestFS(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "tool.jar")
	if err := os.WriteFile(path, []byte("version one"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	// Populate + persist the fingerprint cache the way
	// ComputeFingerprint does, so the lookup below is file-backed.
	fc := loadFingerprintCache(fs)
	if _, _, err := fc.hashFile(path); err != nil {
		t.Fatalf("hashFile: %v", err)
	}
	fc.save()

	cached := LoadFileHashCache(fs)
	first, err := cached.Hash(path)
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	// Second lookup on a fresh loader must agree (file-backed hit).
	second, err := LoadFileHashCache(fs).Hash(path)
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if first != second {
		t.Fatalf("file-backed Hash changed between loads: %s vs %s", first, second)
	}
	// Change the file: the cached hash must not survive.
	if err := os.WriteFile(path, []byte("version two, longer"), 0644); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	_, wantSHA, err := HashFile(path)
	if err != nil {
		t.Fatalf("HashFile: %v", err)
	}
	third, err := LoadFileHashCache(fs).Hash(path)
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if third != wantSHA {
		t.Fatalf("changed file served stale hash %s, want %s", third, wantSHA)
	}
}

// TestFileHashCacheCorruptFile: a corrupt fingerprint-cache.json
// must not fail a lookup — it hashes directly instead.
func TestFileHashCacheCorruptFile(t *testing.T) {
	fs, _ := fingerprintTestFS(t)
	cacheFile := filepath.Join(SharedCacheDir(fs), "fingerprint-cache.json")
	if err := os.MkdirAll(filepath.Dir(cacheFile), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(cacheFile, []byte("{not json"), 0644); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}
	path := filepath.Join(t.TempDir(), "tool.jar")
	if err := os.WriteFile(path, []byte("bytes"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, wantSHA, err := HashFile(path)
	if err != nil {
		t.Fatalf("HashFile: %v", err)
	}
	got, err := LoadFileHashCache(fs).Hash(path)
	if err != nil {
		t.Fatalf("Hash with a corrupt cache file should hash directly, got error: %v", err)
	}
	if got != wantSHA {
		t.Fatalf("Hash = %s, want %s", got, wantSHA)
	}
}
