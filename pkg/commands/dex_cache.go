package commands

import (
	"archive/zip"
	"bytes"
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

// dex_cache.go — the D8 (dex) output cache.
//
// execD8 (build.go) dexes the final AndroidRuntime.jar into
// classes.jar on every build, even when nothing dex-relevant
// changed: a revert, an --force rebuild, or any R8-cache-hit
// build re-dexes byte-identical input (AdMob 7.4–12.1s sandbox,
// small fixtures 1.35–1.93s — desktop baseline 2026-12-13).
// D8's output is a pure function of its invocation, so the
// finished classes.jar is cached in the shared per-install
// cache, the same shape as the R8 and strip caches
// (r8_cache.go, strip_cache.go): keyed by a SHA-256 of every
// input, verified on load, atomic per file, pruned
// oldest-first. A hit installs the cached jar and replays
// D8's log lines verbatim, so hit output (jar and logs) is
// identical to a D8 run, and it needs no daemon. Any cache
// failure is a miss, never a build failure; a key that cannot
// be computed runs D8 uncached, exactly as before. A corrupt,
// partial or hash-mismatched entry is a miss, never shipped.
//
// Key (see computeDexCacheKey): everything that can change the
// dex bytes — the program jar bytes (the final, post-shrink
// AndroidRuntime.jar), the exact D8 flags execD8 passes
// (--min-api, --release, desugaring on by default, the
// classes.jar output name), the D8 jar itself, android.jar,
// every --lib library jar in order (D8 resolves references in
// library order; the list is libraryJarsTrio's deduped,
// overlap-trimmed result, so a trim change misses once and
// can never serve a stale hit — note the trio's order itself
// flips between builds on Kotlin projects (annotations vs
// kotlin-stdlib first), so such a project stores two key
// variants and hits either once both exist; sorting the list
// for the key would be wrong, D8 resolves duplicate library
// classes first-wins), the daemon-tools jar (the
// warm daemon runs D8 in-process through it; the cold spawn
// runs the same D8 jar's main class — both paths are proven
// byte-identical, and hashing the daemon jar means a daemon
// change still misses), the pipeline logic version (the flag
// construction is Go — see buildstate.PipelineLogicVersion), and
// the JDK version string D8 runs on. Tool/library hashes come
// from the fingerprint cache, so keying costs ~ms plus one
// hash of the program jar.

const dexCacheVersion = "dex-cache-v1"

// Caps for the shared dex cache dir: enough entries for a few
// projects' current shapes, bounded disk. A classes.jar is
// the dexed program (AdMob ~1–2 MB), so 16 entries stay well
// under the byte cap.
const (
	maxDexCacheEntries = 16
	maxDexCacheBytes   = 64 << 20
)

// dexCacheEntry is one entry's metadata: the stored jar's hash
// (verified on load), D8's log lines (replayed on a hit) and
// the creation time (prune order).
type dexCacheEntry struct {
	Version     string   `json:"version"`
	JarSHA256   string   `json:"jarSha256"`
	LogLines    []string `json:"logLines,omitempty"`
	CreatedUnix int64    `json:"createdUnix"`
}

// dexCacheDir is the shared per-install cache dir, next to the
// R8 and strip caches, so `aixfy clean` (which wipes .AIXFY)
// does not throw it away. Empty when there is no file service
// to resolve one: the cache is then disabled, never an error.
func dexCacheDir(fs *services.FileService) string {
	if fs == nil {
		return ""
	}
	return filepath.Join(buildstate.SharedCacheDir(fs), "dex-cache")
}

func dexCacheFilePaths(dir, key string) (jar, meta string) {
	return filepath.Join(dir, key+".jar"), filepath.Join(dir, key+".json")
}

// computeDexCacheKey hashes everything that can change the dex
// bytes (see the file header). Any component that cannot be
// hashed is an error; the caller then runs D8 uncached. jdk is
// the JDK identity string (r8CacheJDKString at the call site)
// and daemonToolsJar the resolved daemon-tools jar ("" when it
// cannot be resolved — the daemon then cannot serve either, so
// the absent marker is exact), passed in so this stays
// probe-free for tests.
func (bc *BuildCommand) computeDexCacheKey(artJarPath string, minSDK int, d8Jar, androidJar string, libraryJars []string, daemonToolsJar, jdk string) (string, error) {
	if bc.fs == nil {
		return "", fmt.Errorf("no file service")
	}
	h := sha256.New()
	line := func(format string, args ...any) {
		fmt.Fprintf(h, format+"\n", args...)
	}
	line(dexCacheVersion)

	// The exact D8 flags execD8 passes, spelled out so a flag
	// change in a future binary misses even before the logic
	// version below is considered: --release (no debug info),
	// desugaring left on (no --no-desugaring, no
	// --desugared-lib — see the execD8 comment), and the fixed
	// classes.jar output name.
	line("flags:--min-api %d --release desugaring:default output:classes.jar", minSDK)

	// The exact program jar bytes D8 dexes. Hashed directly,
	// never via the merged-jar memo: by dex time the shrinkers
	// and the debug strip have rewritten the jar in place, so
	// only its current bytes count.
	jarSHA, err := sha256File(artJarPath)
	if err != nil {
		return "", fmt.Errorf("hashing the program jar for the dex cache key: %w", err)
	}
	line("jar:%s", jarSHA)

	hc := bc.fileHashCache()
	hashCached := func(what, path string) (string, error) {
		sha, err := hc.Hash(path)
		if err != nil {
			return "", fmt.Errorf("hashing %s %s for the dex cache key: %w", what, path, err)
		}
		return sha, nil
	}
	if sha, err := hashCached("D8 jar", d8Jar); err != nil {
		return "", err
	} else {
		line("d8:%s", sha)
	}
	if sha, err := hashCached("android.jar", androidJar); err != nil {
		return "", err
	} else {
		line("lib:%s", sha)
	}
	var libSHAs []string
	for _, jar := range libraryJars {
		sha, err := hashCached("library jar", jar)
		if err != nil {
			return "", err
		}
		libSHAs = append(libSHAs, sha)
	}
	line("libs:%s", strings.Join(libSHAs, ","))

	// The warm-daemon wrapper: a hit must serve daemon and
	// cold builds alike (both produce the same bytes for the
	// same inputs), but a changed daemon-tools jar must not
	// inherit entries stored through the old one.
	if daemonToolsJar == "" {
		line("daemon-tools:absent")
	} else if sha, err := hashCached("daemon-tools jar", daemonToolsJar); err != nil {
		return "", err
	} else {
		line("daemon-tools:%s", sha)
	}

	// The pipeline logic itself: the D8 flag construction is Go,
	// keyed by logic version, not binary bytes, so an app
	// update that does not touch output logic keeps the hit.
	line("logic:%d", buildstate.PipelineLogicVersion)
	line("jdk:%s", jdk)

	return hex.EncodeToString(h.Sum(nil)), nil
}

// dexJarSane reports whether data is a plausible D8 output: a
// readable zip holding a non-empty classes.dex. Stored and
// loaded entries must both pass, so a torn or foreign file in
// the cache dir is a miss, never a shipped classes.jar.
func dexJarSane(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return false
	}
	for _, f := range r.File {
		if f.Name == "classes.dex" && f.UncompressedSize64 > 0 {
			return true
		}
	}
	return false
}

