package analyzer

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/services"
)

// Persistent per-jar cache for the dependency OptionList scan.
//
// scanDepJars used to open every classpath jar and ReadAll +
// parse the header of every class in it, serially, on every
// build where the scan is gated on (~1.2s on a dependency-heavy
// project). The cacheable unit is one jar's parsed class
// headers (name, enum/interface flags, direct interfaces —
// exactly classInfo): the OptionList resolution walks interface
// hierarchies ACROSS jars, so a per-jar verdict cannot be
// cached, but the headers it walks can. Entries live in
// <install>/cache/analyzer-depscan-cache.json, validated by
// path+size+mtime — the same documented hole as the
// fingerprint/jar-scan caches (a same-size, same-mtime content
// swap serves stale headers; the consequence is bounded to
// which dep enums the analyzer accepts, and the annotation
// processor still checks the real classes at compile time).
// Misses scan in parallel; the merge into the class set stays
// in jar order, first jar wins, exactly as the serial scan.
// Unreadable jars are never cached. Saves are atomic (unique
// tmp + rename) and best-effort; a corrupt file starts empty.

type depJarClassEntry struct {
	Name        string   `json:"n"`
	IsEnum      bool     `json:"e,omitempty"`
	IsInterface bool     `json:"i,omitempty"`
	Ifaces      []string `json:"f,omitempty"`
}

type depJarEntry struct {
	Size    int64              `json:"size"`
	Mtime   int64              `json:"mtime"`
	Classes []depJarClassEntry `json:"classes"`
}

type depJarCache struct {
	path    string
	entries map[string]depJarEntry
	dirty   bool
}

func loadDepJarCache(fs *services.FileService) *depJarCache {
	if fs == nil {
		return nil
	}
	dir := buildstate.SharedCacheDir(fs)
	if !filepath.IsAbs(dir) {
		// No install home resolved (unit tests with a bare
		// FileService): a relative cache dir would write into
		// the process cwd. Scan uncached instead.
		return nil
	}
	c := &depJarCache{
		path:    filepath.Join(dir, "analyzer-depscan-cache.json"),
		entries: make(map[string]depJarEntry),
	}
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return c
	}
	var wire map[string]depJarEntry
	if json.Unmarshal(raw, &wire) == nil {
		c.entries = wire
	}
	return c
}

const maxDepJarCacheEntries = 500

func (c *depJarCache) save() {
	if c == nil || !c.dirty {
		return
	}
	c.dirty = false
	paths := make([]string, 0, len(c.entries))
	for jarPath := range c.entries {
		if _, err := os.Stat(jarPath); err == nil {
			paths = append(paths, jarPath)
		}
	}
	sort.Strings(paths)
	if len(paths) > maxDepJarCacheEntries {
		paths = paths[:maxDepJarCacheEntries]
	}
	wire := make(map[string]depJarEntry, len(paths))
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

// scanOneDepJar parses the header of every .class file in one
// jar, in zip order. ok=false when the jar cannot be opened
// (never cached; the serial scan skipped it the same way).
func scanOneDepJar(jarPath string) (classes []classInfo, ok bool) {
	r, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, false
	}
	defer r.Close()
	for _, f := range r.File {
		if !strings.HasSuffix(f.Name, ".class") {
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
		if ci, parsed := parseClassInfo(data); parsed {
			classes = append(classes, ci)
		}
	}
	return classes, true
}

// scanDepJarsCached is scanDepJars through the persistent
// cache: hits validated by size+mtime, misses scanned in
// parallel and stored, merged in jar order (first jar's copy
// of a class wins, like a classpath).
func scanDepJarsCached(fs *services.FileService, jars []string) *jarClassSet {
	cache := loadDepJarCache(fs)
	perJar := make([][]classInfo, len(jars))
	type miss struct {
		idx  int
		path string
		info os.FileInfo
		ok   bool
	}
	var misses []miss
	for i, jarPath := range jars {
		if cache != nil {
			if e, hit := cache.entries[jarPath]; hit {
				if info, err := os.Stat(jarPath); err == nil && info.Size() == e.Size && info.ModTime().UnixNano() == e.Mtime {
					classes := make([]classInfo, len(e.Classes))
					for j, ce := range e.Classes {
						classes[j] = classInfo{name: ce.Name, isEnum: ce.IsEnum, isInterface: ce.IsInterface, ifaces: ce.Ifaces}
					}
					perJar[i] = classes
					continue
				}
			}
		}
		misses = append(misses, miss{idx: i, path: jarPath})
	}
	if len(misses) > 0 {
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
					perJar[m.idx], m.ok = scanOneDepJar(m.path)
					if m.ok {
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
		if cache != nil {
			for _, m := range misses {
				if !m.ok || m.info == nil {
					continue
				}
				entry := depJarEntry{Size: m.info.Size(), Mtime: m.info.ModTime().UnixNano()}
				for _, ci := range perJar[m.idx] {
					entry.Classes = append(entry.Classes, depJarClassEntry{Name: ci.name, IsEnum: ci.isEnum, IsInterface: ci.isInterface, Ifaces: ci.ifaces})
				}
				if old, hit := cache.entries[m.path]; !hit || old.Size != entry.Size || old.Mtime != entry.Mtime {
					cache.entries[m.path] = entry
					cache.dirty = true
				}
			}
			cache.save()
		}
	}
	set := &jarClassSet{byName: make(map[string]classInfo)}
	for _, classes := range perJar {
		for _, ci := range classes {
			if _, exists := set.byName[ci.name]; !exists {
				set.byName[ci.name] = ci
			}
		}
	}
	return set
}
