package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/services"
)

// R8 output cache (T1).
//
// The runtime-cache split the task first asked for is NOT what this
// implements, because the experiments in /tmp/t1/exp proved it
// cannot work — two independent killers:
//
//  1. Byte-identity: R8 is whole-program. On XtendTest the full run
//     inlines com.google.common.collect.Lists.newArrayList and
//     org.eclipse.xtext.xbase.lib.CollectionLiterals.newArrayList
//     INTO the project class and then removes both classes; a
//     runtime-only shrink with the same rules removes EVERYTHING
//     (output: only module-info.class, 5.7s). The runtime classes
//     the full run keeps survive only because the project class
//     references them, and R8 renames the survivors (StringConca-
//     tenation -> a.a), so a split would need reference-keep
//     generation plus mapping-aware rewriting of the project
//     classes plus a composed mapping — unproven machinery for a
//     byte-identical result across all four fixtures.
//  2. Speed: ANY R8 invocation costs >=5.5s with this classpath
//     (measured: empty program jar + android.jar + 78 classpath
//     jars = 5.5s; JVM+R8 load ~0.25s, android.jar ~2.1s, the 78
//     jars ~3.1s; the 2,727 program classes add only ~2.2s to
//     reach 7.7s). A second, small R8 run would still cost ~6s,
//     so a runtime cache could save at most ~1.5s — nowhere near
//     the ~1s R8 the 10-12s phone target needs.
//
// What this implements instead is the task's FALLBACK: cache the
// ENTIRE R8 output (shrunk jar + mapping) keyed by the full input
// fingerprint. It is safe by construction — a hit reuses the exact
// bytes a full R8 run produced for the same inputs — and it skips
// the whole 7.1-7.7s R8 run on an unchanged rebuild (--force
// rebuilds, rebuilds after `aixfy clean`, rebuilds after a post-R8
// failure). It does NOT help the edit->build loop: any source edit
// changes the merged jar and misses, correctly.
//
// Key (see computeR8CacheKey): everything that can change the
// shrunk bytes — the merged jar bytes, the keep-rules bytes, the
// R8 jar, android.jar, every --classpath library jar in order,
// the ASM strip tool (asm jar + StripDebug classes, or the
// java-fallback marker), the ref-only jars the strip consults,
// the pipeline logic version (the strip/restore code is Go;
// see buildstate.PipelineLogicVersion), and the JDK version
// string R8 runs on. Tool/library hashes come
// from the fingerprint cache (already hashed by the fingerprint
// pass this build), so keying costs ~ms, not a ~90 MB re-hash.
// If any part of the key cannot be computed, the build runs R8
// uncached — the cache never fails a build, and a corrupt, partial
// or hash-mismatched entry is a miss, never an error.
//
// The entry stores the FINAL jar bytes (post-R8, post-Kotlin-
// module restore, post-debug-strip) and the mapping, so a hit
// skips R8, the restore and the strip entirely. The Kotlin
// metadata-loss warning is replayed on a hit by re-running
// warnIfShrinkerLostKotlinMetadata against the installed jar and
// the pre-shrink snapshot (deterministic given the same inputs),
// and the R8 diagnostic counts ride in the metadata so the
// end-of-build notes print the same.

// r8CacheVersion is the entry format + key domain. Bump it when the
// entry format or the key semantics change: old entries then miss
// (their version mismatches) instead of being trusted.
const r8CacheVersion = "r8-cache-v1"

// maxR8CacheEntries / maxR8CacheBytes bound the shared dir: a
// shrunk jar is up to ~1.5 MB (AdMob) plus its mapping, so 16
// entries stay well under 64 MB. Pruning is oldest-first and
// best-effort; a pruned entry is just a miss.
const maxR8CacheEntries = 16
const maxR8CacheBytes = 64 << 20

// r8CacheEntry is the metadata stored beside each cached jar +
// mapping. The hashes let a hit verify the stored bytes are
// exactly what was stored (bit-rot / torn write -> miss).
type r8CacheEntry struct {
	Version          string `json:"version"`
	JarSHA256        string `json:"jarSha256"`
	MappingSHA256    string `json:"mappingSha256"`
	R8UnmatchedRules int    `json:"r8UnmatchedRules"`
	R8MalformedInner int    `json:"r8MalformedInner"`
	CreatedUnix      int64  `json:"createdUnix"`
}

