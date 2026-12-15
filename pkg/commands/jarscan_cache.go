package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/services"
)

// Persistent jar class-listing cache (S7).
//
// jarScan used to be in-memory only: every build re-listed every
// classpath jar's central directory. Measured on XtendTest, the
// whole 83-jar union (26,508 classes) costs ~0.30s of central
// directory reads per build in the sandbox — the "~1.5s" the old
// comment claimed is stale, from before hashing went lazy — so
// the cache persists across builds in the same shared cache dir
// as the fingerprint cache (S8): <install>/cache/
// jarscan-cache.json. The phone pays the same listing ~3-4x, so
// the saving there is ~1s per build.
//
// Validation is the same documented hole as the fingerprint
// cache: an entry is trusted when the file's size + mtime still
// match. A jar whose content changes with preserved size+mtime
// is missed — and a wrongly-cached listing only ever changes
// which duplicate classes the shrinker/D8 sees, which it still
// fails loudly on if they are real duplicates. Entries whose
// file is gone or changed are pruned on load. A corrupt or
// unreadable file starts empty and never fails the build; saves
// are atomic (tmp + rename) and best-effort.

// jarScanCacheFile is the persistent cache location. Empty when
// the file service cannot resolve one (tests, other commands).
func jarScanCacheFile(fs *services.FileService) string {
	if fs == nil {
		return ""
	}
	return filepath.Join(buildstate.SharedCacheDir(fs), "jarscan-cache.json")
}

// jarScanCacheEntry is one jar's listing on disk. Signatures are
// [crc32, uncompressed size] pairs aligned by index with
// Classes: classSig's fields are unexported, so they cannot
// ride encoding/json directly. The aligned-array form (instead
// of a name-keyed map) stores every class name once, not twice
// — the cache file was 2.6 MB of mostly duplicated names, and
// parsing it sat inside the first jarScan of every build (the
// "dex dedup scan" phase, 171-285ms sandbox on a no-shrinker
// build). An old-format file fails to parse into this shape and
// simply starts empty: one rescan, then the new format saves.
type jarScanCacheEntry struct {
	Size    int64       `json:"size"`
	Mtime   int64       `json:"mtime"`
	Classes []string    `json:"classes"`
	Sigs    [][2]uint64 `json:"sigs"`
}

// maxJarScanCacheEntries bounds the file: the install tree plus
// project deps realistically stay under a few hundred entries.
const maxJarScanCacheEntries = 1000

// loadJarScanCache reads the persistent cache, pruning entries
// whose file is gone or whose size+mtime no longer match. Any
// failure — missing file, corrupt JSON, unreadable dir — returns
// an empty cache: the build just re-scans.
func loadJarScanCache(fs *services.FileService) map[string]jarClassScan {
	path := jarScanCacheFile(fs)
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var wire map[string]jarScanCacheEntry
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil
	}
	out := make(map[string]jarClassScan, len(wire))
	for jarPath, e := range wire {
		info, err := os.Stat(jarPath)
		if err != nil || info.Size() != e.Size || info.ModTime().UnixNano() != e.Mtime {
			continue
		}
		if len(e.Sigs) != len(e.Classes) {
			continue
		}
		scan := jarClassScan{size: e.Size, mtime: e.Mtime, classes: e.Classes, sigs: make(map[string]classSig, len(e.Classes))}
		for i, name := range e.Classes {
			scan.sigs[name] = classSig{crc: uint32(e.Sigs[i][0]), size: e.Sigs[i][1]}
		}
		out[jarPath] = scan
	}
	return out
}

// saveJarScanCache writes the cache atomically (tmp + rename), so
// a crash mid-write never leaves a torn file behind. Entries for
// missing files are dropped first; beyond the cap the survivors
// are kept in sorted-path order, which is deterministic. Any
// failure is swallowed: a lost cache only costs a re-scan.
func saveJarScanCache(fs *services.FileService, cache map[string]jarClassScan) {
	path := jarScanCacheFile(fs)
	if path == "" || len(cache) == 0 {
		return
	}
	paths := make([]string, 0, len(cache))
	for jarPath := range cache {
		if _, err := os.Stat(jarPath); err == nil {
			paths = append(paths, jarPath)
		}
	}
	sort.Strings(paths)
	if len(paths) > maxJarScanCacheEntries {
		paths = paths[:maxJarScanCacheEntries]
	}
	wire := make(map[string]jarScanCacheEntry, len(paths))
	for _, jarPath := range paths {
		scan := cache[jarPath]
		e := jarScanCacheEntry{Size: scan.size, Mtime: scan.mtime, Classes: scan.classes, Sigs: make([][2]uint64, len(scan.classes))}
		for i, name := range scan.classes {
			sig := scan.sigs[name]
			e.Sigs[i] = [2]uint64{uint64(sig.crc), sig.size}
		}
		wire[jarPath] = e
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}
