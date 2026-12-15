package commands

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/services"
)

// kotlin_ref_cache.go — per-jar cache for the Kotlin-reference
// scan (speed round 2026-12-16).
//
// mergedJarsRefKotlin answers "does any merged dependency class
// reference kotlin/*" by inflating and constant-pool-walking
// EVERY class of every dependency jar. When the answer is no
// (the common Java/Xtend project), nothing short-circuits: the
// XtendTest merge paid 304ms of its 340ms merge to this scan
// (guava alone is 2,018 classes), on every edit build, although
// the dependency jars did not change. The per-build memo (S14)
// only dedupes the three asks inside one build.
//
// The answer is a pure function of a jar's bytes, so cache it
// per jar in the shared cache, keyed by the jar's SHA-256
// (computed fresh each build — hashing a few MB of compressed
// jar is milliseconds, and a content key has no size+mtime
// residual hole: a changed jar is a different key, never a
// stale verdict that could ship an extension without its
// stdlib). The stored value is the first referencing class in
// the jar, or "" for none, so the gate's error message names
// exactly the class the uncached scan would name; jars are
// consulted in merge order and the earliest jar with a
// reference wins, exactly as the serial scan.
//
// Misses scan in parallel across jars (the serial scan's order
// semantics are preserved by picking the earliest result, not
// the fastest), and each class gets a "kotlin/" substring
// pre-filter before the constant-pool walk: a class whose bytes
// never contain the string cannot carry a CONSTANT_Class
// reference to kotlin/*, whose Utf8 entry would spell it out.
//
// Storage follows the trim-refs cache shape: one gob file,
// header version + binary hash (a scan-logic change orphans
// it), entry cap with reset, every failure a miss, never a
// build failure.

const kotlinRefCacheVersion = 1
const maxKotlinRefCacheEntries = 4096

type kotlinRefCacheData struct {
	Version int
	BinSHA  string
	// Refs maps jar SHA-256 -> first kotlin-referencing class
	// in that jar, "" when the jar references nothing.
	Refs map[string]string
}

type kotlinRefCache struct {
	path  string
	data  kotlinRefCacheData
	dirty bool
}

func kotlinRefCacheFile(fs *services.FileService) string {
	if fs == nil {
		return ""
	}
	return filepath.Join(buildstate.SharedCacheDir(fs), "kotlin-ref-cache.gob")
}

func (bc *BuildCommand) loadKotlinRefCache() *kotlinRefCache {
	path := kotlinRefCacheFile(bc.fs)
	if path == "" {
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	binSHA, err := bc.fileHashCache().Hash(self)
	if err != nil {
		return nil
	}
	c := &kotlinRefCache{path: path}
	c.data = kotlinRefCacheData{
		Version: kotlinRefCacheVersion,
		BinSHA:  binSHA,
		Refs:    make(map[string]string),
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return c
	}
	var stored kotlinRefCacheData
	if gob.NewDecoder(bytes.NewReader(raw)).Decode(&stored) != nil {
		return c
	}
	if stored.Version != kotlinRefCacheVersion || stored.BinSHA != binSHA {
		return c
	}
	if stored.Refs != nil {
		c.data.Refs = stored.Refs
	}
	return c
}

func (c *kotlinRefCache) save() {
	if c == nil || !c.dirty {
		return
	}
	if len(c.data.Refs) > maxKotlinRefCacheEntries {
		// Reset rather than prune: the next build repopulates
		// exactly the jars it scans.
		c.data.Refs = make(map[string]string)
	}
	var buf bytes.Buffer
	if gob.NewEncoder(&buf).Encode(c.data) != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(c.path), 0755) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.path), ".kotlin-ref-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if tmp.Close() != nil {
		_ = os.Remove(tmpName)
		return
	}
	_ = os.Chmod(tmpName, 0644)
	if os.Rename(tmpName, c.path) != nil {
		_ = os.Remove(tmpName)
	}
}

// jarSHA256 hashes a jar's bytes fresh (no size+mtime shortcut:
// the hash IS the cache key, and it must describe the bytes the
// scan would read).
func jarSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// scanJarForKotlinRef is the per-jar half of mergedJarsRefKotlin:
// the first class in the jar referencing kotlin/*, or "". A jar
// that cannot be opened yields "" — the merge loop fails loudly
// on it moments later, so this never hides a corrupt jar (the
// uncached scan's exact semantics).
func scanJarForKotlinRef(jarPath string) string {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return ""
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !strings.HasSuffix(f.Name, ".class") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			continue
		}
		// Pre-filter: a CONSTANT_Class reference to kotlin/*
		// carries the literal "kotlin/" in its Utf8 entry.
		if !bytes.Contains(data, []byte("kotlin/")) {
			continue
		}
		if classRefsKotlin(data) {
			return f.Name
		}
	}
	return ""
}

// mergedJarsRefKotlinCached is mergedJarsRefKotlin with the
// per-jar content cache and parallel miss scans. Order
// semantics are the serial scan's: the earliest jar (in
// jarPaths order) with a reference wins, naming its first
// referencing class.
func (bc *BuildCommand) mergedJarsRefKotlinCached(jarPaths []string) (string, string, bool) {
	cache := bc.loadKotlinRefCache()
	type result struct {
		refClass string
	}
	results := make([]result, len(jarPaths))
	type miss struct {
		idx int
		sha string
	}
	var misses []miss
	for i, jarPath := range jarPaths {
		sha, err := jarSHA256(jarPath)
		if err != nil {
			// Unreadable jar: the uncached scan skips it (the
			// merge fails loudly on it later).
			continue
		}
		if cache != nil {
			if ref, ok := cache.data.Refs[sha]; ok {
				results[i].refClass = ref
				continue
			}
		}
		misses = append(misses, miss{idx: i, sha: sha})
	}
	if len(misses) > 0 {
		workers := runtime.NumCPU() * 2
		if workers > 8 {
			workers = 8
		}
		if workers < 1 {
			workers = 1
		}
		sem := make(chan struct{}, workers)
		var wg sync.WaitGroup
		for _, m := range misses {
			wg.Add(1)
			go func(m miss) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				results[m.idx].refClass = scanJarForKotlinRef(jarPaths[m.idx])
			}(m)
		}
		wg.Wait()
		if cache != nil {
			for _, m := range misses {
				cache.data.Refs[m.sha] = results[m.idx].refClass
				cache.dirty = true
			}
			cache.save()
		}
	}
	for i, r := range results {
		if r.refClass != "" {
			return r.refClass, jarPaths[i], true
		}
	}
	return "", "", false
}
