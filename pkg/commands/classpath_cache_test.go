package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// Review round 2026-12-13, item 5: classpath/closure caches —
// persistent dedupe class lists, closure/provided memo routing,
// dedup trio memo, jarScan in-memory hit.

func writeClassesJar(t *testing.T, path string, classes ...string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for _, class := range classes {
		fw, err := w.Create(class)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// The dedupe class lists persist across calls (and processes):
// a jar replaced with same size+mtime still dedupes by its
// cached list, a changed mtime re-lists, and concurrent dedupes
// (IDE refresh goroutine + compile) are race-free.
func TestDedupeClasspathJarsPersistentCache(t *testing.T) {
	_, _, lib := overlapTestFS(t)
	dir := t.TempDir()
	jarA := filepath.Join(dir, "a.jar")
	jarB := filepath.Join(dir, "b.jar")
	writeClassesJar(t, jarA, "com/example/A.class", "com/example/B.class")
	writeClassesJar(t, jarB, "com/example/A.class")

	got := dedupeClasspathJars(lib, []string{jarA, jarB})
	if len(got) != 1 || got[0] != jarA {
		t.Fatalf("dedupe = %v, want [a.jar] (b fully covered)", got)
	}
	cacheFile := filepath.Join(lib.SharedCacheDir(), "classpath-jars-cache.json")
	if _, err := os.Stat(cacheFile); err != nil {
		t.Fatalf("classpath cache not written: %v", err)
	}

	// Concurrent dedupes over the shared cache object.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := dedupeClasspathJars(lib, []string{jarA, jarB}); len(got) != 1 {
				t.Errorf("concurrent dedupe = %v", got)
			}
		}()
	}
	wg.Wait()

	// Same size+mtime replacement: cached list still answers.
	info, err := os.Stat(jarB)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jarB, make([]byte, info.Size()), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(jarB, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if got := dedupeClasspathJars(lib, []string{jarA, jarB}); len(got) != 1 {
		t.Fatalf("dedupe after same-metadata replace = %v, want cache hit [a.jar]", got)
	}
	// Changed mtime: re-listed, the garbage jar has no classes
	// and is kept (unreadable jars are never dropped).
	later := info.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(jarB, later, later); err != nil {
		t.Fatal(err)
	}
	if got := dedupeClasspathJars(lib, []string{jarA, jarB}); len(got) != 2 {
		t.Fatalf("dedupe after mtime change = %v, want both jars", got)
	}
}

// The dedup trio runs once per input list: the second asker
// (D8 after R8) gets the same jars, trimmed files included,
// without re-running the trio; clearDepResolutionCaches drops
// the memo with the other dep-resolution caches.
func TestLibraryJarsTrioMemo(t *testing.T) {
	_, fs, lib := overlapTestFS(t)
	bc := NewBuildCommand(fs, services.NewLogger(), lib)
	dir := t.TempDir()
	jarA := filepath.Join(dir, "a.jar")
	jarB := filepath.Join(dir, "b.jar")
	androidJar := filepath.Join(dir, "android.jar")
	writeClassesJar(t, jarA, "com/example/A.class", "com/example/B.class")
	writeClassesJar(t, jarB, "com/example/B.class", "com/example/C.class")
	writeClassesJar(t, androidJar, "android/app/Activity.class")
	// Seed the provided-library cache the trio reads.
	bc.libraryJarsCache = []string{jarA, jarB}
	bc.libraryJarsCacheOK = true

	first, err := bc.libraryJarsTrio(nil, "R8", androidJar)
	if err != nil {
		t.Fatalf("trio: %v", err)
	}
	if len(first) != 2 {
		t.Fatalf("trio = %v, want a.jar + trimmed b.jar", first)
	}
	trimmed := first[1]
	if trimmed == jarB {
		t.Fatalf("partially-overlapping b.jar was not trimmed: %v", first)
	}
	trimmedInfo, err := os.Stat(trimmed)
	if err != nil {
		t.Fatal(err)
	}
	second, err := bc.libraryJarsTrio(nil, "D8", androidJar)
	if err != nil {
		t.Fatalf("trio second ask: %v", err)
	}
	if len(second) != 2 || second[0] != first[0] || second[1] != first[1] {
		t.Fatalf("second trio = %v, want %v", second, first)
	}
	if info, err := os.Stat(trimmed); err != nil || !info.ModTime().Equal(trimmedInfo.ModTime()) {
		t.Fatal("trimmed jar rewritten by the second trio ask")
	}
	// Mutating the returned slice must not corrupt the memo.
	second[0] = "mutated"
	third, _ := bc.libraryJarsTrio(nil, "D8", androidJar)
	if third[0] == "mutated" {
		t.Fatal("trio memo corrupted by caller mutation")
	}
	bc.clearDepResolutionCaches()
	if bc.libraryTrioMemo != nil || bc.providedMemo != nil || bc.mitProvidedMemo != nil || bc.extDepsMemo != nil {
		t.Fatal("clearDepResolutionCaches left a dep-resolution memo behind")
	}
}

// jarScan serves a validated entry from memory without
// re-statting: deleting the jar after the first scan still
// returns the listing in this build.
func TestJarScanFreshHitSkipsStat(t *testing.T) {
	_, fs, lib := overlapTestFS(t)
	bc := NewBuildCommand(fs, services.NewLogger(), lib)
	jar := filepath.Join(t.TempDir(), "x.jar")
	writeClassesJar(t, jar, "com/example/A.class")
	scan, err := bc.jarScan(jar)
	if err != nil || len(scan.classes) != 1 {
		t.Fatalf("jarScan = %+v, %v", scan, err)
	}
	if err := os.Remove(jar); err != nil {
		t.Fatal(err)
	}
	scan, err = bc.jarScan(jar)
	if err != nil || len(scan.classes) != 1 {
		t.Fatalf("jarScan after delete = %+v, %v — want in-memory hit", scan, err)
	}
}

// The provided/mitProvided memos resolve through the lib once
// and serve copies after (regression: the routing replace once
// rewrote the memo methods' own lib calls into self-recursion).
func TestProvidedDependenciesMemo(t *testing.T) {
	_, fs, lib := overlapTestFS(t)
	bc := NewBuildCommand(fs, services.NewLogger(), lib)
	cfg := &config.Config{Version: "1.0", MinSDK: 21}
	// The bare fixture has no runtime tree, so resolution may
	// error — the memo must serve the same answer (list or
	// error) on the second ask, never recurse or re-resolve
	// into a different verdict.
	first, firstErr := bc.providedDependencies(cfg)
	second, secondErr := bc.providedDependencies(cfg)
	if (firstErr == nil) != (secondErr == nil) || len(second) != len(first) {
		t.Fatalf("providedDependencies asks disagree: (%d, %v) vs (%d, %v)", len(first), firstErr, len(second), secondErr)
	}
	_, mitErr := bc.mitProvidedDependencies(cfg)
	_, mitErr2 := bc.mitProvidedDependencies(cfg)
	if (mitErr == nil) != (mitErr2 == nil) {
		t.Fatalf("mitProvidedDependencies asks disagree: %v vs %v", mitErr, mitErr2)
	}
}
