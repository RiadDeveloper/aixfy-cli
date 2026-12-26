// Package buildstate records the inputs of the last successful build and
// hashes the current inputs, so the next build can tell whether anything
// changed. It lives in its own package because it needs pkg/config and
// pkg/services, which (transitively) import pkg/utils — putting it in
// pkg/utils would be an import cycle.
package buildstate

import (
	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/sourcewalk"
	"aixfy/pkg/utils"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// PipelineLogicVersion identifies the Go build-pipeline logic
// itself: everything that can change build output but is not
// already hashed as an input file (sources, config, dependency
// and tool jars are all hashed individually). The fingerprint
// and every phase-output cache (R8, ProGuard, dex, strip, trim)
// key on this number instead of the aixfy binary's hash.
//
// Why not the binary hash (2026-12-23 phone report): every
// replace release changes the binary bytes, so an unchanged
// project's first build after an app update missed the
// fingerprint AND every phase cache and re-ran the whole
// pipeline — compile cache reused, then Shrink sat at
// "Still working (45s elapsed)" re-shrinking byte-identical
// inputs. A logic version survives updates that do not touch
// output logic, so that build is a skip / cache hit again.
//
// BUMP THIS whenever a Go change can alter build output or a
// cached phase result: merge/relocation, keep-rule generation,
// shrinker/dex flag construction, strip/restore passes,
// classpath trim, packaging. Forgetting the bump serves the
// previous logic's cached output for unchanged inputs; when in
// doubt, bump — it costs one full rebuild per project.
// Version 2 (2026-12-27): shrink safety net — consumer rules
// collected by default, generic reflection/JNI/serialization/
// ServiceLoader keeps, META-INF/services merged and restored
// across shrinking, post-shrink kept-class verification.
const PipelineLogicVersion = 2

// LastBuild records the inputs of the last successful build. It lives in
// .AIXFY/build/last-build.json and powers two round-6 features:
//
//   - the incremental build: when the fingerprint of the current inputs
//     matches the stored one, the previous .aix is still valid and the
//     build can be skipped entirely (builds are reproducible, so the
//     output would be byte-identical);
//   - the version-bump analyzer rule: when the version is unchanged but
//     the fingerprint moved, code changed without a version bump.
type LastBuild struct {
	Version     string `json:"version"`
	Fingerprint string `json:"fingerprint"`
	AixFile     string `json:"aixFile"`
	// AixSize and AixSHA256 identify the .aix this build produced, so
	// the skip path can verify the file on disk is still that build's
	// output (not deleted, truncated or replaced). Empty on records
	// written before they existed, or when the hash failed after a
	// build: such a record cannot prove the file is this build's
	// output, so VerifyLastBuildAix rejects it (P2-18) instead of
	// verifying by existence only.
	AixSize   int64  `json:"aixSize,omitempty"`
	AixSHA256 string `json:"aixSha256,omitempty"`
	// ComponentVersion is the version of the first component as
	// bumped by the last auto_version build (A8-02). It is the
	// floor incrementComponentVersions counts up from, recorded
	// separately from Version on purpose: Version holds
	// cfg.Version, which is the aixfy.yml PACKAGE version
	// ("1.0" in every new project) whenever auto_version was
	// off — using it as the component floor bumped a component
	// version 1 to "1.1" on the first build after enabling
	// auto_version. Empty when no auto_version build has ever
	// recorded one; then the bump counts from the annotation
	// base alone.
	ComponentVersion string `json:"componentVersion,omitempty"`
	// ComponentVersions is the bumped version of EVERY component
	// by component type (A8R2-01), recorded by the last
	// auto_version build. ComponentVersion above holds only the
	// FIRST component's version, and applying that one floor to
	// every component yanked each trailing component up to the
	// first component's version + 1 on every auto build (bases
	// 5 / 1 with floor "6" shipped both at 7; correct is 7 / 3).
	// incrementComponentVersions bumps each component from its
	// own entry here; a component with no entry bumps from its
	// annotation base alone, never from another component's
	// version. ComponentVersion is kept as the first component's
	// entry for backward compatibility with records (and
	// readers) that only know the single value.
	ComponentVersions map[string]string `json:"componentVersions,omitempty"`
}

// HashFile returns the size and hex SHA-256 of a file's contents.
func HashFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return size, hex.EncodeToString(h.Sum(nil)), nil
}

// fingerprintCache remembers the content hash of files hashed for
// the build fingerprint, keyed by absolute path with the file's
// size + mtime. A cold build hashes hundreds of MB of tool jars
// and runtime trees (1.4-2.8s on the sandbox before the S9 gates);
// the tool-tree files almost never change, so a metadata match
// reuses the stored hash and only changed files are re-hashed. The
// residual hole is the usual one for metadata gating: a content
// change that preserves both size and mtime is missed (the
// fingerprint then stays unchanged and the build is skipped as up
// to date). The cache lives SHARED in <install>/cache/
// fingerprint-cache.json (S8) — next to the box indexes, outside
// any project — so `aixfy clean` (which wipes .AIXFY) no longer
// throws the cold-hash work away; the old per-project file is
// read once as a migration source when the shared file is
// missing. Entries are keyed by absolute path, so one file serves
// every project on the install, and two installs never share
// entries. The cache is best-effort: any load/save failure falls
// back to hashing. It is deliberately NOT used for hashStagingDir
// — the staging hash verifies the last build's output, so it must
// always re-read the bytes. Two builds saving at once can lose
// each other's new entries (last rename wins) — benign: the loser
// just re-hashes next time.
//
// mu guards files: the fingerprint now hashes files in parallel
// (hashFilesParallel), so several workers can call hashFile at
// once. Only the map is locked — the HashFile call itself runs
// outside the lock, so two workers hashing the same path at once
// (a tree listed twice under two names) both compute the same
// sha and store the same entry.
type fingerprintCache struct {
	mu         sync.Mutex
	path       string
	legacyPath string
	files      map[string]cacheEntry
	probes     map[string]probeEntry
	// dirty marks entries added or changed since load: save()
	// is a no-op without it (T7 audit). The cache file is ~1 MB
	// on a real install and ComputeFingerprint runs twice per
	// build — marshaling and rewriting it unchanged every time
	// is pure flash wear and wall clock, on the skip path too.
	dirty bool
	// gen counts dirty-making stores, so save() can tell
	// whether entries arrived while it marshaled: it clears
	// dirty only when the generation it wrote is still current.
	gen uint64
}

