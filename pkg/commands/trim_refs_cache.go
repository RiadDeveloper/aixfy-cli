package commands

import (
	"bytes"
	"encoding/gob"
	"os"
	"path/filepath"
	"strconv"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/services"
)

// Per-entry caches for the R8 classpath trim scan.
//
// The whole-result trim cache (r8_classpath_trim.go) only hits
// when the merged jar is byte-identical, so every edit paid the
// full scan again: decompressing and constant-pool-walking
// every program class (XtendTest 291ms sandbox for 2,727
// classes, AdMob-scale ~0.5s) plus reading every reachable
// library class for the supertype fixpoint (35-79ms), although
// only the extension's own classes changed. Both extractions
// are per-class pure:
//
//   - a program class's referenced types depend only on its
//     bytes — cached under entry name + CRC32 + uncompressed
//     size from the zip central directory, so a hit needs no
//     decompression at all. The residual hole is the one the
//     fingerprint/jarscan caches already accept, narrowed: a
//     changed class with the same name, size AND CRC32 would
//     serve stale refs, and a wrongly-dropped jar then fails
//     loudly in R8 as a missing class, never silently.
//   - a library class's supertypes depend only on its jar's
//     bytes — cached under jar path + size + mtime + class
//     name (the jarscan validation shape).
//
// Storage is one gob file in the shared cache: gob decodes the
// few-thousand-entry maps several times faster than the JSON
// the other caches use, and this file is parsed on every R8
// edit build. The header carries the aixfy binary's hash, so a
// scan-logic change orphans the file instead of serving refs
// extracted by older logic. Any failure — missing, corrupt,
// unwritable — is a miss, never a build failure. Over the
// entry cap the file resets: the next build repopulates it
// with exactly the classes it scans.

const trimRefsCacheVersion = 1
const maxTrimRefsCacheEntries = 40000

type trimRefsCacheData struct {
	Version int
	BinSHA  string
	Refs    map[string][]string
	Supers  map[string][]string
}

type trimRefsCache struct {
	path  string
	data  trimRefsCacheData
	dirty bool
}

func trimRefsCacheFile(fs *services.FileService) string {
	if fs == nil {
		return ""
	}
	return filepath.Join(buildstate.SharedCacheDir(fs), "trim-refs-cache.gob")
}

// loadTrimRefsCache reads the cache for this binary. A nil
// return disables caching for the build (no file service, or
// the binary cannot be hashed — the scan then runs exactly as
// before, uncached).
func (bc *BuildCommand) loadTrimRefsCache() *trimRefsCache {
	path := trimRefsCacheFile(bc.fs)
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
	c := &trimRefsCache{path: path}
	c.data = trimRefsCacheData{
		Version: trimRefsCacheVersion,
		BinSHA:  binSHA,
		Refs:    make(map[string][]string),
		Supers:  make(map[string][]string),
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return c
	}
	var stored trimRefsCacheData
	if gob.NewDecoder(bytes.NewReader(raw)).Decode(&stored) != nil {
		return c
	}
	if stored.Version != trimRefsCacheVersion || stored.BinSHA != binSHA {
		return c
	}
	if stored.Refs != nil {
		c.data.Refs = stored.Refs
	}
	if stored.Supers != nil {
		c.data.Supers = stored.Supers
	}
	return c
}

// save writes the cache atomically when this build added
// entries. Best effort: a lost save costs the next build a
// rescan of the new classes only.
func (c *trimRefsCache) save() {
	if c == nil || !c.dirty {
		return
	}
	if len(c.data.Refs)+len(c.data.Supers) > maxTrimRefsCacheEntries {
		// Reset rather than prune selectively: the entries
		// this build just used are the ones worth keeping,
		// and the next build's scan repopulates exactly
		// those. Clearing here would lose them too, so the
		// file is dropped and the next build starts fresh.
		os.Remove(c.path)
		return
	}
	var buf bytes.Buffer
	if gob.NewEncoder(&buf).Encode(c.data) != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(c.path), 0755) != nil {
		return
	}
	_ = writeFileAtomic(c.path, buf.Bytes(), 0644)
}

// Keys are built by concatenation, not fmt.Sprintf: the trim
// scan builds one per program class and the fixpoint one per
// reachable library class on every R8 edit build (speed round
// 2026-12-16). The byte shape is unchanged, so existing cache
// files stay valid.
func trimRefsKey(entryName string, crc uint32, size uint64) string {
	return entryName + "\x00" + strconv.FormatUint(uint64(crc), 10) + "\x00" + strconv.FormatUint(size, 10)
}

func trimSupersKey(jarPath string, jarSize, jarMtime int64, class string) string {
	return trimSupersPrefix(jarPath, jarSize, jarMtime) + class
}

// trimSupersPrefix is the per-jar half of trimSupersKey, built
// once per jar by the fixpoint instead of once per class.
func trimSupersPrefix(jarPath string, jarSize, jarMtime int64) string {
	return jarPath + "\x00" + strconv.FormatInt(jarSize, 10) + "\x00" + strconv.FormatInt(jarMtime, 10) + "\x00"
}