// loadDexCacheEntry reads and verifies one entry. ANY failure
// is an error — the caller treats it as a miss.
func loadDexCacheEntry(dir, key string) (*dexCacheEntry, []byte, error) {
	jarPath, metaPath := dexCacheFilePaths(dir, key)
	rawMeta, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, nil, err
	}
	var meta dexCacheEntry
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		return nil, nil, fmt.Errorf("corrupt dex cache metadata %s: %w", metaPath, err)
	}
	if meta.Version != dexCacheVersion {
		return nil, nil, fmt.Errorf("dex cache entry %s is version %q, want %q", key, meta.Version, dexCacheVersion)
	}
	jarBytes, err := os.ReadFile(jarPath)
	if err != nil {
		return nil, nil, err
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(jarBytes)); got != meta.JarSHA256 {
		return nil, nil, fmt.Errorf("dex cache jar %s hashes %s, metadata says %s", jarPath, got, meta.JarSHA256)
	}
	if !dexJarSane(jarBytes) {
		return nil, nil, fmt.Errorf("dex cache jar %s holds no classes.dex", jarPath)
	}
	return &meta, jarBytes, nil
}

// storeDexCacheEntry writes one entry atomically per file,
// then prunes. A crash between the renames leaves a partial
// entry, which loadDexCacheEntry rejects as a miss.
func storeDexCacheEntry(dir, key string, jarBytes []byte, meta *dexCacheEntry) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	jarPath, metaPath := dexCacheFilePaths(dir, key)
	meta.Version = dexCacheVersion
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
	pruneDexCache(dir)
	return nil
}