type cacheEntry struct {
	SHA   string `json:"sha"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
}

// probeEntry is one cached tool-version probe output (`java
// -version`, `cmake --version`, ...), validated by the probed
// executable's size+mtime — the same hole the file-hash cache
// already accepts. Probing spawns a process on every build
// (a cold JVM for java, T6/S10); the output only changes when
// the tool does, and a tool change moves size or mtime.
type probeEntry struct {
	Value string `json:"value"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
}

func loadFingerprintCache(fs *services.FileService) *fingerprintCache {
	fc := &fingerprintCache{
		path:       filepath.Join(SharedCacheDir(fs), "fingerprint-cache.json"),
		legacyPath: filepath.Join(fs.BuildDir(), "fingerprint-cache.json"),
		files:      make(map[string]cacheEntry),
		probes:     make(map[string]probeEntry),
	}
	// The shared cache first; the per-project file only when the
	// shared one is missing or unreadable — a one-time migration
	// from the old location (S8).
	if !fc.loadFrom(fc.path) {
		if fc.loadFrom(fc.legacyPath) {
			// Migrating: the next save writes the shared
			// location even if nothing new was hashed.
			fc.dirty = true
			fc.gen++
		}
	}
	fc.pruneStale()
	return fc
}

// maxFingerprintCacheEntries bounds the shared cache file. It
// is keyed by absolute path and never pruned, so it grows with
// every project file ever hashed on the install — the parse
// sits inside every build's fingerprint phase, and a bloated
// file (13k entries / 2.9 MB observed) taxes every build for
// entries whose files are long gone. Over the cap, entries
// whose file no longer exists are dropped (parallel stats,
// once, at load) and the pruned file is saved back; a real
// install's live set — tool jars plus a few projects' inputs —
// stays far under the cap, so the prune never runs there.
const maxFingerprintCacheEntries = 4000

func (fc *fingerprintCache) pruneStale() {
	if len(fc.files) <= maxFingerprintCacheEntries {
		return
	}
	paths := make([]string, 0, len(fc.files))
	for p := range fc.files {
		paths = append(paths, p)
	}
	missing := make([]bool, len(paths))
	workers := 8
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := w; i < len(paths); i += workers {
				if _, err := os.Stat(paths[i]); err != nil {
					missing[i] = true
				}
			}
		}(w)
	}
	wg.Wait()
	dropped := 0
	for i, p := range paths {
		if missing[i] {
			delete(fc.files, p)
			dropped++
		}
	}
	if dropped > 0 {
		fc.dirty = true
		fc.gen++
	}
}

// loadFrom reads one cache file into fc.files. False when the file
// is missing, unreadable, or corrupt — the caller falls back or
// re-hashes.
func (fc *fingerprintCache) loadFrom(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var stored struct {
		Files  map[string]cacheEntry `json:"files"`
		Probes map[string]probeEntry `json:"probes"`
	}
	if json.Unmarshal(data, &stored) != nil || stored.Files == nil {
		return false
	}
	fc.files = stored.Files
	if stored.Probes != nil {
		fc.probes = stored.Probes
	}
	return true
}

// save writes the cache back, best-effort: a failure is ignored
// (the next build simply re-hashes). Atomic (tmp + rename): two
// builds of different projects share this file, so a torn write
// from a concurrent save must never corrupt it — a corrupt file
// just falls back to re-hashing. When the shared location is not
// writable (a read-only install), the legacy per-project file is
// the fallback, so the cache still works project-locally.
func (fc *fingerprintCache) save() {
	if fc == nil {
		return
	}
	fc.mu.Lock()
	if !fc.dirty {
		fc.mu.Unlock()
		return
	}
	// Copy under the lock: hashFile/storeProbe may store new
	// entries while the marshal below runs (the cache object is
	// shared across a whole build now), and marshaling the live
	// maps would race those writes.
	files := make(map[string]cacheEntry, len(fc.files))
	for k, v := range fc.files {
		files[k] = v
	}
	probes := make(map[string]probeEntry, len(fc.probes))
	for k, v := range fc.probes {
		probes[k] = v
	}
	gen := fc.gen
	fc.mu.Unlock()
	data, err := json.Marshal(struct {
		Files  map[string]cacheEntry `json:"files"`
		Probes map[string]probeEntry `json:"probes,omitempty"`
	}{Files: files, Probes: probes})
	if err != nil {
		return
	}
	if !fc.saveTo(fc.path, data) && !fc.saveTo(fc.legacyPath, data) {
		return
	}
	// Written: clear dirty unless a store landed during the
	// marshal/write — that entry is not in the file yet, so the
	// next save still owes it. Without this the shared object
	// rewrote the ~1 MB file on every save() of the build.
	fc.mu.Lock()
	if fc.gen == gen {
		fc.dirty = false
	}
	fc.mu.Unlock()
}

// saveTo writes data to path via tmp + rename. False on any error.
func (fc *fingerprintCache) saveTo(path string, data []byte) bool {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return false
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return false
	}
	return os.Rename(tmp, path) == nil
}

// hashFile is HashFile with the cache in front: a size+mtime match
// reuses the stored hash; anything else (new file, changed file,
// unreadable metadata) hashes the bytes and stores the result. A
// nil cache hashes unconditionally.
//
// Concurrent-safe (item 12): the fingerprint hashes files in
// parallel, so several workers can call this at once. Only the map
// is locked — the HashFile call itself runs outside the lock, so
// two workers hashing the same path at once both compute the same
// sha and store the same entry.
func (fc *fingerprintCache) hashFile(path string) (int64, string, error) {
	if fc == nil {
		return HashFile(path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	info, statErr := os.Stat(abs)
	if statErr == nil {
		fc.mu.Lock()
		e, ok := fc.files[abs]
		fc.mu.Unlock()
		if ok && e.Size == info.Size() && e.Mtime == info.ModTime().UnixNano() {
			return e.Size, e.SHA, nil
		}
	}
	size, sha, err := HashFile(path)
	if err != nil {
		return size, sha, err
	}
	if statErr == nil {
		entry := cacheEntry{SHA: sha, Size: info.Size(), Mtime: info.ModTime().UnixNano()}
		fc.mu.Lock()
		if fc.files[abs] != entry {
			fc.files[abs] = entry
			fc.dirty = true
			fc.gen++
		}
		fc.mu.Unlock()
	}
	return size, sha, nil
}

// probe returns the cached probe output for key when the probed
// executable still has the recorded size+mtime. The caller folds
// anything else the output depends on into the key itself (the
// java probe adds the JDK release file's identity: on Android the
// exe is the jvm-runner, and the JDK behind it can be replaced
// without the runner binary changing).
func (fc *fingerprintCache) probe(key, exePath string) (string, bool) {
	if fc == nil {
		return "", false
	}
	info, err := os.Stat(exePath)
	if err != nil {
		return "", false
	}
	fc.mu.Lock()
	e, ok := fc.probes[key]
	fc.mu.Unlock()
	if ok && e.Size == info.Size() && e.Mtime == info.ModTime().UnixNano() {
		return e.Value, true
	}
	return "", false
}

// storeProbe records a probe output against the executable's
// current size+mtime. An unstattable exe stores nothing — the
// next build probes again, as before the cache existed.
func (fc *fingerprintCache) storeProbe(key, exePath, value string) {
	if fc == nil {
		return
	}
	info, err := os.Stat(exePath)
	if err != nil {
		return
	}
	entry := probeEntry{Value: value, Size: info.Size(), Mtime: info.ModTime().UnixNano()}
	fc.mu.Lock()
	if fc.probes == nil {
		fc.probes = make(map[string]probeEntry)
	}
	if fc.probes[key] != entry {
		fc.probes[key] = entry
		fc.dirty = true
		fc.gen++
	}
	fc.mu.Unlock()
}

// javaVersionProbeKey is the disk-cache key for the `java
// -version` output: the exe path plus the JDK release file's
// path+size+mtime when one resolves. The release file matters on
// Android, where the exe is the jvm-runner binary and the JDK
// tree behind it can be replaced without the runner changing —
// the release file moves with the JDK. Without a release file
// the key is the exe alone (the exe's own size+mtime validation
// in probe() still applies).
func javaVersionProbeKey(fs *services.FileService, javaExe string) string {
	key := "java-version:" + javaExe
	if home, err := fs.JavaHomeDir(); err == nil && home != "" {
		release := filepath.Join(home, "release")
		if info, err := os.Stat(release); err == nil {
			key += fmt.Sprintf("|release:%s:%d:%d", release, info.Size(), info.ModTime().UnixNano())
		}
	}
	return key
}

// CachedProbe runs a tool-version probe through the shared
// fingerprint cache: a size+mtime match on exePath serves the
// stored output with no spawn; a miss runs probe and stores a
// successful result. Only successes are cached — a failed probe
// behaves exactly like the uncached path and retries next build.
// fs may be nil (tests): the probe then always runs. The cache
// file belongs to ComputeFingerprint, which loads and saves it
// once per build; this helper loads and saves around its own
// update, so a probe recorded here is visible to the fingerprint
// pass that follows in the same build (and vice versa).
func CachedProbe(fs *services.FileService, key, exePath string, probe func() (string, bool)) (string, bool) {
	if fs == nil {
		return probe()
	}
	fc := loadFingerprintCache(fs)
	if v, ok := fc.probe(key, exePath); ok {
		return v, true
	}
	v, ok := probe()
	if ok {
		fc.storeProbe(key, exePath, v)
		fc.save()
	}
	return v, ok
}

// hashWorkerCount is the parallelism for fingerprint file hashing
// (item 12): hashing is CPU-bound (SHA-256) plus disk reads, so
// more workers than cores only contend — cap at 8 (the phone has
// 8 cores; the download pool uses the same 8).
func hashWorkerCount() int {
	n := runtime.NumCPU()
	if n < 1 {
		n = 1
	}
	if n > 8 {
		n = 8
	}
	return n
}

// hashResult is one file's hash from hashFilesParallel.
type hashResult struct {
	sha string
	err error
}

// hashFilesParallel hashes paths with hashWorkerCount workers and
// returns one result per path in INPUT order, so the caller writes
// the fingerprint lines in the same order as the old sequential
// code and the fingerprint is byte-identical — only the
// computation order changes. The caller reports errors in input
// order (first error wins), so error messages stay deterministic.
func hashFilesParallel(paths []string, hash func(path string) (string, error)) []hashResult {
	results := make([]hashResult, len(paths))
	if len(paths) == 0 {
		return results
	}
	workers := hashWorkerCount()
	if workers > len(paths) {
		workers = len(paths)
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				sha, err := hash(paths[i])
				results[i] = hashResult{sha: sha, err: err}
			}
		}()
	}
	for i := range paths {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return results
}

// VerifyLastBuildAix checks that the .aix recorded in st is still on
// disk and still the file that build produced. It returns false with a
// reason when the file is missing, the wrong size, or the wrong hash —
// in which case the build must run again instead of skipping.
func VerifyLastBuildAix(st *LastBuild) (bool, string) {
	if st == nil || st.AixFile == "" {
		return false, "no recorded .aix file"
	}
	size, sha, err := HashFile(st.AixFile)
	if err != nil {
		return false, fmt.Sprintf("recorded .aix %s is not readable: %v", st.AixFile, err)
	}
	// A record with neither size nor hash cannot prove the file on
	// disk is the one this build produced — it verifies ANY file at
	// that path. Fail it instead of trusting it.
	if st.AixSize == 0 && st.AixSHA256 == "" {
		return false, fmt.Sprintf("recorded .aix %s has no recorded size or hash — cannot verify it is still this build's output", st.AixFile)
	}
	if st.AixSize != 0 && size != st.AixSize {
		return false, fmt.Sprintf("recorded .aix %s changed size (%d, expected %d)", st.AixFile, size, st.AixSize)
	}
	if st.AixSHA256 != "" && sha != st.AixSHA256 {
		return false, fmt.Sprintf("recorded .aix %s changed content (hash mismatch)", st.AixFile)
	}
	return true, ""
}

// AixFileInProject reports whether the .aix recorded in st lives
// under projectDir — the trust boundary for a copied project
// (A8R8-03). last-build.json records the .aix as an absolute path,
// so copying a project directory (cp -r, zip, file manager) copies
// the record still pointing at the original project's out/.
// The copy's inputs are byte-identical, so without this check the
// fingerprint matches, VerifyLastBuildAix happily hashes the
// OTHER project's .aix, and the copy's first build "succeeds"
// without compiling anything — reporting a foreign file as its
// output. A record pointing outside this project is stale: the
// build must run for real. A relative recorded path reads as
// relative to the project dir (the only sane reading — the record
// is written by a build run in the project); a nil record, an
// empty path or an empty project dir is not in any project.
func AixFileInProject(st *LastBuild, projectDir string) bool {
	if st == nil || st.AixFile == "" || projectDir == "" {
		return false
	}
	absProj, err := filepath.Abs(projectDir)
	if err != nil {
		return false
	}
	absAix := st.AixFile
	if !filepath.IsAbs(absAix) {
		absAix = filepath.Join(absProj, absAix)
	}
	absAix = filepath.Clean(absAix)
	rel, err := filepath.Rel(absProj, absAix)
	if err != nil {
		return false
	}
	// Rel is ".." or starts with "../" exactly when the file
	// escapes the project dir. A plain prefix check would be
	// fooled by a sibling named "<project>2" ("/proj2/out/x.aix"
	// starts with "/proj"), so the Rel form is the check.
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// VerifyLastBuildAixForProject is VerifyLastBuildAix plus the
// project-boundary check (A8R8-03): a record whose .aix lives
// outside projectDir fails verification even when the file on
// disk still matches the recorded size and hash — it is another
// project's output, not this build's.
func VerifyLastBuildAixForProject(st *LastBuild, projectDir string) (bool, string) {
	if !AixFileInProject(st, projectDir) {
		return false, "recorded .aix is outside this project"
	}
	return VerifyLastBuildAix(st)
}

func lastBuildPath(fs *services.FileService) string {
	return filepath.Join(fs.BuildDir(), "last-build.json")
}

// ReadLastBuild returns the stored state of the last successful build, or
// nil when no build has been recorded yet (fresh project, or after clean).
func ReadLastBuild(fs *services.FileService) (*LastBuild, error) {
	data, err := os.ReadFile(lastBuildPath(fs))
	if err != nil {
		return nil, err
	}
	var st LastBuild
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// WriteLastBuild stores the state of a successful build. Best-effort: a
// failure here must never fail the build itself.
func WriteLastBuild(fs *services.FileService, st LastBuild) error {
	if err := os.MkdirAll(fs.BuildDir(), 0755); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	// Atomic write (tmp + rename, as LocalRepository.Save does): a
	// crash mid-write must never leave a torn last-build.json.
	// Unpredictable temp name (os.CreateTemp, O_EXCL): the old
	// PID+timestamp name was guessable, and os.WriteFile follows a
	// pre-planted symlink at that name.
	path := lastBuildPath(fs)
	tmpFile, err := os.CreateTemp(filepath.Dir(path), ".aixfy-save-*")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		tmpFile.Close()
		os.Remove(tmp)
		return err
	}
	// Flush the record to disk before the rename: without a sync
	// the state can sit in the page cache only, and a crash after
	// a successful build loses the proof that build happened —
	// the next build then rebuilds from scratch for no reason.
	// Same tmp.Sync()-before-Close as the atomic copies in
	// pkg/utils (copyFile, ExtractAixAssets).
	if err := tmpFile.Sync(); err != nil {
		tmpFile.Close()
		os.Remove(tmp)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	// CreateTemp makes the temp file 0600; without a chmod the
	// renamed state file ends up 0600. Preserve the mode the
	// file already had, or 0644 for a new file.
	mode := os.FileMode(0644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// FingerprintOptions are the build flags that change the output. They are
// part of the fingerprint so e.g. `aixfy build` followed by
// `aixfy build --optimize` is not wrongly skipped.
type FingerprintOptions struct {
	Debug       bool
	Proguard    bool
	R8          bool
	ZipOptimize bool
	R8Dex       bool
	Blocks      bool
	// Docs is the --docs flag: docs/block images are extra
	// outputs, so asking for them after a plain build must not
	// be skipped.
	Docs bool
	// KeepManifest is deliberately NOT fingerprinted: the
	// --keep-manifest flag is a deprecated no-op (manifest
	// classes are always kept), so toggling it must not force a
	// rebuild (P2-08).
	Kt           bool
	VersionedAix bool
	// Alphabetical is the -a/--alphabetical build flag: it reorders
	// the blocks in components.json, so it changes the output.
	Alphabetical bool
	MinSdk       int
	// NDKVersion, CMakeVersion and StripVersion are the versions
	// of the native toolchain the build would use (D-P2-3): the
	// NDK's Pkg.Revision, cmake's --version first line and the
	// strip tool's --version first line, as resolved by the build
	// (pkg/commands). A toolchain change recompiles or restrips
	// the .so files, so it must invalidate the incremental-build
	// skip exactly like a tool-jar change does. Empty means the
	// tool was not found — skipped, not an error, like a missing
	// tool jar.
	NDKVersion   string
	CMakeVersion string
	StripVersion string
	// AidlVersion is the build-tools version of the `aidl` tool
	// the build would use (R2-B5): the version directory under
	// build-tools/ (e.g. "36.0.0"), as resolved by the build
	// (pkg/commands aidlToolVersion). A build-tools upgrade can
	// change the generated Stub while every project input stays
	// identical, so it must invalidate the skip exactly like the
	// native toolchain versions above. Empty means no aidl was
	// found (or it came from PATH / a bundle with no versioned
	// parent dir) — skipped, not an error.
	AidlVersion string
	// Memo, when non-nil, shares the per-build constants across
	// the two ComputeFingerprint calls of one build (pre-build
	// and post-build): the `java -version` output and a remote
	// license URL's content. Neither can change mid-build, but
	// recomputing them costs a JVM spawn and an HTTP fetch on
	// every call — on the phone the probe alone is a cold JVM
	// start through the jvm-runner. One memo per build (the
	// build creates it and passes it both times); nil means no
	// memoization, so direct callers keep the old behavior — a
	// shared memo must never outlive its build, or a changed
	// remote license would stop invalidating the skip.
	Memo *FingerprintMemo
	// GradleLauncherUnused, when true, tells the fingerprint the
	// Gradle resolver cannot run in this build (a non-Gradle
	// resolver, Android, no remote roots, or only bundled
	// roots — resolved by the build, which owns the sync
	// routing), so the 140 MB launcher jar is not hashed: it
	// cannot change the output of a build that never executes
	// it. False (the zero value) hashes it whenever the
	// resolver is gradle/empty, exactly as before, so a caller
	// that does not compute the routing keeps the old shape.
	GradleLauncherUnused bool
}

// FingerprintMemo carries the per-build constants
// ComputeFingerprint would otherwise recompute on every call:
// the `java -version` output (keyed by java exe path) and a
// remote license URL's content (keyed by URL, successes only —
// a failed fetch is retried next call, exactly like the
// unmemoized path). The JDK and the served license cannot change
// mid-build, so sharing them across the pre- and post-build
// calls is output-identical; the memo is deliberately NOT
// process-global, so a later build (or a test that edits the
// served license) still sees fresh values.
type FingerprintMemo struct {
	mu           sync.Mutex
	javaVersions map[string]javaVersionEntry
	licenses     map[string]*licenseFetch
	// fc is the build's one fingerprint-cache object, loaded on
	// first use and shared by every consumer of the build: the
	// tool-version probes before the fingerprint, both
	// ComputeFingerprint calls, and the R8/strip/trim cache keys
	// (FileHashCache). The file is ~1 MB on a real install and
	// used to be parsed 4-6 times per build (each CachedProbe,
	// each fingerprint, each LoadFileHashCache). Save semantics
	// are unchanged: every consumer still saves after its use,
	// dirty-gated, so a probe recorded early is on disk before
	// the fingerprint pass exactly as when each loaded its own.
	fc *fingerprintCache
}

// licenseFetch is one in-flight (or finished) remote license
// fetch: PrefetchRemoteLicense starts it on a goroutine so the
// HTTP round-trip overlaps the rest of the fingerprint hashing
// instead of sitting serially in front of the skip decision
// (10s timeout on a slow network). The result is joined at the
// exact point the serial fetch used to run, so the fingerprint
// bytes — and the skip-on-error behaviour — are unchanged.
type licenseFetch struct {
	done chan struct{}
	data []byte
	err  error
}

// cache returns the memo's shared fingerprint cache, loading it
// on first use. fs is the build's file service; later calls pass
// the same one (one memo per build).
func (m *FingerprintMemo) cache(fs *services.FileService) *fingerprintCache {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fc == nil {
		m.fc = loadFingerprintCache(fs)
	}
	return m.fc
}

// FileHashCache returns a hash view over the memo's shared
// fingerprint cache: the R8/strip/trim cache keys read the same
// loaded object the fingerprint populated instead of re-parsing
// fingerprint-cache.json. Hashes computed through it land in the
// shared object and are saved by the next dirty-gated save (the
// post-build fingerprint at the latest).
func (m *FingerprintMemo) FileHashCache(fs *services.FileService) *FileHashCache {
	return &FileHashCache{fc: m.cache(fs)}
}

// CachedProbe is CachedProbe through the memo's shared cache
// object: the tool-version probes that run before the
// fingerprint (CMake/strip) no longer load+save the whole cache
// file around themselves. The save still runs after a recorded
// probe, dirty-gated, exactly like the free function.
func (m *FingerprintMemo) CachedProbe(fs *services.FileService, key, exePath string, probe func() (string, bool)) (string, bool) {
	fc := m.cache(fs)
	if v, ok := fc.probe(key, exePath); ok {
		return v, true
	}
	v, ok := probe()
	if ok {
		fc.storeProbe(key, exePath, v)
		fc.save()
	}
	return v, ok
}

type javaVersionEntry struct {
	out string
	ok  bool
}

// JavaVersion returns the `java -version` output for exe, running
// the probe at most once per exe path for this memo's lifetime.
// The probe goes through ProcessRunner's capture form, not
// exec.Command directly: on Android `java` is the jvm-runner,
// and the runner's argv handling lives behind that funnel.
// Capped at a minute, like the unmemoized call site.
// Exported (S10): the build's getJavaMajorVersionE shares this
// probe instead of spawning a second JVM per build for the same
// version string.
func (m *FingerprintMemo) JavaVersion(javaExe string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.javaVersions == nil {
		m.javaVersions = make(map[string]javaVersionEntry)
	}
	if e, ok := m.javaVersions[javaExe]; ok {
		return e.out, e.ok
	}
	out, ok := "", false
	pr := &utils.ProcessRunner{Timeout: time.Minute}
	if res, err := pr.RunOutput(javaExe, []string{"-version"}, nil); err == nil {
		out, ok = res, true
	}
	m.javaVersions[javaExe] = javaVersionEntry{out: out, ok: ok}
	return out, ok
}

// SeedJavaVersion records a `java -version` output the caller
// already has (the fingerprint's disk probe cache, T6) so
// JavaVersion serves it without spawning: the build's
// getJavaMajorVersionE shares this memo, and a disk-cached
// fingerprint probe must not push the spawn into that caller
// instead. An existing entry wins — it came from a real probe
// this build.
func (m *FingerprintMemo) SeedJavaVersion(javaExe, out string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.javaVersions == nil {
		m.javaVersions = make(map[string]javaVersionEntry)
	}
	if _, ok := m.javaVersions[javaExe]; !ok {
		m.javaVersions[javaExe] = javaVersionEntry{out: out, ok: true}
	}
}

// PrefetchRemoteLicense starts fetching a `license:` URL in the
// background so the fetch overlaps whatever the caller does next
// (the build starts it before the toolchain discovery and the
// fingerprint hashing). A no-op for a non-URL license or a URL
// already fetching/fetched in this memo. The fetched content is
// still this build's fresh copy — no TTL, no disk cache — so a
// changed remote license invalidates the skip on the very next
// build exactly as the serial fetch did; only the waiting moved.
func (m *FingerprintMemo) PrefetchRemoteLicense(url string) {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return
	}
	m.licenseFetchFor(url)
}

// licenseFetchFor returns the fetch for url, starting it on a
// goroutine when this memo has not seen the URL yet. The memo
// lock is never held across the fetch itself.
func (m *FingerprintMemo) licenseFetchFor(url string) *licenseFetch {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.licenses == nil {
		m.licenses = make(map[string]*licenseFetch)
	}
	if f, ok := m.licenses[url]; ok {
		return f
	}
	f := &licenseFetch{done: make(chan struct{})}
	m.licenses[url] = f
	go func() {
		f.data, f.err = fetchRemoteLicense(url)
		close(f.done)
	}()
	return f
}

// remoteLicense returns a `license:` URL's content, joining the
// (possibly prefetched) fetch for this memo's lifetime. Only
// successes are kept: a failed fetch is dropped from the memo so
// the next call retries, exactly like the unmemoized path.
func (m *FingerprintMemo) remoteLicense(url string) ([]byte, error) {
	f := m.licenseFetchFor(url)
	<-f.done
	if f.err != nil {
		m.mu.Lock()
		if m.licenses[url] == f {
			delete(m.licenses, url)
		}
		m.mu.Unlock()
		return nil, f.err
	}
	return f.data, nil
}

// ComputeFingerprint hashes everything that determines the .aix content:
//
//   - aixfy.yml (config: version, dependencies, flags, relocate, ...)
//   - src/** (extension sources), assets/**, res/**, cpp/**
//     (C/C++ sources + CMakeLists.txt), deps/** (local dependencies)
//   - the app_assets files (their contents, like the xmls files)
//   - .AIXFY/last_sync.json (which remote versions were resolved —
//     covers version ranges resolving to a new release without any
//     aixfy.yml change)
//   - the license file (it is copied into the .aix — a `license:`
//     URL's served content is hashed too, so a changed remote
//     license invalidates the skip), SOURCE_DATE_EPOCH
//     (it pins every artifact timestamp), the tool jars (processor,
//     desugarer, R8, relocator) and the JDK (`java -version`)
//   - the native toolchain versions (NDK, CMake, strip — see
//     FingerprintOptions): a toolchain change recompiles or
//     restrips the .so files staged into the .aix
//   - android.jar (the compile SDK) and the provided App Inventor
//     runtime jars (AndroidRuntime.jar and friends): they are compiled
//     and linked into every .aix, so swapping one under the build
//     must invalidate the cache
//   - the cached remote artifacts named in last_sync.json: the sync
//     file records only coordinates, so a jar whose bytes changed
//     under the same coordinate is hashed from the cache box files
//   - .AIXFY/build/jetified.json (jetification state, whose files live
//     in the shared cache, outside the hashed trees)
//   - the build flags (see FingerprintOptions) and the config knobs
//     that change the output
//   - the aixfy binary itself (a tool update invalidates the cache)
//
// The result is a hex SHA-256 string. Missing optional inputs (no assets
// dir, no local deps, no sync file yet) are skipped, not errors.
// desugarMayRun reports whether the bundled desugarer can run in
// this build: both of its call sites (extension sources, build.go,
// and repacked AARs, aarrename.go) require cfg.Desugar and min_sdk
// < 24 — at API 24+ lambdas and default methods are native and D8
// desugars at dex time. A nil config hashes conservatively (the
// old behaviour).
func desugarMayRun(cfg *config.Config) bool {
	if cfg == nil {
		return true
	}
	return cfg.Desugar && cfg.MinSDK < 24
}

// kotlinMayRun reports whether the AixfyC compiler jar can affect
// this build: kotlinc runs only when .kt sources exist (compile()
// gates on len(ktFiles) > 0, even with no `kotlin:` key — R2-B4),
// so the jar matters when the config enables Kotlin or the source
// tree holds a .kt file. The probe uses the same sourcewalk the
// build's source listing uses, so the two can never disagree
// about which files exist. A nil config, a missing src dir, or a
// walk error hashes conservatively.
func kotlinMayRun(cfg *config.Config, fs *services.FileService) bool {
	if cfg == nil {
		return true
	}
	if cfg.Kotlin.Enabled {
		return true
	}
	return srcHasExtension(fs, ".kt")
}

var errSourceFound = errors.New("source file found")

// srcHasExtension reports whether the source tree holds a file
// with the given extension (case-insensitive, like listSourceFiles).
// A walk error returns true: hash conservatively — the build fails
// loudly on an unreadable tree anyway.
func srcHasExtension(fs *services.FileService, ext string) bool {
	found := false
	err := sourcewalk.WalkSources(fs.SrcDir(), func(logicalPath string) error {
		if strings.EqualFold(filepath.Ext(logicalPath), ext) {
			found = true
			return errSourceFound
		}
		return nil
	})
	if err != nil && !errors.Is(err, errSourceFound) {
		return true
	}
	return found
}

func ComputeFingerprint(fs *services.FileService, cfg *config.Config, opts FingerprintOptions) (string, error) {
	h := sha256.New()
	write := func(label string, data []byte) {
		fmt.Fprintf(h, "%s:%x\n", label, sha256.Sum256(data))
	}

	// Per-file content-hash cache (see fingerprintCache): the
	// tool-tree and runtime-tree hashing below is the slowest
	// part of the fingerprint (1.4-2.8s), and those files
	// almost never change. Saved at the end even on an early
	// error return — the entries hashed so far are still valid.
	// With a memo (one build) the cache object is the build's
	// shared one — already loaded by the tool-version probes,
	// reused by the post-build fingerprint and the shrinker
	// cache keys. Without one, load a private copy as before.
	// Either way the deferred save is dirty-gated.
	var fc *fingerprintCache
	if opts.Memo != nil {
		fc = opts.Memo.cache(fs)
		// Start the remote license fetch now so it overlaps
		// the hashing below; it is joined at the license
		// section, where the serial fetch used to run.
		if cfg != nil {
			opts.Memo.PrefetchRemoteLicense(cfg.License)
		}
	} else {
		fc = loadFingerprintCache(fs)
	}
	defer fc.save()

	// Config file.
	cfgBytes, err := os.ReadFile(fs.ConfigFile())
	if err != nil {
		return "", err
	}
	write("aixfy.yml", cfgBytes)

	// Source tree, assets, local dependencies: relative path + content hash.
	for _, dir := range []string{fs.SrcDir(), filepath.Join(fs.Cwd, "assets"), fs.LocalDepsDir()} {
		if err := hashDirCached(h, dir, fc); err != nil {
			return "", err
		}
	}

	// Resolved remote versions (last sync).
	if syncBytes, err := os.ReadFile(filepath.Join(fs.DotAIXFYDir(), "last_sync.json")); err == nil {
		write("last_sync.json", syncBytes)
	}

	// The runtime jars: android.jar (the compile SDK) and the
	// provided App Inventor runtime jars (AndroidRuntime.jar and
	// friends) are compiled and linked into every .aix, but neither
	// was hashed — swapping one under the build (a manual tool-tree
	// update, a changed cached jar) left the fingerprint unchanged
	// and the next build skipped as "up to date" with a stale .aix.
	// Hash the whole trees; a missing dir is skipped, not an error
	// (a fresh install resolves them later, and the build fails
	// loudly then if they are really absent).
	// New-layout names first (platform/android-36, runtime); the
	// old names (android, appinventor) are the fallback for an
	// unmigrated install — ResolveFilePath already translates the
	// new names to the old ones, but listing both is harmless and
	// covers an old tree whose shape the translation misses. The
	// old names alone used to be listed here, which resolved to
	// nothing on a new-layout install and silently skipped both
	// trees.
	for _, dir := range []string{"platform/android-36", "runtime", "android", "appinventor"} {
		if path, err := fs.ResolveFilePath(dir); err == nil {
			if err := hashDirCached(h, path, fc); err != nil {
				return "", err
			}
		}
	}

	// The cached remote artifacts: last_sync.json records only the
	// coordinates, not the jar contents, so a jar whose bytes
	// changed under the same coordinate (a re-download, a hand-edited
	// cache) left the fingerprint unchanged. Hash the artifact file
	// of every entry in the project's resolved-deps box
	// (.AIXFY/deps.json — roots plus transitives) and of every
	// last_sync-named coordinate in the shared cache boxes (where
	// provided dependencies live). A missing box, an unreadable
	// entry or a missing file is skipped: the build re-syncs or
	// fails loudly before a stale fingerprint could be reused.
	hashCachedArtifacts(h, fs, fc)

	// The license file: editing it changes the .aix (it is copied
	// into aiwebres/LICENSE), so it must invalidate the cache. A
	// `license:` URL is fetched and its served content hashed the
	// same way (D-P2-3): the URL itself is already covered by the
	// aixfy.yml bytes, but a changed remote license used to leave
	// the fingerprint untouched. An unreachable URL or a fetch
	// error is skipped, not an error — same rule as an unreadable
	// local license file (the build validates the license up front
	// and fails loudly before a stale fingerprint could be reused
	// for a local file; a remote license never lands in the .aix,
	// so a failed fetch cannot certify a stale one).
	if cfg != nil && cfg.License != "" {
		if strings.HasPrefix(cfg.License, "http://") || strings.HasPrefix(cfg.License, "https://") {
			// With a memo (one build's two calls) the fetch runs
			// once per URL; without one it runs every call, as
			// before — a changed remote license must still
			// invalidate the skip on the next build.
			fetch := fetchRemoteLicense
			if opts.Memo != nil {
				fetch = opts.Memo.remoteLicense
			}
			if data, err := fetch(cfg.License); err == nil {
				write("license", data)
			}
		} else if data, err := os.ReadFile(filepath.Join(fs.Cwd, cfg.License)); err == nil {
			write("license", data)
		}
	}

	// The xmls files: editing one changes the .aix — its content is
	// embedded in component_build_infos.json and a copy is staged
	// into the .aix — so their contents must invalidate the cache,
	// not just the aixfy.yml bytes listing them. The entries are
	// project-relative paths (see commands.ValidateXmls); an
	// unreadable or escaping entry is skipped here — the build
	// validates xmls up front and fails loudly before a stale
	// fingerprint could be reused.
	if cfg != nil {
		for _, x := range cfg.Xmls {
			rel := filepath.ToSlash(filepath.Clean(x))
			if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "/") {
				continue
			}
			if data, err := os.ReadFile(filepath.Join(fs.Cwd, filepath.FromSlash(rel))); err == nil {
				write("xml:"+rel, data)
			}
		}
	}

	// The res/ directory: editing a file changes the .aix — its
	// XML contents are embedded in component_build_infos.json and
	// every file is staged into the .aix — so the whole directory
	// must invalidate the cache, not just the aixfy.yml bytes. A
	// missing res/ dir is skipped, not an error.
	if err := hashDirCached(h, filepath.Join(fs.Cwd, "res"), fc); err != nil {
		return "", err
	}

	// The cpp/ directory: editing a C/C++ source or the
	// CMakeLists.txt changes the compiled .so files staged into
	// the .aix — so the whole directory must invalidate the
	// cache, not just the aixfy.yml bytes. A missing cpp/ dir is
	// skipped, not an error (most projects have no native code).
	if err := hashDirCached(h, filepath.Join(fs.Cwd, "cpp"), fc); err != nil {
		return "", err
	}

	// The app_assets files: editing one changes the .aix — the
	// file is staged into the .aix and its name is declared in
	// the metadata JSONs — so their contents must invalidate the
	// cache, not just the aixfy.yml bytes listing them. The entries
	// are project-relative paths (see commands.ValidateAppAssets);
	// an unreadable or escaping entry is skipped here — the build
	// validates app_assets up front and fails loudly before a stale
	// fingerprint could be reused.
	if cfg != nil {
		for _, a := range cfg.AppAssets {
			rel := filepath.ToSlash(filepath.Clean(a))
			if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "/") {
				continue
			}
			if data, err := os.ReadFile(filepath.Join(fs.Cwd, filepath.FromSlash(rel))); err == nil {
				write("app_asset:"+rel, data)
			}
		}
	}

	// The native .so files: editing one changes the .aix — the
	// file is staged into the .aix at files/<abi>/ and stripped in
	// place — so their contents must invalidate the cache, not
	// just the aixfy.yml bytes listing them. Same skip rule as
	// app_assets above: the build validates native up front and
	// fails loudly before a stale fingerprint could be reused.
	if cfg != nil && cfg.Native != nil {
		for _, entry := range cfg.Native.JniLibs {
			rel := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(entry, "\\", "/")))
			if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "/") {
				continue
			}
			if data, err := os.ReadFile(filepath.Join(fs.Cwd, filepath.FromSlash(rel))); err == nil {
				write("native:"+rel, data)
			}
		}
	}

	// SOURCE_DATE_EPOCH pins every artifact timestamp: same inputs
	// under a different epoch are a different build.
	fmt.Fprintf(h, "source_date_epoch:%s\n", os.Getenv("SOURCE_DATE_EPOCH"))

	// The tool jars: a rebuilt processor, desugarer, R8 (d8.jar),
	// relocator, Jetifier, ASM (R8 debug-attribute stripping,
	// obfuscate_strings, deannotate), rt.jar (the desugar
	// bootclasspath fallback) or Gradle launcher changes the
	// output even when every project input is identical. Missing
	// jars are skipped, not errors — a fresh install may not have
	// them yet when the fingerprint is first computed.
	// d8.jar is NOT in this list: it lives under optimizers/r8/
	// in the new layout (tools/ in the old one) and is hashed
	// separately below.
	// Three jars are gated, not hashed unconditionally — each is
	// ~30–140 MB of cold hashing, and each can only change the
	// output when its tool runs (S9): the desugarer jar + rt.jar
	// only when the desugarer can run, the Gradle launcher only
	// when the Gradle resolver runs, the Kotlin/Xtend compiler
	// jars only when that language can compile (see below). A
	// gate change is a fingerprint-shape change: the first build
	// after this upgrade rebuilds once, then skips normally.
	// The single tool jars below are collected as hash jobs and
	// hashed in parallel, then written in the exact order the
	// old serial code wrote them — the fingerprint bytes are
	// unchanged, only the cold-cache wall clock moves (the
	// gated jars are 21-140 MB each; serial SHA-256 of the set
	// was most of a fresh install's 1.3-2.0s fingerprint).
	type toolHashJob struct{ label, path string }
	var toolJobs []toolHashJob
	hashToolJar := func(jar string) {
		if path, err := fs.ResolveFilePath("tools", jar); err == nil {
			toolJobs = append(toolJobs, toolHashJob{jar, path})
		}
	}
	for _, jar := range []string{"aixfy-processor.jar", "aixfy-relocator.jar", "jetifier.jar", "asm-9.11.1.jar"} {
		hashToolJar(jar)
	}
	// The desugarer jar and its bootclasspath rt.jar reach the
	// output only through the desugarer (see desugarMayRun). Note
	// the gate is the desugar condition, NOT the JDK layout: on
	// JDK 17 desugarBootclasspath still falls back to the bundled
	// rt.jar whenever the desugarer runs (jmods is only the
	// default it overrides), so "JDK 17 has jmods" alone would
	// wrongly skip a jar the build actually uses.
	if desugarMayRun(cfg) {
		hashToolJar("aixfy-desugar.jar")
		hashToolJar("rt.jar")
	}
	// The Gradle launcher executes only when the Gradle resolver
	// runs. A --maven build — and Android, whose default resolver
	// is maven — never touches the 140 MB jar, so hashing it
	// there is pure cold-build cost. An empty resolver hashes
	// conservatively: the desktop default is gradle. The build
	// additionally sets GradleLauncherUnused when the sync
	// routing cannot reach Gradle at all (no remote roots, or
	// only bundled roots resolving offline) — the default
	// new-project shape on every OS.
	if !opts.GradleLauncherUnused && (cfg == nil || cfg.Resolver == "gradle" || cfg.Resolver == "") {
		hashToolJar(services.GradleLauncherJar)
	}
	// The precompiled tool classes (tools/deannotate/,
	// tools/strip-debug/, tools/obfuscate-strings/, built by
	// scripts/build-deannotate-class.sh,
	// scripts/build-strip-debug-class.sh and
	// scripts/build-obfuscate-strings-class.sh): hash EVERY .class
	// file in each directory, not just the main class — each tool
	// ships inner classes that also execute (Deannotate$1,
	// StripDebug$1/$2, ObfuscateStrings$ObfuscatingVisitor), and a
	// rebuild that changes only an inner class's bytes used to
	// leave the fingerprint untouched, so an incremental build
	// skipped on the previous good .aix once (A2-L1; the FIMP-3
	// fix covered only the main class). A rebuilt class changes
	// the shipped jar while every project input stays identical,
	// so every class file must invalidate the incremental skip
	// like every other tool jar above. Missing dirs are skipped,
	// not errors: the build falls back to the source launch when
	// the class is absent. The per-file line keeps the old shape
	// (tool:<dir>/<file>:<sha>), so only the new inner-class
	// lines invalidate a stored fingerprint once.
	for _, dir := range []string{"deannotate", "strip-debug", "obfuscate-strings"} {
		if dirPath, err := fs.ResolveFilePath("tools", dir); err == nil {
			if entries, err := os.ReadDir(dirPath); err == nil {
				for _, e := range entries {
					if e.IsDir() || !strings.HasSuffix(e.Name(), ".class") {
						continue
					}
					toolJobs = append(toolJobs, toolHashJob{dir + "/" + e.Name(), filepath.Join(dirPath, e.Name())})
				}
			}
		}
	}
	// R8/D8: optimizers/r8/d8.jar in the new layout, tools/d8.jar
	// in the old one. ResolveFilePath translates the new name to
	// the old one, so the first lookup covers both; the explicit
	// tools/ fallback covers an old tree whose shape the
	// translation misses. A tools/d8.jar lookup alone used to be
	// here, which resolved to nothing on a new-layout install.
	if path, err := fs.ResolveFilePath("optimizers", "r8", "d8.jar"); err == nil {
		toolJobs = append(toolJobs, toolHashJob{"d8.jar", path})
	} else if path, err := fs.ResolveFilePath("tools", "d8.jar"); err == nil {
		toolJobs = append(toolJobs, toolHashJob{"d8.jar", path})
	}
	// The Kotlin compiler (AixfyC driver jar) is a tool jar too: a
	// compiler update changes the compiled classes. Try the
	// versioned name first, then the unversioned fallback name.
	// The lookup is under compilers/ (new layout); ResolveFilePath
	// translates it to the old top-level kotlin-compiler/ name.
	// A bare "kotlin-compiler" lookup used to be here, which
	// resolved to nothing on a new-layout install.
	// Gated (S9): AixfyC runs only when .kt sources are compiled
	// (see kotlinMayRun) — a Java/Xtend project never executes
	// the 70 MB jar, so a rebuilt one must not invalidate its
	// fingerprint.
	if kotlinMayRun(cfg, fs) {
		for _, name := range []string{"kotlin-compiler-" + services.KotlinEngineVersion + ".jar", "kotlin-compiler.jar"} {
			if path, err := fs.ResolveFilePath("compilers", "kotlin-compiler", name); err == nil {
				toolJobs = append(toolJobs, toolHashJob{name, path})
				break
			}
		}
		// The unsigned JetBrains engine jars beside the driver
		// (split layout): an engine-only update changes the
		// compiled classes exactly like a driver update, so each
		// one is a tool jar in the fingerprint too. Absent on a
		// legacy fat-jar install — skipped, like any missing tool.
		for _, name := range services.KotlinEngineJarNames() {
			if path, err := fs.ResolveFilePath("compilers", "kotlin-compiler", "engine", name); err == nil {
				toolJobs = append(toolJobs, toolHashJob{name, path})
			}
		}
	}
	// The Xtend compiler (AixfyXtend driver jar) is a tool jar too:
	// the same reasoning as the Kotlin compiler above. Same
	// versioned-then-unversioned lookup as AixfyXtendJar.
	// Gated (S9): the driver runs only when `xtend: true` — the
	// build fails loudly on .xtend files without it, so a
	// non-Xtend project never executes the 29 MB jar.
	if cfg == nil || cfg.Xtend {
		for _, name := range []string{"aixfy-xtend-compiler-" + services.XtendVersion + ".jar", "aixfy-xtend-compiler.jar"} {
			if path, err := fs.ResolveFilePath("compilers", "xtend-compiler", name); err == nil {
				toolJobs = append(toolJobs, toolHashJob{name, path})
				break
			}
		}
		// The unsigned Eclipse engine jar beside the driver
		// (split layout): an engine-only update changes the
		// generated Java exactly like a driver update. Absent on
		// a legacy fat-jar install — skipped, like any missing tool.
		if path, err := fs.ResolveFilePath("compilers", "xtend-compiler", services.XtendEngineJarName); err == nil {
			toolJobs = append(toolJobs, toolHashJob{services.XtendEngineJarName, path})
		}
	}
	// Flush the collected single-jar jobs: hashed in parallel,
	// written in collection order (the old serial order), an
	// unreadable jar skipped exactly as before.
	{
		paths := make([]string, len(toolJobs))
		for i, job := range toolJobs {
			paths[i] = job.path
		}
		results := hashFilesParallel(paths, func(path string) (string, error) {
			_, sha, err := fc.hashFile(path)
			return sha, err
		})
		for i, job := range toolJobs {
			if results[i].err == nil {
				fmt.Fprintf(h, "tool:%s:%s\n", job.label, results[i].sha)
			}
		}
	}
	// ProGuard is a tool jar too (PgJars runs every jar under
	// optimizers/proguard/): swapping it changed the shrunk
	// output while the fingerprint stayed put, so a --proguard
	// build skipped as "up to date" on the old shrinker's output.
	// Fallback is the legacy tools/proguard.jar, mirroring PgJars.
	// Gated like the other shrinker/language jars (2026-12-17):
	// ProGuard can only change the output when it runs — the
	// --proguard flag or `proguard: true` in aixfy.yml (the same
	// selection build.go makes) — so plain/R8 builds no longer
	// stat its whole dir every fingerprint.
	proguardMayRun := opts.Proguard || (cfg != nil && cfg.Proguard != nil && *cfg.Proguard)
	if proguardMayRun {
		if !hashToolJarDir(h, fs, fc, "proguard", "optimizers", "proguard") {
			if path, err := fs.ResolveFilePath("tools", "proguard.jar"); err == nil {
				if _, sha, err := fc.hashFile(path); err == nil {
					fmt.Fprintf(h, "tool:proguard.jar:%s\n", sha)
				}
			}
		}
	}
	// The stock kotlinc distribution (compilers/kotlinc/<ver>/lib)
	// is what the KaptCli fallback compiles with when the AixfyC
	// driver jar is absent: a swapped distribution changed the
	// compiled classes while the fingerprint stayed put. The
	// version is the project's pinned Kotlin version, defaulting
	// to the engine default — the same version getKotlinLibDir
	// resolves.
	// Deliberately NOT gated on Kotlin like AixfyC above (S9):
	// the dir is only 1.8 MB, and its kotlin-stdlib.jar feeds the
	// merge fallback for Java projects whose dependencies
	// reference kotlin/* (mergeKotlinRuntime, A8R4-01) — a gate
	// on .kt sources would miss exactly that shape.
	ktVer := utils.DefaultKtVersion
	if cfg != nil && cfg.Kotlin.CompilerVersion != "" {
		ktVer = cfg.Kotlin.CompilerVersion
	}
	hashToolJarDir(h, fs, fc, "kotlinc", "compilers", "kotlinc", ktVer, "lib")

	// The JDK: same sources, different javac, different classes.
	// Hash the `java -version` output (it names the exact
	// runtime); on failure the fingerprint simply omits it. The
	// probe goes through ProcessRunner's capture form, not
	// exec.Command directly: on Android `java` is the jvm-runner,
	// and the runner's argv handling lives behind that funnel.
	// The probe is capped at a minute: it should answer in well
	// under a second, and the ProcessRunner default (30 minutes)
	// would stall the build on a hung runner. With a memo (one
	// build's two calls) the probe runs once per java exe.
	// Across builds the output is disk-cached in the fingerprint
	// cache (T6, the unbuilt half of S10): keyed by the exe's
	// size+mtime plus the JDK release file's identity, so a
	// repeat build spawns no JVM for the fingerprint at all —
	// the hashed bytes are the exact probe output either way,
	// so the fingerprint itself does not change shape. A disk
	// hit seeds the memo, or getJavaMajorVersionE would spawn
	// the probe the fingerprint just avoided.
	if javaExe := fs.JavaExe(); javaExe != "" {
		probeKey := javaVersionProbeKey(fs, javaExe)
		if out, ok := fc.probe(probeKey, javaExe); ok {
			write("jdk", []byte(out))
			if opts.Memo != nil {
				opts.Memo.SeedJavaVersion(javaExe, out)
			}
		} else if opts.Memo != nil {
			if out, ok := opts.Memo.JavaVersion(javaExe); ok {
				write("jdk", []byte(out))
				fc.storeProbe(probeKey, javaExe, out)
			}
		} else {
			pr := &utils.ProcessRunner{Timeout: time.Minute}
			if out, err := pr.RunOutput(javaExe, []string{"-version"}, nil); err == nil {
				write("jdk", []byte(out))
				fc.storeProbe(probeKey, javaExe, out)
			}
		}
	}

	// The native toolchain versions (D-P2-3) plus the aidl
	// version (R2-B5): a different NDK recompiles the C/C++
	// sources, a different CMake reconfigures them, a different
	// strip tool restrips the staged .so files, and a different
	// build-tools aidl regenerates the AIDL Stubs — all four
	// change the .aix bytes while every project input stays
	// identical. The versions arrive through FingerprintOptions
	// (resolved by the build, which owns NDK / CMake / strip /
	// aidl discovery); an empty version means the tool was not
	// found and contributes nothing, like a missing tool jar. No
	// line at all when no toolchain was found, so a
	// toolchain-less build keeps its old fingerprint.
	if opts.NDKVersion != "" || opts.CMakeVersion != "" || opts.StripVersion != "" || opts.AidlVersion != "" {
		fmt.Fprintf(h, "toolchain: ndk=%s cmake=%s strip=%s aidl=%s\n", opts.NDKVersion, opts.CMakeVersion, opts.StripVersion, opts.AidlVersion)
	}

	// Jetification state (see jetify): a jetified dependency changes
	// the output, and the jetified files themselves live in the shared
	// cache, outside the hashed trees — so the marker file the jetify
	// command writes into the build dir stands in for them.
	if jetifiedBytes, err := os.ReadFile(filepath.Join(fs.BuildDir(), "jetified.json")); err == nil {
		write("jetified.json", jetifiedBytes)
	}

	// The staging dir (.AIXFY/build/raw — everything assemble()
	// zips into the .aix): a build killed mid-relocation once left
	// a stale `.AndroidRuntime.jar.relocated.*.tmp` in
	// raw/files/, and neither the sweep (there was none) nor the
	// fingerprint (it stopped at the inputs) noticed — the next
	// rebuild packed the 9 MB stray into the .aix, and the build
	// after that skipped as "up to date" because the fingerprint
	// still matched. Hash the staged files themselves, so any
	// unexpected change in the staging dir defeats the skip and
	// forces a rebuild (which sweeps the stray and repacks clean).
	// Scratch files are excluded from the hash: they are swept
	// before packaging and never ship, so a crash leftover must
	// not churn the fingerprint (see hashStagingDir).
	if err := hashStagingDir(h, fs.BuildRawDir()); err != nil {
		return "", err
	}

	// Build flags and config knobs that change the output.
	fmt.Fprintf(h, "flags: debug=%v proguard=%v r8=%v zipOptimize=%v r8Dex=%v blocks=%v docs=%v kt=%v versionedAix=%v alphabetical=%v minSdk=%d\n",
		opts.Debug, opts.Proguard, opts.R8, opts.ZipOptimize, opts.R8Dex,
		opts.Blocks, opts.Docs, opts.Kt, opts.VersionedAix, opts.Alphabetical, opts.MinSdk)
	if cfg != nil {
		fmt.Fprintf(h, "cfg: desugar=%v desugarSources=%v desugarDeps=%v desugarDex=%v relocate=%v javaHome=%q resolver=%q autoVersion=%v\n",
			cfg.Desugar, cfg.DesugarSources, cfg.DesugarDeps, cfg.DesugarDex,
			cfg.Relocate, cfg.JavaHome, cfg.Resolver, cfg.AutoVersion)
	}

	// The pipeline logic itself (see PipelineLogicVersion): a
	// logic change means a new build pipeline, but a mere binary
	// rebuild/update must not invalidate an unchanged project.
	fmt.Fprintf(h, "pipeline:%d\n", PipelineLogicVersion)

	return hex.EncodeToString(h.Sum(nil)), nil
}

