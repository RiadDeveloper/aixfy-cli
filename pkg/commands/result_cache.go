package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Cross-build result caches (2026-12-17 speed round).
//
// Two deterministic set-operations ran on every build over the
// whole runtime tree: the compile-classpath dedupe (~85 jars,
// class lists from a 4 MB JSON cache that had to be parsed
// first) and the R8/D8 library trio (82 runtime jars +
// android.jar, three passes over ~26,500 class names, class
// lists from a 6.7 MB gob cache). The per-jar class lists were
// cached, but the RESULT was recomputed every build and the
// multi-MB list caches still had to be parsed to recompute it.
//
// Both results are pure functions of the ordered input jar
// list. The cache key is therefore the ordered list of jar
// identities (path + size + mtime — the same identity rule
// every other cache here uses), hashed. A hit needs only one
// stat per input jar and a small JSON file; the big list
// caches are never parsed. Any input change (upgrade, new
// dependency, edited jar) changes the key and recomputes
// exactly as before. Best-effort throughout: a corrupt or
// unwritable file behaves like no cache.

// jarListIdentityKey hashes the ordered identities of paths.
// ok=false when any path cannot be stat'ed — then no result
// cache may be used or stored (the uncached path decides what
// an unreadable jar means, as before).
func jarListIdentityKey(paths []string) (string, bool) {
	h := sha256.New()
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return "", false
		}
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00", p, info.Size(), info.ModTime().UnixNano())
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// resultCache is a small persisted map from identity key to a
// string list result, one file per operation.
type resultCache struct {
	mu      sync.Mutex
	path    string
	entries map[string][]string
	loaded  bool
}

var resultCaches = struct {
	sync.Mutex
	byPath map[string]*resultCache
}{byPath: make(map[string]*resultCache)}

func resultCacheFor(dir, name string) *resultCache {
	if dir == "" || !filepath.IsAbs(dir) {
		return nil
	}
	path := filepath.Join(dir, name)
	resultCaches.Lock()
	defer resultCaches.Unlock()
	c, ok := resultCaches.byPath[path]
	if !ok {
		c = &resultCache{path: path, entries: make(map[string][]string)}
		resultCaches.byPath[path] = c
	}
	return c
}

func (c *resultCache) loadLocked() {
	if c.loaded {
		return
	}
	c.loaded = true
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return
	}
	var wire map[string][]string
	if json.Unmarshal(raw, &wire) == nil && wire != nil {
		c.entries = wire
	}
}

func (c *resultCache) get(key string) ([]string, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	v, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	return append([]string(nil), v...), true
}

// maxResultCacheEntries bounds each file: one entry per
// distinct classpath shape a machine builds (language x
// dependency set), realistically a handful.
const maxResultCacheEntries = 64

func (c *resultCache) put(key string, value []string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	if len(c.entries) >= maxResultCacheEntries {
		if _, exists := c.entries[key]; !exists {
			// Full of other shapes: start over rather than
			// evict arbitrarily — the current shape is the
			// one being built repeatedly.
			c.entries = make(map[string][]string)
		}
	}
	c.entries[key] = append([]string(nil), value...)
	raw, err := json.Marshal(c.entries)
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
