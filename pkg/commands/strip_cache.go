package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/services"
)

// strip_cache.go — the Kotlin-metadata strip output cache (T3).
//
// stripKotlinMetadata (strip_debug.go) runs the ASM strip tool in
// a cold JVM over the merged jar before either shrinker: a JVM
// spawn plus a rewrite of every Kotlin class, ~500-800ms sandbox
// on KtBasic, on every Kotlin shrinker build. The strip is a pure
// function of its inputs — the merged jar bytes, the ref-only
// jars (they decide whether kotlin-reflect keeps the metadata),
// the ASM jar + StripDebug classes (or the embedded-source
// fallback in this binary), the aixfy binary and the JDK — so
// its output jar is cached in the shared per-install cache, the
// same shape as the R8 output cache (r8_cache.go): keyed by a
// SHA-256 of every input, verified on load, atomic per file,
// pruned oldest-first. A hit installs the stripped jar and
// replays the tool's log lines verbatim, so hit output (jar and
// logs) is identical to a tool run. Any cache failure is a miss,
// never a build failure; a key that cannot be computed runs the
// tool uncached, exactly as before.
//
// This only helps unchanged rebuilds (--force, after aixfy clean,
// a post-strip failure retry) — the edit-build loop still pays
// the strip, same honest limit as the R8 cache.

const stripCacheVersion = "strip-cache-v1"

// Caps for the shared strip cache dir: enough entries for a few
// projects' current shapes, bounded disk. Stripped jars are the
// merged jar minus metadata (KtBasic ~1.6 MB), so 16 entries is
// a few tens of MB worst case.
const (
	maxStripCacheEntries = 16
	maxStripCacheBytes   = 64 << 20
)

// stripCacheEntry is one entry's metadata: the stored jar's hash
// (verified on load), the tool's log lines (replayed on a hit)
// and the creation time (prune order).
type stripCacheEntry struct {
	Version     string   `json:"version"`
	JarSHA256   string   `json:"jarSha256"`
	LogLines    []string `json:"logLines,omitempty"`
	CreatedUnix int64    `json:"createdUnix"`
}

// stripCacheDir is the shared per-install cache dir, next to the
// R8 cache. Empty when there is no file service to resolve one:
// the cache is then disabled, never an error.
func stripCacheDir(fs *services.FileService) string {
	if fs == nil {
		return ""
	}
	return filepath.Join(buildstate.SharedCacheDir(fs), "strip-cache")
}

func stripCacheFilePaths(dir, key string) (jar, meta string) {
	return filepath.Join(dir, key+".jar"), filepath.Join(dir, key+".json")
}

// computeStripCacheKey hashes everything that can change the
// stripped jar bytes. Any component that cannot be hashed is an
// error; the caller then runs the strip tool uncached. jdk is
// the JDK identity string (r8CacheJDKString at the call site),
// passed in so this stays probe-free for tests.
func (bc *BuildCommand) computeStripCacheKey(jarPath, jdk string) (string, error) {
	if bc.fs == nil {
		return "", fmt.Errorf("no file service")
	}
	h := sha256.New()
	line := func(format string, args ...any) {
		fmt.Fprintf(h, format+"\n", args...)
	}
	line(stripCacheVersion)
	line("mode:meta-only")

	jarSHA, err := sha256File(jarPath)
	if err != nil {
		return "", fmt.Errorf("hashing the merged jar for the strip cache key: %w", err)
	}
	line("jar:%s", jarSHA)

	hc := bc.fileHashCache()
	hashCached := func(what, path string) (string, error) {
		sha, err := hc.Hash(path)
		if err != nil {
			return "", fmt.Errorf("hashing %s %s for the strip cache key: %w", what, path, err)
		}
		return sha, nil
	}

	// The ref-only jars decide the kotlin-reflect hatch: hash
	// them in order, like the R8 cache key does.
	var refSHAs []string
	for _, jar := range bc.refOnlyJars {
		sha, err := hashCached("ref-only jar", jar)
		if err != nil {
			return "", err
		}
		refSHAs = append(refSHAs, sha)
	}
	line("refonly:%s", strings.Join(refSHAs, ","))

	// The tool: ASM jar + StripDebug classes, or the
	// embedded-source fallback marker (its code lives in the
	// aixfy binary, hashed below). A missing ASM jar is an
	// error, not a marker: runStripTool fails the build loudly
	// without it, and an uncached run preserves that.
	asmJar, err := bc.fs.ResolveFilePath("tools", "asm-9.11.1.jar")
	if err != nil {
		return "", fmt.Errorf("locating the ASM jar for the strip cache key: %w", err)
	}
	if sha, err := hashCached("ASM jar", asmJar); err != nil {
		return "", err
	} else {
		line("asm:%s", sha)
	}
	stripSHAs, fallback, err := bc.r8CacheStripHashes(hc)
	if err != nil {
		return "", err
	}
	if fallback {
		line("strip:java-fallback")
	} else {
		line("strip:%s", strings.Join(stripSHAs, ","))
	}

	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locating the aixfy binary for the strip cache key: %w", err)
	}
	if sha, err := hashCached("aixfy binary", self); err != nil {
		return "", err
	} else {
		line("bin:%s", sha)
	}
	line("jdk:%s", jdk)

	return hex.EncodeToString(h.Sum(nil)), nil
}