// fetchRemoteLicense fetches a `license:` URL's content for the
// fingerprint (D-P2-3). Bounded: a 10s timeout and a 1 MiB cap, so
// a hung or huge response cannot stall or bloat the build — a
// license text is small. Any error (or a non-200 status) is
// returned so the caller can skip it, like an unreadable local
// license file.
func fetchRemoteLicense(url string) ([]byte, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("license URL %s returned %s", url, resp.Status)
	}
	const maxLicenseBytes = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxLicenseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxLicenseBytes {
		return nil, fmt.Errorf("license URL %s is larger than %d bytes", url, maxLicenseBytes)
	}
	return data, nil
}

// syncManifest is the coordinate list .AIXFY/last_sync.json records
// (same shape as commands.SyncMetadata, re-declared here because
// buildstate cannot import pkg/commands).
type syncManifest struct {
	Dependencies         []string `json:"dependencies"`
	SharedDeps           []string `json:"shared_deps"`
	ProvidedDependencies []string `json:"provided_dependencies"`
	CompileTime          []string `json:"compile_time"`
}

// cachedArtifact is the one field of a cache-box entry the fingerprint
// needs: the artifact file on disk. A box file is a JSON map from
// coordinate to artifact (see resolver.CacheBox).
type cachedArtifact struct {
	ArtifactFile string `json:"artifactFile"`
}