// r8CacheDir is the shared per-install cache dir, next to the
// fingerprint and jarscan caches, so `aixfy clean` (which wipes
// .AIXFY) does not throw it away. Empty when there is no file
// service to resolve one: the cache is then disabled, never an
// error.
func r8CacheDir(fs *services.FileService) string {
	if fs == nil {
		return ""
	}
	return filepath.Join(buildstate.SharedCacheDir(fs), "r8-cache")
}

// phaseCacheDirs returns where a phase-output cache entry may
// live: the shared per-install cache first, then a project-local
// mirror under .AIXFY/cache/. The shared cache is app-private
// storage on Android — an uninstall/reinstall (how a replace
// release often gets installed) wipes it together with the
// dependency store, so an unchanged project's first build after
// reinstall re-ran Shrink/Dex/compile in full (phone 2026-12-23:
// Shrink 53.46s on byte-identical inputs). The project lives in
// shared storage and survives, so entries are stored in both
// places and looked up in both; keys are content hashes, so a
// mirror hit is exactly as sound as a shared hit.
func phaseCacheDirs(fs *services.FileService, sharedDir string) []string {
	if sharedDir == "" || fs == nil {
		return nil
	}
	dirs := []string{sharedDir, filepath.Join(fs.DotAIXFYDir(), "cache", filepath.Base(sharedDir))}
	// Shared/remote build cache (proposal 4): point
	// AIXFY_SHARED_CACHE at a folder shared between machines
	// (synced drive, NFS, CI cache restore) and every phase
	// cache reads/writes there too — keys are content hashes,
	// so a hit from another machine is as sound as a local one.
	if shared := os.Getenv("AIXFY_SHARED_CACHE"); shared != "" {
		dirs = append([]string{filepath.Join(shared, filepath.Base(sharedDir))}, dirs...)
	}
	return dirs
}

// r8CacheFilePaths names the three files of one entry.
func r8CacheFilePaths(dir, key string) (jar, mapping, meta string) {
	return filepath.Join(dir, key+".jar"),
		filepath.Join(dir, key+".mapping.txt"),
		filepath.Join(dir, key+".json")
}

// r8CacheJDKString is the JDK identity folded into the key: the
// exact `java -version` output when the fingerprint memo has it
// (it does in a real build — the fingerprint pass probed once),
// else the major version, else "unknown" (the key then cannot tell
// JDKs apart, but it never fails the build for the probe).
func (bc *BuildCommand) r8CacheJDKString() string {
	if bc.fpMemo != nil && bc.javaExe() != "" {
		if out, ok := bc.fpMemo.JavaVersion(bc.javaExe()); ok {
			return out
		}
	}
	if major, err := bc.getJavaMajorVersionE(); err == nil {
		return "major:" + strconv.Itoa(major)
	}
	return "unknown"
}

