package jarsecurity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clearVerifyCachesForTest drops the in-process memo and the
// loaded disk-cache state, simulating a fresh process: the
// persisted file on disk is all that survives.
func clearVerifyCachesForTest() {
	verifyMemoMu.Lock()
	verifyMemo = map[verifyMemoKey]verifyVerdict{}
	verifyMemoMu.Unlock()
	verifyDiskMu.Lock()
	verifyDiskCaches = map[string]*verifyDiskCache{}
	verifyDiskMu.Unlock()
}

// A verdict persisted by one process is replayed by the next
// without re-hashing — the whole point: a Kotlin build used
// to re-hash ~88 MB of tool jars in every new process.
func TestVerifyJarDiskCacheAcrossProcesses(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", true)
	jarPath := filepath.Join(root, "tools", "aixfy-processor.jar")

	if err := VerifyJar(root, jarPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "cache", verifyDiskCacheFile)); err != nil {
		t.Fatalf("verdict was not persisted: %v", err)
	}

	clearVerifyCachesForTest()
	before := jarHashCount.Load()
	if err := VerifyJar(root, jarPath); err != nil {
		t.Fatalf("disk-cached verify: %v", err)
	}
	if got := jarHashCount.Load() - before; got != 0 {
		t.Errorf("fresh process re-hashed %d times, want 0 (persisted verdict)", got)
	}

	// Tamper with a bumped mtime: identity changed, so the
	// persisted success must not replay — re-hash and fail.
	if err := os.WriteFile(jarPath, []byte("processor-BYTES"), 0644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Now().Add(time.Hour)
	if err := os.Chtimes(jarPath, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	clearVerifyCachesForTest()
	before = jarHashCount.Load()
	err := VerifyJar(root, jarPath)
	if err == nil || !strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered verify error = %v, want a hash error", err)
	}
	if got := jarHashCount.Load() - before; got != 1 {
		t.Errorf("tampered jar hashed %d times, want 1", got)
	}

	// The failure verdict persists too, keyed to the tampered
	// identity.
	clearVerifyCachesForTest()
	before = jarHashCount.Load()
	if err := VerifyJar(root, jarPath); err == nil {
		t.Fatal("persisted failure verdict was not replayed")
	}
	if got := jarHashCount.Load() - before; got != 0 {
		t.Errorf("persisted failure re-hashed %d times, want 0", got)
	}
}

// A corrupt cache file is ignored, never a verification
// failure: hash and proceed exactly as with no cache.
func TestVerifyJarDiskCacheCorruptIgnored(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", true)
	jarPath := filepath.Join(root, "tools", "aixfy-processor.jar")
	cacheDir := filepath.Join(root, "cache")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, verifyDiskCacheFile), []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}
	clearVerifyCachesForTest()
	if err := VerifyJar(root, jarPath); err != nil {
		t.Fatalf("corrupt verify cache broke verification: %v", err)
	}
}