// loadCacheBox reads a cache-box JSON file into a coordinate ->
// artifact-file map. A missing or unreadable box is not an error:
// it simply contributes nothing.
func loadCacheBox(path string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var raw map[string]cachedArtifact
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	out := make(map[string]string, len(raw))
	for coord, art := range raw {
		if art.ArtifactFile != "" {
			out[coord] = art.ArtifactFile
		}
	}
	return out
}

// SharedCacheDir returns the shared dependency-cache directory: cache/
// next to the binary (portable install) or <home>/cache.
func SharedCacheDir(fs *services.FileService) string {
	return fs.SharedCacheDir()
}

// hashCachedArtifacts feeds the contents of the resolved remote
// artifacts into h. Every entry of the per-project deps box
// (.AIXFY/deps.json) is hashed — roots plus transitives — and every
// coordinate last_sync.json names is looked up in the shared cache
// boxes (provided dependencies live there, not in the project box).
// Box keys sometimes carry a packaging suffix (":aar"/":jar"), so a
// lookup tries the bare coordinate first, then the suffixed forms.
// The build-libs (dev-tools) box is hashed wholesale on top: it
// holds the toolchains `aixfy sync` fetches for the build itself —
// the Xtend batch-compiler engine tree (the fallback when the
// bundled AixfyXtend driver jar is absent), the Kotlin embeddable
// compiler, R8 — none of which last_sync.json names (it lists
// project dependencies only). A re-downloaded engine jar used to
// leave the fingerprint untouched (FIMP-3). Missing files are
// skipped, not errors.
func hashCachedArtifacts(h io.Writer, fs *services.FileService, fc *fingerprintCache) {
	var files []string
	seen := map[string]bool{}
	add := func(label, path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		files = append(files, label+"\x00"+path)
	}
	// Per-project box: every resolved artifact.
	if box := loadCacheBox(filepath.Join(fs.DotAIXFYDir(), utils.ExtensionDepsBoxName+".json")); len(box) > 0 {
		coords := make([]string, 0, len(box))
		for coord := range box {
			coords = append(coords, coord)
		}
		sort.Strings(coords)
		for _, coord := range coords {
			add(coord, box[coord])
		}
	}
	// Shared boxes, scoped to the coordinates last_sync.json names.
	var sync syncManifest
	if syncBytes, err := os.ReadFile(filepath.Join(fs.DotAIXFYDir(), "last_sync.json")); err == nil {
		_ = json.Unmarshal(syncBytes, &sync)
	}
	coords := append(append(append(append([]string{}, sync.Dependencies...), sync.SharedDeps...), sync.ProvidedDependencies...), sync.CompileTime...)
	if len(coords) > 0 {
		shared := map[string]string{}
		for _, name := range []string{utils.ProvidedDepsBoxName, utils.BuildLibsBoxName} {
			for coord, path := range loadCacheBox(filepath.Join(SharedCacheDir(fs), name+".json")) {
				shared[coord] = path
			}
		}
		sort.Strings(coords)
		for _, coord := range coords {
			for _, key := range []string{coord, coord + ":aar", coord + ":jar"} {
				if path, ok := shared[key]; ok {
					add(coord, path)
					break
				}
			}
		}
	}
	// The build-libs (dev-tools) box wholesale (FIMP-3): a changed
	// dev tool can change the output, and the cost of
	// over-invalidation here is one rebuild. Entries already added
	// above (same path) are deduped by add().
	for coord, path := range loadCacheBox(filepath.Join(SharedCacheDir(fs), utils.BuildLibsBoxName+".json")) {
		add(coord, path)
	}
	sort.Strings(files)
	// The files are hashed in parallel (item 12) and written in
	// the same sorted order as before, so the fingerprint is
	// byte-identical; an unreadable file is skipped exactly as
	// the old sequential loop skipped it.
	paths := make([]string, len(files))
	labels := make([]string, len(files))
	for i, f := range files {
		j := strings.IndexByte(f, 0)
		labels[i], paths[i] = f[:j], f[j+1:]
	}
	results := hashFilesParallel(paths, func(path string) (string, error) {
		_, sha, err := fc.hashFile(path)
		return sha, err
	})
	for i := range paths {
		if results[i].err == nil {
			fmt.Fprintf(h, "cache:%s:%s\n", labels[i], results[i].sha)
		}
	}
}