// computeR8CacheKey hashes everything that can change the shrunk
// jar bytes (see the file header). The key is the hex SHA-256 of
// the newline-joined material lines; any component that cannot be
// hashed is an error, and the caller then runs R8 uncached. jdk is
// the JDK identity string (resolved by the caller via
// r8CacheJDKString) so this function stays probe-free for tests.
func (bc *BuildCommand) computeR8CacheKey(mergedJarPath string, rulesBytes []byte, r8Jar, androidJar string, libraryJars []string, jdk string) (string, error) {
	h := sha256.New()
	line := func(format string, args ...any) {
		fmt.Fprintf(h, format+"\n", args...)
	}
	line("r8-cache-v1")

	// The exact R8 input bytes: the merged jar (project classes
	// post-compile + dependency classes + pre-R8 Kotlin metadata
	// strip + relocation) and the exact keep-rules bytes.
	mergedSHA := ""
	if bc.mergedJarSHAPath == mergedJarPath && bc.mergedJarSHA != "" {
		// The trim cache key already hashed this exact file
		// this build (T7) — hashing it again is pure waste.
		mergedSHA = bc.mergedJarSHA
	} else {
		sha, err := sha256File(mergedJarPath)
		if err != nil {
			return "", fmt.Errorf("hashing the merged jar for the R8 cache key: %w", err)
		}
		mergedSHA = sha
	}
	line("merged:%s", mergedSHA)
	line("rules:%x", sha256.Sum256(rulesBytes))

	// Tool + library jars: cached hashes from the fingerprint
	// cache (already hashed by this build's fingerprint pass),
	// direct hash on a miss. In order for the library jars:
	// R8 resolves references in classpath order.
	hc := bc.fileHashCache()
	hashCached := func(what, path string) (string, error) {
		sha, err := hc.Hash(path)
		if err != nil {
			return "", fmt.Errorf("hashing %s %s for the R8 cache key: %w", what, path, err)
		}
		return sha, nil
	}
	if sha, err := hashCached("R8 jar", r8Jar); err != nil {
		return "", err
	} else {
		line("r8:%s", sha)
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

	// The post-shrink strip tool: the ASM jar (both strip paths
	// run on it) and the precompiled StripDebug classes when they
	// exist — otherwise the embedded-source fallback, whose code
	// lives in the aixfy binary (covered by the logic version). A missing ASM jar
	// is an error, not a marker: runStripTool fails the build
	// loudly without it, and an uncached run preserves that.
	asmJar, err := bc.fs.ResolveFilePath("tools", "asm-9.11.1.jar")
	if err != nil {
		return "", fmt.Errorf("locating the ASM jar for the R8 cache key: %w", err)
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

	// The ref-only jars (kotlin-reflect shipping whole) change
	// what the strip drops: hash them in order.
	var refSHAs []string
	for _, jar := range bc.refOnlyJars {
		sha, err := hashCached("ref-only jar", jar)
		if err != nil {
			return "", err
		}
		refSHAs = append(refSHAs, sha)
	}
	line("refonly:%s", strings.Join(refSHAs, ","))

	// The pipeline logic itself: the strip/restore code is Go,
	// keyed by logic version, not binary bytes, so an app
	// update that does not touch output logic keeps the hit
	// (see buildstate.PipelineLogicVersion).
	line("logic:%d", buildstate.PipelineLogicVersion)

	// The JDK R8 runs on, resolved by the caller.
	line("jdk:%s", jdk)

	return hex.EncodeToString(h.Sum(nil)), nil
}

// r8CacheStripHashes hashes the precompiled StripDebug classes
// (tools/strip-debug/*.class, sorted) that runStripTool executes.
// It reports fallback=true when the class dir is absent, holds no
// StripDebug.class, or cannot be resolved at all — runStripTool
// then launches the embedded StripDebug.java source instead (only
// on Android does a missing class fail loudly, and there a
// fallback-marker entry can never have been stored: the strip
// fails before execR8 stores anything). The fallback's code lives
// in the aixfy binary, covered by the logic version, so the
// marker is all the key needs. It never errors.
func (bc *BuildCommand) r8CacheStripHashes(hc *buildstate.FileHashCache) ([]string, bool, error) {
	classDir, err := bc.fs.ResolveFilePath("tools", "strip-debug")
	if err != nil {
		return nil, true, nil
	}
	entries, err := os.ReadDir(classDir)
	if err != nil {
		return nil, true, nil
	}
	var classes []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".class") {
			continue
		}
		classes = append(classes, filepath.Join(classDir, e.Name()))
	}
	if len(classes) == 0 {
		return nil, true, nil
	}
	sort.Strings(classes)
	var shas []string
	for _, class := range classes {
		sha, err := hc.Hash(class)
		if err != nil {
			return nil, false, fmt.Errorf("hashing strip class %s for the R8 cache key: %w", class, err)
		}
		shas = append(shas, sha)
	}
	return shas, false, nil
}

