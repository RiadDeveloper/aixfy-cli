package commands

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"aixfy/pkg/services"
)

// Persistent per-jar class-list cache for dedupeClasspathJars.
//
// The compile-classpath dedupe lists every classpath jar's
// central directory (~106 jars on AdMob, ~0.4s of the
// pre-compile classpath step) and it runs on every build —
// twice when the IDE refresh overlaps, once for the editor
// list and once for javac. The cacheable unit is one jar's
// class list (the dedupe RESULT depends on jar order and set,
// so it is never cached): path+size+mtime -> class names, in
// <install>/cache/classpath-jars-cache.json next to the
// jar-scan cache, with a process-wide in-memory layer so the
// second dedupe in one build does not even re-parse the file.
// It is a separate file from jarscan-cache.json on purpose:
// that cache's entries carry class signatures the
// differing-class warnings rely on, and a classes-only entry
// written here would silently weaken them.
//
// Validation is the same documented hole as the fingerprint
// and jar-scan caches: a jar whose content changes while
// keeping size+mtime serves its old class list — which only
// ever changes which fully-duplicate jars the dedupe drops,
// the same consequence the jar-scan cache already accepts.
// Unreadable jars are never cached (the dedupe keeps them,
// exactly as the uncached listing did). Saves are atomic
// (unique tmp + rename) and best-effort; a corrupt file starts
// empty. The mutex makes concurrent dedupes (IDE refresh
// goroutine + compile) safe: listing itself runs parallel
// outside the lock, only the map and the save are serialized.

type classpathJarEntry struct {
	Size    int64    `json:"size"`
	Mtime   int64    `json:"mtime"`
	Classes []string `json:"classes"`
}

type classpathJarCache struct {
	mu      sync.Mutex
	path    string
	entries map[string]classpathJarEntry
	loaded  bool
	dirty   bool
}

// classpathJarCaches is the process-wide registry, one cache
// object per cache file (one install per process in practice;
// tests point at several).
var classpathJarCaches = struct {
	sync.Mutex
	byPath map[string]*classpathJarCache
}{byPath: make(map[string]*classpathJarCache)}

func classpathJarCacheFor(lib *services.LibService) *classpathJarCache {
	if lib == nil {
		return nil
	}
	dir := lib.SharedCacheDir()
	if !filepath.IsAbs(dir) {
		// No install home resolved (bare test fixtures): a
		// relative cache dir would write into the process cwd.
		return nil
	}
	path := filepath.Join(dir, "classpath-jars-cache.json")
	classpathJarCaches.Lock()
	defer classpathJarCaches.Unlock()
	c, ok := classpathJarCaches.byPath[path]
	if !ok {
		c = &classpathJarCache{path: path, entries: make(map[string]classpathJarEntry)}
		classpathJarCaches.byPath[path] = c
	}
	return c
}

// loadLocked reads the cache file once. Caller holds c.mu.
func (c *classpathJarCache) loadLocked() {
	if c.loaded {
		return
	}
	c.loaded = true
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return
	}
	var wire map[string]classpathJarEntry
	if json.Unmarshal(raw, &wire) != nil {
		return
	}
	for jarPath, e := range wire {
		c.entries[jarPath] = e
	}
}

// classesFor returns the class list of every jar in jarPaths,
// in input order: cache hits validated by size+mtime, misses
// listed in parallel (bounded workers) and stored. A jar that
// cannot be opened yields a nil list, as the serial listing
// did.
func (c *classpathJarCache) classesFor(jarPaths []string) [][]string {
	out := make([][]string, len(jarPaths))
	type miss struct {
		idx  int
		path string
		info os.FileInfo
	}
	var misses []miss
	if c != nil {
		c.mu.Lock()
		c.loadLocked()
		for i, path := range jarPaths {
			if e, ok := c.entries[path]; ok {
				if info, err := os.Stat(path); err == nil && info.Size() == e.Size && info.ModTime().UnixNano() == e.Mtime {
					out[i] = e.Classes
					continue
				}
			}
			misses = append(misses, miss{idx: i, path: path})
		}
		c.mu.Unlock()
	} else {
		for i, path := range jarPaths {
			misses = append(misses, miss{idx: i, path: path})
		}
	}
	if len(misses) == 0 {
		return out
	}
	workers := 8
	if workers > len(misses) {
		workers = len(misses)
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				m := &misses[j]
				out[m.idx] = listJarClassNames(m.path)
				if out[m.idx] != nil {
					if info, err := os.Stat(m.path); err == nil {
						m.info = info
					}
				}
			}
		}()
	}
	for j := range misses {
		jobs <- j
	}
	close(jobs)
	wg.Wait()
	if c == nil {
		return out
	}
	c.mu.Lock()
	for _, m := range misses {
		if out[m.idx] == nil || m.info == nil {
			continue
		}
		entry := classpathJarEntry{Size: m.info.Size(), Mtime: m.info.ModTime().UnixNano(), Classes: out[m.idx]}
		if old, ok := c.entries[m.path]; !ok || old.Size != entry.Size || old.Mtime != entry.Mtime {
			c.entries[m.path] = entry
			c.dirty = true
		}
	}
	if c.dirty {
		c.saveLocked()
	}
	c.mu.Unlock()
	return out
}

// maxClasspathJarCacheEntries bounds the file like the jar-scan
// cache: the install tree plus project deps stay under a few
// hundred entries.
const maxClasspathJarCacheEntries = 1000

// saveLocked writes the cache atomically. Caller holds c.mu,
// so two dedupes in one process never write at once; the tmp
// name is unique per process so two builds of different
// projects cannot tear each other's write either (last rename
// wins, the loser just re-lists next time).
func (c *classpathJarCache) saveLocked() {
	c.dirty = false
	paths := make([]string, 0, len(c.entries))
	for jarPath := range c.entries {
		if _, err := os.Stat(jarPath); err == nil {
			paths = append(paths, jarPath)
		}
	}
	sort.Strings(paths)
	if len(paths) > maxClasspathJarCacheEntries {
		paths = paths[:maxClasspathJarCacheEntries]
	}
	wire := make(map[string]classpathJarEntry, len(paths))
	for _, jarPath := range paths {
		wire[jarPath] = c.entries[jarPath]
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0755); err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.tmp-%d", c.path, os.Getpid())
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return
	}
	_ = os.Rename(tmp, c.path)
}

// listJarClassNames lists one jar's .class entry names in zip
// order; nil when the jar cannot be opened.
func listJarClassNames(path string) []string {
	r, err := zip.OpenReader(path)
	if err != nil {
		return nil
	}
	defer r.Close()
	classes := []string{}
	for _, f := range r.File {
		if !f.FileInfo().IsDir() && strings.HasSuffix(f.Name, ".class") {
			classes = append(classes, f.Name)
		}
	}
	return classes
}