// hashStagingDir feeds every real file under the build staging dir
// (.AIXFY/build/raw) into h, sorted, as `staging:<rel>:<sha>` — the
// same shape as hashDir, but with its own label so a staged file can
// never collide with a same-named source, asset or local-dep file
// (hashDir writes all of those as `file:<rel>`).
//
// Scratch/temp files (see utils.IsBuildScratchFile) are skipped:
// they are swept before packaging and never ship, so a leftover
// from a killed build must not change the fingerprint — the sweep
// already removes it, and hashing it would only make the next
// build rebuild once for a file that is gone by then. A missing
// staging dir is not an error (fresh project, nothing staged yet).
// An unreadable real file IS an error, like hashDir: silently
// skipping it would certify a stale .aix as up to date.
func hashStagingDir(h io.Writer, dir string) error {
	if info, err := os.Stat(dir); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", dir)
	}
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && !utils.IsBuildScratchFile(d.Name()) {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(files)
	// Hashed in parallel (item 12), written in the same sorted
	// order as before, so the fingerprint is byte-identical; the
	// first error in walk order is reported, as before.
	results := hashFilesParallel(files, func(path string) (string, error) {
		_, sha, err := HashFile(path)
		return sha, err
	})
	for i, path := range files {
		if err := results[i].err; err != nil {
			return fmt.Errorf("failed to read %s for fingerprint: %w", path, err)
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			rel = path
		}
		fmt.Fprintf(h, "staging:%s:%s\n", filepath.ToSlash(rel), results[i].sha)
	}
	return nil
}