// sha256File streams a file through SHA-256 without loading it
// whole (merged jars are multi-MB).
func sha256File(path string) (string, error) {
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

// loadR8CacheEntry reads and verifies one entry: the metadata
// must parse and name this version, and both stored files must
// hash to the recorded values. ANY failure is an error — the
// caller treats it as a miss, never a build failure.
func loadR8CacheEntry(dir, key string) (*r8CacheEntry, []byte, []byte, error) {
	return loadShrinkCacheEntry(dir, key, r8CacheVersion, "R8")
}

func loadShrinkCacheEntry(dir, key, version, name string) (*r8CacheEntry, []byte, []byte, error) {
	jarPath, mappingPath, metaPath := r8CacheFilePaths(dir, key)
	rawMeta, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, nil, nil, err
	}
	var meta r8CacheEntry
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		return nil, nil, nil, fmt.Errorf("corrupt %s cache metadata %s: %w", name, metaPath, err)
	}
	if meta.Version != version {
		return nil, nil, nil, fmt.Errorf("%s cache entry %s is version %q, want %q", name, key, meta.Version, version)
	}
	jarBytes, err := os.ReadFile(jarPath)
	if err != nil {
		return nil, nil, nil, err
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(jarBytes)); got != meta.JarSHA256 {
		return nil, nil, nil, fmt.Errorf("%s cache jar %s hashes %s, metadata says %s", name, jarPath, got, meta.JarSHA256)
	}
	mappingBytes, err := os.ReadFile(mappingPath)
	if err != nil {
		return nil, nil, nil, err
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(mappingBytes)); got != meta.MappingSHA256 {
		return nil, nil, nil, fmt.Errorf("%s cache mapping %s hashes %s, metadata says %s", name, mappingPath, got, meta.MappingSHA256)
	}
	return &meta, jarBytes, mappingBytes, nil
}

// writeFileAtomic writes data to path via a temp file in the same
// directory + rename, so a failed write never leaves a truncated
// file behind.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".aixfy-r8cache-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// storeR8CacheEntry writes one entry (jar + mapping + metadata),
// atomically per file, then prunes. Any failure is an error; the
// caller logs it at debug level and the build is unaffected. A
// crash between the three renames leaves a partial entry behind,
// which loadR8CacheEntry rejects as a miss on the next build.
func storeR8CacheEntry(dir, key string, jarBytes, mappingBytes []byte, meta *r8CacheEntry) error {
	return storeShrinkCacheEntry(dir, key, r8CacheVersion, jarBytes, mappingBytes, meta)
}

func storeShrinkCacheEntry(dir, key, version string, jarBytes, mappingBytes []byte, meta *r8CacheEntry) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	jarPath, mappingPath, metaPath := r8CacheFilePaths(dir, key)
	meta.Version = version
	meta.JarSHA256 = fmt.Sprintf("%x", sha256.Sum256(jarBytes))
	meta.MappingSHA256 = fmt.Sprintf("%x", sha256.Sum256(mappingBytes))
	meta.CreatedUnix = time.Now().Unix()
	rawMeta, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(jarPath, jarBytes, 0644); err != nil {
		return err
	}
	if err := writeFileAtomic(mappingPath, mappingBytes, 0644); err != nil {
		return err
	}
	if err := writeFileAtomic(metaPath, rawMeta, 0644); err != nil {
		return err
	}
	pruneR8Cache(dir)
	return nil
}

