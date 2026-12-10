package buildstate

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Item 12 (2026-12-10 speed round): the fingerprint hashes files
// in parallel (hashFilesParallel), so these tests pin the contract
// the parallel code must keep: results in input order, per-index
// errors, and a byte-identical fingerprint.

func writeParallelFixtureFiles(t *testing.T, dir string, n int) []string {
	t.Helper()
	paths := make([]string, n)
	for i := 0; i < n; i++ {
		// Distinct sizes as well as contents: the cache keys on
		// size+mtime, so same-size files would hide a mix-up.
		p := filepath.Join(dir, fmt.Sprintf("file-%02d.txt", i))
		if err := os.WriteFile(p, []byte(strings.Repeat(fmt.Sprintf("content-%d-", i), i+1)), 0644); err != nil {
			t.Fatalf("write fixture %d: %v", i, err)
		}
		paths[i] = p
	}
	return paths
}

func sequentialShas(t *testing.T, paths []string) []string {
	t.Helper()
	shas := make([]string, len(paths))
	for i, p := range paths {
		_, sha, err := HashFile(p)
		if err != nil {
			t.Fatalf("HashFile(%s): %v", p, err)
		}
		shas[i] = sha
	}
	return shas
}

// The parallel run must return one result per path, in INPUT
// order, each the same sha the sequential hash produces — the
// fingerprint lines are written from these results, so any
// reordering would change the fingerprint.
func TestHashFilesParallelPreservesInputOrder(t *testing.T) {
	dir := t.TempDir()
	paths := writeParallelFixtureFiles(t, dir, 24)
	want := sequentialShas(t, paths)

	results := hashFilesParallel(paths, func(path string) (string, error) {
		_, sha, err := HashFile(path)
		return sha, err
	})
	if len(results) != len(paths) {
		t.Fatalf("got %d results, want %d", len(results), len(paths))
	}
	for i := range paths {
		if results[i].err != nil {
			t.Errorf("results[%d] (%s): unexpected error %v", i, paths[i], results[i].err)
		}
		if results[i].sha != want[i] {
			t.Errorf("results[%d]: sha %s, want %s (input order broken)", i, results[i].sha, want[i])
		}
	}
}

func TestHashFilesParallelEmptyAndSingle(t *testing.T) {
	if got := hashFilesParallel(nil, func(string) (string, error) { return "", nil }); len(got) != 0 {
		t.Errorf("empty input: got %d results, want 0", len(got))
	}
	dir := t.TempDir()
	paths := writeParallelFixtureFiles(t, dir, 1)
	want := sequentialShas(t, paths)
	results := hashFilesParallel(paths, func(path string) (string, error) {
		_, sha, err := HashFile(path)
		return sha, err
	})
	if len(results) != 1 || results[0].sha != want[0] || results[0].err != nil {
		t.Errorf("single file: got %+v, want sha %s", results, want[0])
	}
}

// Errors stay attached to their own index: the callers report the
// first error in walk order, so a later file's failure must not
// masquerade as an earlier file's, and good files around a bad
// one still hash.
func TestHashFilesParallelReportsPerIndexErrors(t *testing.T) {
	dir := t.TempDir()
	paths := writeParallelFixtureFiles(t, dir, 8)
	want := sequentialShas(t, paths)
	bad := map[int]bool{2: true, 5: true}
	boom := errors.New("boom")
	results := hashFilesParallel(paths, func(path string) (string, error) {
		for i, p := range paths {
			if p == path && bad[i] {
				return "", boom
			}
		}
		_, sha, err := HashFile(path)
		return sha, err
	})
	for i := range paths {
		if bad[i] {
			if !errors.Is(results[i].err, boom) {
				t.Errorf("results[%d]: err %v, want boom", i, results[i].err)
			}
			continue
		}
		if results[i].err != nil {
			t.Errorf("results[%d]: unexpected error %v", i, results[i].err)
		}
		if results[i].sha != want[i] {
			t.Errorf("results[%d]: sha %s, want %s", i, results[i].sha, want[i])
		}
	}
}