// hashDir feeds every regular file under dir (sorted, relative paths)
// into h. A missing directory is not an error. An unreadable entry or
// file IS an error: silently skipping it would certify a stale .aix as
// up to date. File contents hash through the fingerprint cache (nil
// cache = hash unconditionally, as the tests use).
func hashDir(h io.Writer, dir string) error {
	return hashDirCached(h, dir, nil)
}

// hashDirCached is hashDir with a per-file content-hash cache in
// front (see fingerprintCache): the runtime/platform trees hold
// thousands of files, and re-hashing them all on every build is
// the slowest part of the fingerprint.
//
// Symlinked directories are followed (D-P2-4): a symlinked src/
// subdirectory used to be handed to HashFile as a file, which failed
// with "is a directory" — so the fingerprint errored and the files
// inside the linked directory were never hashed at all. A symlink
// that points back at an ancestor directory (or a pair of links
// pointing at each other) is a cycle and fails loudly naming it,
// instead of looping forever: the walk tracks the canonical paths
// of the directories on the current stack, so the same directory
// reached through two different non-ancestor links is still hashed
// under both paths, only a true back-edge is rejected.
func hashDirCached(h io.Writer, dir string, fc *fingerprintCache) error {
	if info, err := os.Stat(dir); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", dir)
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("failed to resolve %s for fingerprint: %w", dir, err)
	}
	var files []string
	ancestors := map[string]bool{root: true}
	if err := collectHashDirFiles(dir, ancestors, &files); err != nil {
		return err
	}
	sort.Strings(files)
	// Hashed in parallel (item 12), written in the same sorted
	// order as before, so the fingerprint is byte-identical; the
	// first error in walk order is reported, as before.
	results := hashFilesParallel(files, func(path string) (string, error) {
		_, sha, err := fc.hashFile(path)
		return sha, err
	})
	for i, path := range files {
		if err := results[i].err; err != nil {
			return fmt.Errorf("failed to read %s for fingerprint: %w", path, err)
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			rel = path
		}
		fmt.Fprintf(h, "file:%s:%s\n", filepath.ToSlash(rel), results[i].sha)
	}
	return nil
}