// pruneDexCache drops the oldest entries while the dir holds
// more than the caps. Best-effort, like pruneR8Cache.
func pruneDexCache(dir string) {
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
		jarPath, _ := dexCacheFilePaths(dir, key)
		var size int64
		for _, p := range []string{metaPath, jarPath} {
			if st, err := os.Stat(p); err == nil {
				size += st.Size()
			}
		}
		created := int64(0)
		if raw, err := os.ReadFile(metaPath); err == nil {
			var meta dexCacheEntry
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
	for len(entries) > maxDexCacheEntries || total > maxDexCacheBytes {
		oldest := entries[0]
		entries = entries[1:]
		total -= oldest.bytes
		jarPath, metaPath := dexCacheFilePaths(dir, oldest.key)
		os.Remove(jarPath)
		os.Remove(metaPath)
	}
}

// tryDexCacheHit installs a cached classes.jar atomically and
// replays D8's log lines. Any miss or failure reports false
// (the output is untouched, D8 runs as before), never an
// error.
func (bc *BuildCommand) tryDexCacheHit(key, outputPath string) bool {
	if bc.forceRebuild {
		return false // -f: rebuild from scratch, no cache reuse
	}
	dir := dexCacheDir(bc.fs)
	if dir == "" {
		return false
	}
	var meta *dexCacheEntry
	var jarBytes []byte
	var err error
	dirs := phaseCacheDirs(bc.fs, dir)
	for _, d := range dirs {
		meta, jarBytes, err = loadDexCacheEntry(d, key)
		if err == nil {
			for _, other := range dirs {
				if other != d {
					m := *meta
					_ = storeDexCacheEntry(other, key, jarBytes, &m)
				}
			}
			break
		}
	}
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Dex cache miss (key %s): %v", shortR8Key(key), err))
		return false
	}
	if err := writeFileAtomic(outputPath, jarBytes, 0644); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Dex cache hit for key %s but classes.jar could not be installed (%v) — running D8", shortR8Key(key), err))
		return false
	}
	for _, line := range meta.LogLines {
		bc.logLine(line)
	}
	bc.lgr.Info("Dex cache reused — inputs unchanged since the last build")
	bc.lgr.Dbg(fmt.Sprintf("Dex cache key %s", shortR8Key(key)))
	return true
}

// storeDexCacheResult persists the finished classes.jar under
// key. Best-effort: a failure is logged at debug level and
// the build is unaffected. An output that is not a sane dex
// jar is never stored.
func (bc *BuildCommand) storeDexCacheResult(key, outputPath string, lines []string) {
	dir := dexCacheDir(bc.fs)
	if dir == "" {
		return
	}
	jarBytes, err := os.ReadFile(outputPath)
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Dex cache store skipped: cannot read %s: %v", outputPath, err))
		return
	}
	if !dexJarSane(jarBytes) {
		bc.lgr.Dbg(fmt.Sprintf("Dex cache store skipped: %s holds no classes.dex", outputPath))
		return
	}
	for _, d := range phaseCacheDirs(bc.fs, dir) {
		meta := &dexCacheEntry{LogLines: lines}
		if err := storeDexCacheEntry(d, key, jarBytes, meta); err != nil {
			bc.lgr.Dbg(fmt.Sprintf("Dex cache store failed (%v) — the build is unaffected, the next build just re-runs D8", err))
		}
	}
}