// The fingerprint cache is shared by the parallel workers: several
// goroutines hashing overlapping paths at once must all see the
// same sha, with no data race (run the package with -race). The
// same path listed twice must hash to the same entry, not corrupt
// the map.
func TestFingerprintCacheConcurrentHashFile(t *testing.T) {
	dir := t.TempDir()
	paths := writeParallelFixtureFiles(t, dir, 20)
	want := sequentialShas(t, paths)
	fc := &fingerprintCache{files: map[string]cacheEntry{}}

	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i, p := range paths {
				_, sha, err := fc.hashFile(p)
				if err != nil {
					t.Errorf("hashFile(%s): %v", p, err)
					return
				}
				if sha != want[i] {
					t.Errorf("hashFile(%s): sha %s, want %s", p, sha, want[i])
					return
				}
			}
		}()
	}
	wg.Wait()

	// The cache now holds one entry per path, each the right sha.
	if len(fc.files) != len(paths) {
		t.Errorf("cache holds %d entries, want %d", len(fc.files), len(paths))
	}
	for i, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			t.Fatalf("Abs(%s): %v", p, err)
		}
		if e, ok := fc.files[abs]; !ok || e.SHA != want[i] {
			t.Errorf("cache[%s] = %+v, want sha %s", abs, e, want[i])
		}
	}
}

// BenchmarkHashFilesParallelVsSequential measures the item-12 win
// on a file set shaped like the fingerprint's real work (hundreds
// of jars, ~200 MB): SHA-256 is CPU-bound, so the parallel run
// tracks the core count — on this 1.5-CPU sandbox the gain is
// modest, on the phone's 8 cores it is most of the hash time.
func BenchmarkHashFilesParallelVsSequential(b *testing.B) {
	dir := b.TempDir()
	const files, size = 200, 1 << 20
	paths := make([]string, files)
	blob := bytes.Repeat([]byte("x"), size)
	for i := range paths {
		paths[i] = filepath.Join(dir, fmt.Sprintf("jar-%03d.jar", i))
		if err := os.WriteFile(paths[i], blob, 0644); err != nil {
			b.Fatalf("write fixture: %v", err)
		}
	}
	hash := func(path string) (string, error) {
		_, sha, err := HashFile(path)
		return sha, err
	}
	b.Run("sequential", func(b *testing.B) {
		for n := 0; n < b.N; n++ {
			for _, p := range paths {
				if _, err := hash(p); err != nil {
					b.Fatalf("hash: %v", err)
				}
			}
		}
	})
	b.Run("parallel", func(b *testing.B) {
		for n := 0; n < b.N; n++ {
			hashFilesParallel(paths, hash)
		}
	})
}

// hashDirCached must write exactly the lines the old sequential
// code wrote: sorted paths, "file:<rel>:<sha>", one per file. This
// pins the fingerprint byte-identical across the parallel change.
func TestHashDirCachedMatchesSequential(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	var paths []string
	for _, p := range []string{
		filepath.Join(dir, "a.txt"),
		filepath.Join(dir, "b.txt"),
		filepath.Join(sub, "c.txt"),
	} {
		if err := os.WriteFile(p, []byte("content of "+p), 0644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var buf bytes.Buffer
	fc := &fingerprintCache{files: map[string]cacheEntry{}}
	if err := hashDirCached(&buf, dir, fc); err != nil {
		t.Fatalf("hashDirCached: %v", err)
	}
	var want strings.Builder
	for _, p := range paths {
		_, sha, err := HashFile(p)
		if err != nil {
			t.Fatalf("HashFile(%s): %v", p, err)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			t.Fatalf("Rel: %v", err)
		}
		fmt.Fprintf(&want, "file:%s:%s\n", filepath.ToSlash(rel), sha)
	}
	if buf.String() != want.String() {
		t.Errorf("hashDirCached output differs from sequential:\n got:\n%s\nwant:\n%s", buf.String(), want.String())
	}
}
