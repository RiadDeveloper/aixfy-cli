package jarsecurity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Persistent verify verdicts (2026-12-17 speed round).
//
// The in-process memo already stops repeat resolves in one
// process from re-hashing a tool jar, but every `aixfy build`
// is a new process: a Kotlin build re-hashed ~88 MB of jars
// (65 MB Kotlin engine + 21 MB d8.jar + processor/desugar)
// sequentially before compiling anything, an Xtend build
// ~50 MB, a Java build ~23 MB. On the phone that is storage
// reads + SHA-256 on the critical path of every single build,
// for jars that only ever change on upgrade.
//
// This cache persists the verdict to
// <installRoot>/cache/jar-verify-cache.json, keyed exactly
// like the in-process memo: jar identity is size + mtime (the
// fingerprint cache's rule), and the verdict is only replayed
// against the same manifest expectation (want + sigOK). The
// trust model does not change: the memo comment in VerifyJar
// already accepts that content replaced with preserved
// size+mtime is missed — tool jars are replaced by upgrade
// (new mtime, and usually new size and a new manifest want),
// never edited in place, and the verify-then-exec TOCTOU
// window existed before. A tampered jar with a bumped mtime
// or a different size re-hashes and fails exactly as before;
// a manifest change (new want) re-hashes too.
//
// The cache is best-effort: an unreadable, corrupt or
// unwritable cache file behaves exactly like no cache (hash
// and proceed), never like a verification failure. Only
// deterministic verdicts are stored, same as the memo.

const verifyDiskCacheFile = "jar-verify-cache.json"

// verifyDiskEntry is one persisted verdict.
type verifyDiskEntry struct {
	Size       int64             `json:"size"`
	MtimeNanos int64             `json:"mtime_nanos"`
	Want       string            `json:"want"`
	SigOK      bool              `json:"sig_ok"`
	Kind       verifyVerdictKind `json:"kind"`
	Got        string            `json:"got,omitempty"`
}

// verifyDiskCache is the per-install-root loaded cache.
type verifyDiskCache struct {
	entries map[string]verifyDiskEntry // manifest key -> entry
	dirty   bool
}

var (
	verifyDiskMu     sync.Mutex
	verifyDiskCaches = map[string]*verifyDiskCache{}
)

// verifyDiskCacheFor loads (once per process per root) the
// persisted verdicts for installRoot. A missing or corrupt
// file yields an empty cache.
func verifyDiskCacheFor(installRoot string) *verifyDiskCache {
	verifyDiskMu.Lock()
	defer verifyDiskMu.Unlock()
	if c, ok := verifyDiskCaches[installRoot]; ok {
		return c
	}
	c := &verifyDiskCache{entries: map[string]verifyDiskEntry{}}
	data, err := os.ReadFile(filepath.Join(installRoot, "cache", verifyDiskCacheFile))
	if err == nil {
		var entries map[string]verifyDiskEntry
		if json.Unmarshal(data, &entries) == nil && entries != nil {
			c.entries = entries
		}
	}
	verifyDiskCaches[installRoot] = c
	return c
}

// verifyDiskLookup returns the persisted verdict for one jar
// when the stored identity and manifest expectation match
// exactly.
func verifyDiskLookup(installRoot, key string, memoKey verifyMemoKey) (verifyVerdict, bool) {
	c := verifyDiskCacheFor(installRoot)
	verifyDiskMu.Lock()
	defer verifyDiskMu.Unlock()
	e, ok := c.entries[key]
	if !ok || e.Size != memoKey.size || e.MtimeNanos != memoKey.mtimeNanos ||
		e.Want != memoKey.want || e.SigOK != memoKey.sigOK {
		return verifyVerdict{}, false
	}
	return verifyVerdict{kind: e.Kind, got: e.Got}, true
}

// verifyDiskStore persists one verdict. Best-effort: any I/O
// failure leaves the in-process memo as the only cache.
func verifyDiskStore(installRoot, key string, memoKey verifyMemoKey, verdict verifyVerdict) {
	c := verifyDiskCacheFor(installRoot)
	verifyDiskMu.Lock()
	// Bound the file: a healthy install verifies ~190 jars;
	// far beyond that the file is stale junk from old installs
	// sharing the root, so start over rather than grow forever.
	if len(c.entries) > 1024 {
		c.entries = map[string]verifyDiskEntry{}
	}
	c.entries[key] = verifyDiskEntry{
		Size:       memoKey.size,
		MtimeNanos: memoKey.mtimeNanos,
		Want:       memoKey.want,
		SigOK:      memoKey.sigOK,
		Kind:       verdict.kind,
		Got:        verdict.got,
	}
	data, err := json.Marshal(c.entries)
	verifyDiskMu.Unlock()
	if err != nil {
		return
	}
	dir := filepath.Join(installRoot, "cache")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".jar-verify-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return
	}
	// Atomic replace: a concurrent build process reading the
	// cache sees the old file or the new one, never a torn
	// write. Two processes storing at once last-writer-wins —
	// the loser simply re-hashes next time.
	if err := os.Rename(tmpName, filepath.Join(dir, verifyDiskCacheFile)); err != nil {
		os.Remove(tmpName)
	}
}