// collectHashDirFiles appends every regular file under dir to files,
// descending into real subdirectories and symlinked directories alike.
// ancestors holds the canonical paths of the directories on the
// current walk stack; a directory whose canonical path is already on
// the stack is a symlink cycle and fails loudly.
// linkLoops walks a symlink chain by hand (at most 40 hops): a
// chain that revisits a path, or never terminates within the hop
// limit, loops back on itself. Used where the OS error alone
// cannot be trusted to name the loop (Windows has no ELOOP).
func linkLoops(path string) bool {
	seen := map[string]bool{}
	cur := path
	for i := 0; i < 40; i++ {
		if seen[cur] {
			return true
		}
		seen[cur] = true
		target, err := os.Readlink(cur)
		if err != nil {
			return false
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(cur), target)
		}
		cur = filepath.Clean(target)
	}
	return true
}

func collectHashDirFiles(dir string, ancestors map[string]bool, files *[]string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if e.IsDir() {
			canon, err := filepath.EvalSymlinks(path)
			if err != nil {
				return fmt.Errorf("failed to resolve %s for fingerprint: %w", path, err)
			}
			if ancestors[canon] {
				return fmt.Errorf("symlink cycle in %s: %s points back at an ancestor directory", dir, path)
			}
			ancestors[canon] = true
			err = collectHashDirFiles(path, ancestors, files)
			delete(ancestors, canon)
			if err != nil {
				return err
			}
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			fi, statErr := os.Stat(path)
			if statErr == nil && fi.IsDir() {
				canon, err := filepath.EvalSymlinks(path)
				if err != nil {
					// EvalSymlinks fails on a cycle (too many
					// levels of symbolic links) — fail loudly
					// naming it instead of looping forever.
					return fmt.Errorf("symlink cycle in %s: cannot resolve %s: %w", dir, path, err)
				}
				if ancestors[canon] {
					return fmt.Errorf("symlink cycle in %s: %s points back at an ancestor directory", dir, path)
				}
				ancestors[canon] = true
				err = collectHashDirFiles(path, ancestors, files)
				delete(ancestors, canon)
				if err != nil {
					return err
				}
				continue
			}
			if statErr != nil && !os.IsNotExist(statErr) && linkLoops(path) {
				// A link whose target chain loops back on itself
				// (two links pointing at each other): os.Stat
				// fails before EvalSymlinks ever runs, so the
				// cycle is reported here instead of falling
				// through to HashFile's plainer read error.
				// The chain is walked by hand instead of
				// matching the errno (ELOOP): on Windows the
				// same loop surfaces as a different error
				// ("The name of the file cannot be resolved by
				// the system"), so an errno check would miss it.
				return fmt.Errorf("symlink cycle in %s: cannot resolve %s: %w", dir, path, statErr)
			}
			// A symlink to a file (or a broken one) falls
			// through: HashFile follows the link, and a broken
			// link errors there exactly as before.
		}
		*files = append(*files, path)
	}
	return nil
}