// loadStripCacheEntry reads and verifies one entry. ANY failure
// is an error — the caller treats it as a miss.
func loadStripCacheEntry(dir, key string) (*stripCacheEntry, []byte, error) {
	jarPath, metaPath := stripCacheFilePaths(dir, key)
	rawMeta, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, nil, err
	}
	var meta stripCacheEntry
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		return nil, nil, fmt.Errorf("corrupt strip cache metadata %s: %w", metaPath, err)
	}
	if meta.Version != stripCacheVersion {
		return nil, nil, fmt.Errorf("strip cache entry %s is version %q, want %q", key, meta.Version, stripCacheVersion)
	}
	jarBytes, err := os.ReadFile(jarPath)
	if err != nil {
		return nil, nil, err
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(jarBytes)); got != meta.JarSHA256 {
		return nil, nil, fmt.Errorf("strip cache jar %s hashes %s, metadata says %s", jarPath, got, meta.JarSHA256)
	}
	return &meta, jarBytes, nil
}

// storeStripCacheEntry writes one entry atomically per file,
// then prunes. A crash between the renames leaves a partial
// entry, which loadStripCacheEntry rejects as a miss.
func storeStripCacheEntry(dir, key string, jarBytes []byte, meta *stripCacheEntry) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	jarPath, metaPath := stripCacheFilePaths(dir, key)
	meta.Version = stripCacheVersion
	meta.JarSHA256 = fmt.Sprintf("%x", sha256.Sum256(jarBytes))
	meta.CreatedUnix = time.Now().Unix()
	rawMeta, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(jarPath, jarBytes, 0644); err != nil {
		return err
	}
	if err := writeFileAtomic(metaPath, rawMeta, 0644); err != nil {
		return err
	}
	pruneStripCache(dir)
	return nil
}

// pruneStripCache drops the oldest entries while the dir holds
// more than the caps. Best-effort, like pruneR8Cache.
func pruneStripCache(dir string) {
	metas, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(metas) == 0 {
		return
	}
	type entry struct {
		key     string
		created int64
		bytes   int64
	}
	var entries []entry
	var total int64
	for _, metaPath := range metas {
		key := strings.TrimSuffix(filepath.Base(metaPath), ".json")
		jarPath, _ := stripCacheFilePaths(dir, key)
		var size int64
		for _, p := range []string{metaPath, jarPath} {
			if st, err := os.Stat(p); err == nil {
				size += st.Size()
			}
		}
		created := int64(0)
		if raw, err := os.ReadFile(metaPath); err == nil {
			var meta stripCacheEntry
			if json.Unmarshal(raw, &meta) == nil && meta.CreatedUnix != 0 {
				created = meta.CreatedUnix
			}
		}
		if created == 0 {
			if st, err := os.Stat(metaPath); err == nil {
				created = st.ModTime().Unix()
			}
		}
		entries = append(entries, entry{key: key, created: created, bytes: size})
		total += size
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].created < entries[j].created })
	for len(entries) > maxStripCacheEntries || total > maxStripCacheBytes {
		oldest := entries[0]
		entries = entries[1:]
		total -= oldest.bytes
		jarPath, metaPath := stripCacheFilePaths(dir, oldest.key)
		os.Remove(jarPath)
		os.Remove(metaPath)
	}
}

// tryStripCacheHit installs a cached stripped jar atomically and
// replays the tool's log lines. Any miss or failure reports
// false (the merged jar is untouched, the tool runs as before),
// never an error.
func (bc *BuildCommand) tryStripCacheHit(key, jarPath string) bool {
	// See tryStripEntryCache: a previous deferred store must
	// land before the cache is read.
	bc.flushStripStores()
	if bc.forceRebuild {
		return false // -f: rebuild from scratch, no cache reuse
	}
	dir := stripCacheDir(bc.fs)
	if dir == "" {
		return false
	}
	meta, jarBytes, err := loadStripCacheEntry(dir, key)
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Strip cache miss (key %s): %v", shortR8Key(key), err))
		return false
	}
	if err := writeFileAtomic(jarPath, jarBytes, 0644); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Strip cache hit for key %s but the jar could not be installed (%v) — running the strip tool", shortR8Key(key), err))
		return false
	}
	for _, line := range meta.LogLines {
		bc.logLine(line)
	}
	bc.lgr.Dbg(fmt.Sprintf("Strip output reused from cache (key %s) — the strip inputs are unchanged since the last build", shortR8Key(key)))
	return true
}

// storeStripCacheResult persists the stripped jar under key.
// Best-effort: a failure is logged at debug level and the build
// is unaffected. The jar bytes are snapshotted here — the
// shrinker rewrites jarPath next, so reading it later could
// cache shrunk bytes under the strip key — and the write +
// prune are deferred off the critical path (see
// deferStripStore in strip_entry_cache.go).
func (bc *BuildCommand) storeStripCacheResult(key, jarPath string, lines []string) {
	dir := stripCacheDir(bc.fs)
	if dir == "" {
		return
	}
	jarBytes, err := os.ReadFile(jarPath)
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Strip cache store skipped: cannot read %s: %v", jarPath, err))
		return
	}
	bc.deferStripStore(func() {
		meta := &stripCacheEntry{LogLines: lines}
		if err := storeStripCacheEntry(dir, key, jarBytes, meta); err != nil {
			bc.lgr.Dbg(fmt.Sprintf("Strip cache store failed (%v) — the build is unaffected, the next build just re-runs the strip", err))
		}
	})
}
