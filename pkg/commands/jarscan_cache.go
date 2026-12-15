package commands

import (
	"bytes"
	"encoding/gob"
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
// jarscan-cache.gob. The phone pays the same listing ~3-4x, so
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
	return filepath.Join(buildstate.SharedCacheDir(fs), "jarscan-cache.gob")
}

// jarScanCacheFileJSON is the pre-gob cache location, read once
// as a migration fallback (speed round 2026-12-16: the JSON
// form had grown to ~3 MB and its parse sat inside the first
// jarScan of every build). The next save writes gob and removes
// the JSON file.
func jarScanCacheFileJSON(fs *services.FileService) string {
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
	var wire map[string]jarScanCacheEntry
	if raw, err := os.ReadFile(path); err == nil {
		if gob.NewDecoder(bytes.NewReader(raw)).Decode(&wire) != nil {
			return nil
		}
	} else if jsonPath := jarScanCacheFileJSON(fs); jsonPath != "" {
		raw, err := os.ReadFile(jsonPath)
		if err != nil || json.Unmarshal(raw, &wire) != nil {
			return nil
		}
	} else {
		return nil
	}
	// No stat-prune here: loaded entries are not fresh, so
	// jarScan validates size+mtime at first use anyway —
	// statting every cached jar on load (up to the 1000-entry
	// cap) was pure overhead in the dedup phase. Stale entries
	// for deleted jars are dropped on save.
	out := make(map[string]jarClassScan, len(wire))
	for jarPath, e := range wire {
		if len(e.Sigs) != len(e.Classes) {
			continue
		}
		scan := jarClassScan{size: e.Size, mtime: e.Mtime, classes: e.Classes, sigList: make([]classSig, len(e.Classes))}
		for i := range e.Classes {
			scan.sigList[i] = classSig{crc: uint32(e.Sigs[i][0]), size: e.Sigs[i][1]}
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
		for i := range scan.classes {
			if i < len(scan.sigList) {
				sig := scan.sigList[i]
				e.Sigs[i] = [2]uint64{uint64(sig.crc), sig.size}
			}
		}
		wire[jarPath] = e
	}
	var buf bytes.Buffer
	if gob.NewEncoder(&buf).Encode(wire) != nil {
		return
	}
	raw := buf.Bytes()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return
	}
	if os.Rename(tmp, path) == nil {
		// Gob supersedes the pre-gob JSON cache.
		if jsonPath := jarScanCacheFileJSON(fs); jsonPath != "" {
			_ = os.Remove(jsonPath)
		}
	}
}