// hashToolJarDir feeds every .jar under a resolved tool dir into
// h (sorted by file name, one `tool:<label>/<name>:<sha>` line per
// jar) and reports whether at least one jar was hashed. A missing
// dir, an unreadable dir, or a dir holding no jars hashes nothing
// and reports false, so the caller can fall back to another
// location — the same skip-not-error rule as the single-jar tool
// loop in ComputeFingerprint.
func hashToolJarDir(h io.Writer, fs *services.FileService, fc *fingerprintCache, label string, subPaths ...string) bool {
	dir, err := fs.ResolveFilePath(subPaths...)
	if err != nil {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".jar") {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return false
	}
	sort.Strings(names)
	// Hashed in parallel (item 12), written in the same sorted
	// order as before; an unreadable jar is skipped exactly as
	// the old sequential loop skipped it.
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = filepath.Join(dir, name)
	}
	results := hashFilesParallel(paths, func(path string) (string, error) {
		_, sha, err := fc.hashFile(path)
		return sha, err
	})
	hashed := false
	for i, name := range names {
		if err := results[i].err; err == nil {
			fmt.Fprintf(h, "tool:%s/%s:%s\n", label, name, results[i].sha)
			hashed = true
		}
	}
	return hashed
}

// NormalizeVersion returns the version a build actually stamps: aixfy.yml
// `version:` or "1.0" when unset (see assemble()).
func NormalizeVersion(version string) string {
	v := strings.TrimSpace(version)
	if v == "" {
		return "1.0"
	}
	return v
}