// pruneR8Cache drops the oldest entries while the dir holds more
// than maxR8CacheEntries or more than maxR8CacheBytes. Best-effort:
// every error is swallowed — a pruned entry is just a miss, and a
// failed prune only costs disk.
func pruneR8Cache(dir string) {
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
		jarPath, mappingPath, _ := r8CacheFilePaths(dir, key)
		var size int64
		for _, p := range []string{metaPath, jarPath, mappingPath} {
			if st, err := os.Stat(p); err == nil {
				size += st.Size()
			}
		}
		created := int64(0)
		if raw, err := os.ReadFile(metaPath); err == nil {
			var meta r8CacheEntry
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
	for len(entries) > maxR8CacheEntries || total > maxR8CacheBytes {
		oldest := entries[0]
		entries = entries[1:]
		total -= oldest.bytes
		jarPath, mappingPath, metaPath := r8CacheFilePaths(dir, oldest.key)
		os.Remove(jarPath)
		os.Remove(mappingPath)
		os.Remove(metaPath)
	}
}

// shortR8Key is the key prefix used in log lines (the full key is
// a 64-hex SHA-256; a short key never panics on a short input).
func shortR8Key(key string) string {
	if len(key) > 12 {
		return key[:12]
	}
	return key
}

// tryR8CacheHit installs a cached entry: the mapping first, then
// the jar, each atomically — so a failed install leaves the merged
// jar (R8's input) untouched and the build falls through to a
// normal R8 run. On a hit it sets bc.shrinkMapping and the R8
// diagnostic counts the end-of-build notes print, and reports
// true. Any miss or failure reports false, never an error.
func (bc *BuildCommand) tryR8CacheHit(key, artJarPath, mappingPath string) bool {
	return bc.tryShrinkCacheHit("R8", r8CacheDir(bc.fs), r8CacheVersion, key, artJarPath, mappingPath)
}

// tryShrinkCacheHit is tryR8CacheHit for either shrinker: name
// is the log label, dir/version the cache identity.
func (bc *BuildCommand) tryShrinkCacheHit(name, dir, version, key, artJarPath, mappingPath string) bool {
	if bc.forceRebuild {
		return false // -f: rebuild from scratch, no cache reuse
	}
	if dir == "" {
		return false
	}
	var meta *r8CacheEntry
	var jarBytes, mappingBytes []byte
	var err error
	dirs := phaseCacheDirs(bc.fs, dir)
	for _, d := range dirs {
		meta, jarBytes, mappingBytes, err = loadShrinkCacheEntry(d, key, version, name)
		if err == nil {
			// Backfill the other copy: a shared-cache hit must
			// also land in the project mirror, or a reinstall
			// that wipes the shared cache loses it anyway.
			for _, other := range dirs {
				if other != d {
					m := *meta
					_ = storeShrinkCacheEntry(other, key, version, jarBytes, mappingBytes, &m)
				}
			}
			break
		}
	}
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("%s cache miss (key %s): %v", name, shortR8Key(key), err))
		return false
	}
	// Mapping first: if the jar install then fails, the merged
	// jar is still intact for the R8 run that follows.
	if err := writeFileAtomic(mappingPath, mappingBytes, 0644); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("%s cache hit for key %s but the mapping could not be installed (%v) — running %s", name, shortR8Key(key), err, name))
		return false
	}
	if err := writeFileAtomic(artJarPath, jarBytes, 0644); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("%s cache hit for key %s but the jar could not be installed (%v) — running %s", name, shortR8Key(key), err, name))
		return false
	}
	bc.shrinkMapping = mappingPath
	bc.r8UnmatchedRules = meta.R8UnmatchedRules
	bc.r8MalformedInner = meta.R8MalformedInner
	bc.lgr.Info(name + " cache reused — shrink inputs unchanged since the last build")
	bc.lgr.Dbg(fmt.Sprintf("%s cache key %s", name, shortR8Key(key)))
	return true
}

// storeR8CacheResult persists the finished R8 output (the final
// artJarPath bytes plus the mapping) under key. Best-effort: a
// failure is logged at debug level and the build is unaffected.
func (bc *BuildCommand) storeR8CacheResult(key, artJarPath, mappingPath string) {
	bc.storeShrinkCacheResult("R8", r8CacheDir(bc.fs), r8CacheVersion, key, artJarPath, mappingPath)
}

// storeShrinkCacheResult is storeR8CacheResult for either
// shrinker.
func (bc *BuildCommand) storeShrinkCacheResult(name, dir, version, key, artJarPath, mappingPath string) {
	if dir == "" {
		return
	}
	jarBytes, err := os.ReadFile(artJarPath)
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("%s cache store skipped: cannot read %s: %v", name, artJarPath, err))
		return
	}
	mappingBytes, err := os.ReadFile(mappingPath)
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("%s cache store skipped: cannot read %s: %v", name, mappingPath, err))
		return
	}
	for _, d := range phaseCacheDirs(bc.fs, dir) {
		meta := &r8CacheEntry{
			R8UnmatchedRules: bc.r8UnmatchedRules,
			R8MalformedInner: bc.r8MalformedInner,
		}
		if err := storeShrinkCacheEntry(d, key, version, jarBytes, mappingBytes, meta); err != nil {
			bc.lgr.Dbg(fmt.Sprintf("%s cache store failed (%v) — the build is unaffected, the next build just re-runs %s", name, err, name))
		}
	}
}
