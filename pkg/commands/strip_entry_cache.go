package commands

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/services"
)

// strip_entry_cache.go — the per-class-entry strip cache (M4,
// speed-mechanism round 2026-12-14).
//
// The whole-jar strip cache (strip_cache.go) only hits when
// the merged jar is byte-identical, so every new edit paid the
// full meta-only strip again: a JVM spawn plus an ASM rewrite
// of every class in the merged jar (AdMob: ~4,975 entries,
// 1.17s warm-daemon / ~1.3-1.7s cold in the sandbox) although
// only the extension's own classes changed.
//
// The strip transform is per-class pure: one class's stripped
// bytes depend only on that class's bytes, the mode
// (meta-only), the jar-wide kotlin-reflect decision
// (keepMetadata — the @Serializable exemption is read from the
// class itself), and the strip tool identity (ASM jar +
// StripDebug classes, or the embedded source fallback). So
// stripped class bytes are cached per entry in the shared
// cache, keyed by a SHA-256 of exactly those inputs:
//
//   - a hit class is copied from the cache, no ASM;
//   - miss classes are collected into a small subset jar and
//     run through the SAME strip tool (daemon or cold spawn,
//     same arguments) — when kotlin-reflect keeps metadata, a
//     marker entry under kotlin/reflect/jvm/internal/ makes
//     the subset jar take the same keepMetadata decision the
//     full jar did, and the ref-only jars are passed exactly
//     as the whole-jar run passes them;
//   - the output jar is assembled in the original entry order
//     (non-class entries copied through, directory entries
//     kept), stored uncompressed — it is a shrinker input, not
//     a shipped file, and Store keeps assembly at memcpy speed
//     instead of re-deflating ~13 MB on every edit;
//   - the tool's log line is reproduced with the same dropped
//     count and byte sizes, and per-class warnings are stored
//     with the entry and replayed on a hit.
//
// With no misses there is no JVM spawn at all. With the usual
// handful of changed extension classes, the subset strip is a
// sub-0.2s spawn (or a warm-daemon request) plus assembly.
//
// Storage shape: an index.json mapping entry key -> (segment,
// offset, length, sha, dropped, warning) plus append-only
// segment files holding the stripped bytes concatenated. One
// segment per storing build; a hit reads each needed segment
// once and slices it. Every slice is hash-verified — a
// corrupt or missing segment turns its entries back into
// misses and the subset strip regenerates them, never a build
// failure. Pruning is generation-based: while over the caps,
// the oldest segment is dropped, except entries the current
// build just used, which are compacted into a fresh segment
// first (so the classes every edit reuses survive). Any
// failure anywhere in this path falls back to the whole-jar
// strip tool on the untouched jar.

const stripEntryCacheVersion = "strip-entry-cache-v1"

// Caps: AdMob's stripped classes are ~13 MB for ~5k entries;
// 128 MiB / 20k entries holds several projects' class sets
// with room for a few generations of changed classes.
const (
	maxStripEntryCacheBytes   = 128 << 20
	maxStripEntryCacheEntries = 20000
)

// stripReflectMarker is the subset-jar entry that forces the
// strip tool's kotlin-reflect decision to "keep metadata"
// when the full merged jar carries reflect but the changed
// classes alone do not. The tool checks the entry-name prefix
// only; the marker is not a class and is never copied into
// the assembled output.
const stripReflectMarker = "kotlin/reflect/jvm/internal/aixfy-strip-cache-marker.txt"

type stripEntryRef struct {
	Seg     string `json:"seg"`
	Off     int64  `json:"off"`
	Len     int    `json:"len"`
	SHA256  string `json:"sha256"`
	Dropped bool   `json:"dropped,omitempty"`
	Warn    string `json:"warn,omitempty"`
}

type stripEntryIndex struct {
	Version  string                   `json:"version"`
	Entries  map[string]stripEntryRef `json:"entries"`
	Segments map[string]int64         `json:"segments"` // name -> created unix
}

func stripEntryCacheDir(fs *services.FileService) string {
	if fs == nil {
		return ""
	}
	return filepath.Join(buildstate.SharedCacheDir(fs), "strip-entry-cache")
}

// stripToolID identifies the strip transform for cache keys:
// the ASM jar plus the StripDebug classes that will run, or
// the embedded source fallback (hashed from the source string
// itself, so an unrelated binary change does not orphan
// entries but a strip-source change does). Shared shape with
// computeStripCacheKey's tool slice.
func (bc *BuildCommand) stripToolID() (string, error) {
	if bc.fs == nil {
		return "", fmt.Errorf("no file service")
	}
	hc := bc.fileHashCache()
	asmJar, err := bc.fs.ResolveFilePath("tools", "asm-9.11.1.jar")
	if err != nil {
		return "", fmt.Errorf("locating the ASM jar for the strip entry cache: %w", err)
	}
	asmSHA, err := hc.Hash(asmJar)
	if err != nil {
		return "", fmt.Errorf("hashing the ASM jar for the strip entry cache: %w", err)
	}
	stripSHAs, fallback, err := bc.r8CacheStripHashes(hc)
	if err != nil {
		return "", err
	}
	if fallback {
		return fmt.Sprintf("asm:%s:source:%x", asmSHA, sha256.Sum256([]byte(stripDebugJava))), nil
	}
	return fmt.Sprintf("asm:%s:classes:%s", asmSHA, strings.Join(stripSHAs, ",")), nil
}

// stripEntryKey is the per-class cache key: tool identity,
// mode, the keepMetadata decision, the JDK identity (the tool
// runs on it; ASM output is deterministic in practice, but the
// key does not bet the build on that), and the class bytes.
func stripEntryKey(toolID, jdk string, keepMetadata bool, classBytes []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\ntool:%s\nmode:meta-only\nkeep:%v\njdk:%s\n", stripEntryCacheVersion, toolID, keepMetadata, jdk)
	h.Write(classBytes)
	return hex.EncodeToString(h.Sum(nil))
}

// The index is gob, not JSON (speed round 2026-12-16): at
// ~10k entries the JSON form was 1.6 MB parsed and re-marshalled
// on every edit build (16-19ms load + most of the 24-46ms store
// in the sandbox); gob decodes the same maps several times
// faster, like the trim-refs cache. A pre-gob index.json is
// read once as a migration fallback and replaced on the next
// save, so an upgrade does not orphan the cached classes.
func loadStripEntryIndex(dir string) *stripEntryIndex {
	idx := &stripEntryIndex{
		Version:  stripEntryCacheVersion,
		Entries:  map[string]stripEntryRef{},
		Segments: map[string]int64{},
	}
	var loaded stripEntryIndex
	if raw, err := os.ReadFile(filepath.Join(dir, "index.gob")); err == nil {
		if gob.NewDecoder(bytes.NewReader(raw)).Decode(&loaded) != nil || loaded.Version != stripEntryCacheVersion {
			return idx
		}
	} else if raw, err := os.ReadFile(filepath.Join(dir, "index.json")); err == nil {
		if json.Unmarshal(raw, &loaded) != nil || loaded.Version != stripEntryCacheVersion {
			return idx
		}
	} else {
		return idx
	}
	if loaded.Entries != nil {
		idx.Entries = loaded.Entries
	}
	if loaded.Segments != nil {
		idx.Segments = loaded.Segments
	}
	return idx
}

func saveStripEntryIndex(dir string, idx *stripEntryIndex) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(idx); err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(dir, "index.gob"), buf.Bytes(), 0644); err != nil {
		return err
	}
	// The gob index supersedes the pre-gob JSON one; remove it
	// so a later corrupt-gob load cannot resurrect stale refs.
	_ = os.Remove(filepath.Join(dir, "index.json"))
	return nil
}

// stripJarEntry is one entry of the jar being stripped.
type stripJarEntry struct {
	name     string
	modified time.Time
	isDir    bool
	isClass  bool
	data     []byte // original bytes (non-class entries, and classes until resolved)
	out      []byte // stripped bytes for class entries
	key      string
	dropped  bool
	warn     string
	crc      uint32 // CRC-32 of the output bytes, precomputed in parallel for assembly
}

// tryStripEntryCache strips jarPath (meta-only) through the
// per-entry cache. On success it returns the log lines to
// replay and true, with jarPath replaced by the assembled
// stripped jar. On any failure it returns false with jarPath
// untouched, and the caller runs the whole-jar strip tool.
func (bc *BuildCommand) tryStripEntryCache(jarPath string) ([]string, bool) {
	// A previous strip's deferred store must land before this
	// one reads the index, or its entries look like misses.
	// In a build this is free (Run joins the stores before
	// returning, and a build strips once); it only ever waits
	// for a same-process caller that stripped twice.
	bc.flushStripStores()
	dir := stripEntryCacheDir(bc.fs)
	if dir == "" {
		return nil, false
	}
	toolID, err := bc.stripToolID()
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Strip entry cache disabled: %v", err))
		return nil, false
	}
	jdk := bc.r8CacheJDKString()
	beforeInfo, err := os.Stat(jarPath)
	if err != nil {
		return nil, false
	}
	beforeBytes := beforeInfo.Size()

	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, false
	}
	defer zr.Close()

	keepMetadata := bc.refOnlyHasKotlinReflect()
	entries := make([]*stripJarEntry, len(zr.File))
	seenNames := map[string]bool{}
	for i, f := range zr.File {
		if seenNames[f.Name] {
			// Duplicate entry names: the subset/assembly
			// bookkeeping is name-keyed, so bail to the
			// whole-jar tool, which streams duplicates fine.
			bc.lgr.Dbg("Strip entry cache skipped: duplicate entry " + f.Name)
			return nil, false
		}
		seenNames[f.Name] = true
		if strings.HasPrefix(f.Name, "kotlin/reflect/jvm/internal/") ||
			strings.HasPrefix(f.Name, "kotlin/reflect/full/") {
			keepMetadata = true
		}
		e := &stripJarEntry{name: f.Name, modified: f.Modified, isDir: strings.HasSuffix(f.Name, "/")}
		e.isClass = !e.isDir && strings.HasSuffix(f.Name, ".class")
		entries[i] = e
	}
	// Inflate every entry in parallel (zip.File reads are
	// ReaderAt-based, so concurrent Open is safe); ~5,000
	// classes serially is pure waiting on a multi-core phone.
	stripT0 := time.Now()
	readErrs := make([]error, len(entries))
	parallelCacheWork(len(entries), func(i int) {
		e := entries[i]
		if e.isDir {
			return
		}
		rc, err := zr.File[i].Open()
		if err != nil {
			readErrs[i] = err
			return
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			readErrs[i] = err
			return
		}
		e.data = data
	})
	for _, err := range readErrs {
		if err != nil {
			return nil, false
		}
	}

	// Resolve hits from the index + segments: keys in
	// parallel, segment files loaded in parallel, slice
	// verification in parallel — results consumed in entry
	// order, so the assembled jar is unchanged.
	bc.lgr.Dbg(fmt.Sprintf("Strip entry cache timing: inflate %s", time.Since(stripT0).Round(time.Millisecond)))
	stripT0 = time.Now()
	idx := loadStripEntryIndex(dir)
	bc.lgr.Dbg(fmt.Sprintf("Strip entry cache timing: index load %s", time.Since(stripT0).Round(time.Millisecond)))
	stripT0 = time.Now()
	var classes []*stripJarEntry
	for _, e := range entries {
		if e.isClass {
			classes = append(classes, e)
		}
	}
	parallelCacheWork(len(classes), func(i int) {
		classes[i].key = stripEntryKey(toolID, jdk, keepMetadata, classes[i].data)
	})
	segNames := map[string]bool{}
	for _, e := range classes {
		if ref, ok := idx.Entries[e.key]; ok {
			segNames[ref.Seg] = true
		}
	}
	segList := make([]string, 0, len(segNames))
	for name := range segNames {
		segList = append(segList, name)
	}
	segments := map[string][]byte{}
	segData := make([][]byte, len(segList))
	parallelCacheWork(len(segList), func(i int) {
		data, err := os.ReadFile(filepath.Join(dir, segList[i]))
		if err == nil {
			segData[i] = data
		}
	})
	for i, name := range segList {
		segments[name] = segData[i]
	}
	hit := make([]bool, len(classes))
	parallelCacheWork(len(classes), func(i int) {
		e := classes[i]
		ref, ok := idx.Entries[e.key]
		if !ok {
			return
		}
		seg := segments[ref.Seg]
		if seg == nil || ref.Off < 0 || ref.Len < 0 || ref.Off+int64(ref.Len) > int64(len(seg)) {
			return // corrupt/missing slice: a miss, regenerated below
		}
		out := seg[ref.Off : ref.Off+int64(ref.Len)]
		if fmt.Sprintf("%x", sha256.Sum256(out)) != ref.SHA256 {
			return
		}
		e.out = out // slice of the loaded segment; kept alive by the segments map
		e.dropped = ref.Dropped
		e.warn = ref.Warn
		hit[i] = true
	})
	var misses []*stripJarEntry
	usedKeys := map[string]bool{}
	for i, e := range classes {
		usedKeys[e.key] = true
		if !hit[i] {
			misses = append(misses, e)
		}
	}

	bc.lgr.Dbg(fmt.Sprintf("Strip entry cache timing: keys+segments+verify %s", time.Since(stripT0).Round(time.Millisecond)))
	stripT0 = time.Now()
	// Mostly-miss (first build on this install, a tool/JDK
	// change): a subset jar would be the whole jar plus
	// assembly overhead, so run the tool on the jar itself —
	// exactly the old whole-jar cost — and populate the entry
	// cache from its output for the next edit.
	classCount := len(usedKeys)
	if len(misses) > 100 && len(misses)*2 > classCount {
		return bc.stripEntryWholeJar(dir, idx, jarPath, entries, misses, usedKeys, keepMetadata)
	}

	// Strip the misses through the real tool on a subset jar.
	if len(misses) > 0 {
		if !bc.stripEntrySubset(misses, keepMetadata) {
			return nil, false
		}
	}

	bc.lgr.Dbg(fmt.Sprintf("Strip entry cache timing: subset strip %s", time.Since(stripT0).Round(time.Millisecond)))
	stripT0 = time.Now()
	// Precompute assembly CRCs in parallel; the write itself
	// stays sequential (one zip stream, original order).
	parallelCacheWork(len(entries), func(i int) {
		e := entries[i]
		data := e.data
		if e.isClass {
			data = e.out
		}
		e.crc = crc32.ChecksumIEEE(data)
	})

	// Assemble the output jar in the original entry order,
	// streamed to a temp file next to the jar and renamed into
	// place: buffering a ~13 MB AdMob jar in memory first cost
	// two full copies (buffer growth + writeFileAtomic) on
	// every edit.
	tmpJar, err := os.CreateTemp(filepath.Dir(jarPath), ".aixfy-strip-*")
	if err != nil {
		return nil, false
	}
	tmpJarName := tmpJar.Name()
	defer os.Remove(tmpJarName)
	defer tmpJar.Close() // error paths; the success path closes explicitly first
	bw := bufio.NewWriterSize(tmpJar, 256<<10)
	zw := zip.NewWriter(bw)
	dropped := 0
	var lines []string
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Store}
		hdr.Modified = e.modified
		data := e.data
		if e.isClass {
			data = e.out
		}
		// Stored entries go through CreateRaw with CRC +
		// sizes preset: CreateHeader always appends a data
		// descriptor, which Java's ZipInputStream rejects for
		// STORED entries ("only DEFLATED entries can have EXT
		// descriptor") — and R8/ProGuard read this jar with
		// Java zip code (same rule as the merge, build.go).
		hdr.CRC32 = e.crc
		hdr.CompressedSize64 = uint64(len(data))
		hdr.UncompressedSize64 = uint64(len(data))
		w, err := zw.CreateRaw(hdr)
		if err != nil {
			return nil, false
		}
		if e.isClass {
			if e.dropped {
				dropped++
			}
			if e.warn != "" {
				lines = append(lines, e.warn)
			}
		}
		if _, err := w.Write(data); err != nil {
			return nil, false
		}
	}
	if err := zw.Close(); err != nil {
		tmpJar.Close()
		return nil, false
	}
	if err := bw.Flush(); err != nil {
		tmpJar.Close()
		return nil, false
	}
	outInfo, err := tmpJar.Stat()
	if err != nil {
		tmpJar.Close()
		return nil, false
	}
	outSize := outInfo.Size()
	if err := tmpJar.Close(); err != nil {
		return nil, false
	}
	_ = os.Chmod(tmpJarName, 0644)
	if err := os.Rename(tmpJarName, jarPath); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Strip entry cache: could not install the assembled jar (%v) — running the strip tool", err))
		return nil, false
	}

	bc.lgr.Dbg(fmt.Sprintf("Strip entry cache timing: assemble+install %s", time.Since(stripT0).Round(time.Millisecond)))
	stripT0 = time.Now()
	// Persist the freshly stripped misses (best-effort: a
	// failed store only costs the next build a subset strip),
	// deferred off the critical path — see deferStripStore.
	if len(misses) > 0 {
		bc.deferStripStore(func() { bc.storeStripEntries(dir, idx, misses, usedKeys) })
	}

	if keepMetadata {
		lines = append(lines, fmt.Sprintf("kotlin.Metadata kept (kotlin-reflect present): %d -> %d bytes", beforeBytes, outSize))
	} else {
		lines = append(lines, fmt.Sprintf("Dropped kotlin.Metadata from %d classes: %d -> %d bytes", dropped, beforeBytes, outSize))
	}
	bc.lgr.Dbg(fmt.Sprintf("Strip entry cache timing: store misses deferred in %s", time.Since(stripT0).Round(time.Millisecond)))
	bc.lgr.Dbg(fmt.Sprintf("Strip entry cache: %d class entries, %d reused, %d stripped", len(usedKeys), len(usedKeys)-len(misses), len(misses)))
	return lines, true
}

// stripEntryWholeJar is the mostly-miss path: run the tool
// on the full jar (the pre-M4 behaviour, byte-identical
// output), then store every class's stripped bytes in the
// entry cache keyed by its pre-strip bytes. The tool's log
// lines are returned verbatim. A tool failure returns false
// with the jar in whatever state the tool left it — the
// caller then runs the whole-jar tool again, which fails
// loudly the same way (the tool replaces the jar only on
// success, so a failure leaves the original in place).
func (bc *BuildCommand) stripEntryWholeJar(dir string, idx *stripEntryIndex, jarPath string, entries, misses []*stripJarEntry, usedKeys map[string]bool, keepMetadata bool) ([]string, bool) {
	var toolLines []string
	run := bc.stripToolRunner
	if run == nil {
		run = bc.runStripToolWithLog
	}
	if err := run(jarPath, func(line string) { toolLines = append(toolLines, line) }, "meta-only"); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Strip entry cache: whole-jar strip failed (%v): %s", err, strings.Join(toolLines, " | ")))
		return nil, false
	}
	warns := stripToolWarnings(toolLines)
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return toolLines, true // stripped fine; only the populate failed
	}
	defer zr.Close()
	byName := map[string][]byte{}
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "/") || !strings.HasSuffix(f.Name, ".class") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return toolLines, true
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return toolLines, true
		}
		byName[f.Name] = data
	}
	var store []*stripJarEntry
	for _, e := range entries {
		if !e.isClass {
			continue
		}
		out, ok := byName[e.name]
		if !ok {
			continue
		}
		e.out = out
		e.warn = warns[e.name]
		e.dropped = e.warn == "" && !keepMetadata &&
			classHasKotlinMetadata(e.data) && !classHasSerializable(e.data)
		store = append(store, e)
	}
	if len(store) > 0 {
		bc.deferStripStore(func() { bc.storeStripEntries(dir, idx, store, usedKeys) })
	}
	bc.lgr.Dbg(fmt.Sprintf("Strip entry cache: whole-jar strip populated %d class entries", len(store)))
	return toolLines, true
}

// stripToolWarnings extracts the per-class "could not strip"
// warning lines from a strip tool run, keyed by entry name.
func stripToolWarnings(toolLines []string) map[string]string {
	warns := map[string]string{}
	for _, line := range toolLines {
		if rest, ok := strings.CutPrefix(line, "warning: could not strip debug attributes from "); ok {
			if name, _, found := strings.Cut(rest, " ("); found {
				warns[name] = line
			}
		}
	}
	return warns
}

// stripEntrySubset runs the strip tool over just the miss
// classes. It fills each miss's out/dropped/warn. False means
// the subset path failed and the caller falls back to the
// whole-jar tool (which reproduces any real failure loudly).
func (bc *BuildCommand) stripEntrySubset(misses []*stripJarEntry, keepMetadata bool) bool {
	subsetPath := filepath.Join(bc.fs.BuildFilesDir(), "strip-subset.jar")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeEntry := func(name string, data []byte) bool {
		hdr := &zip.FileHeader{Name: name, Method: zip.Store}
		hdr.SetModTime(time.Unix(315532800, 0)) // 1980-01-01, zip epoch
		setStoredHeaderSizes(hdr, data)         // see the assembly above: CreateRaw, no data descriptors on STORED
		w, err := zw.CreateRaw(hdr)
		if err != nil {
			return false
		}
		_, err = w.Write(data)
		return err == nil
	}
	if keepMetadata {
		if !writeEntry(stripReflectMarker, []byte("kotlin-reflect is present in the full jar\n")) {
			return false
		}
	}
	for _, e := range misses {
		if !writeEntry(e.name, e.data) {
			return false
		}
	}
	if err := zw.Close(); err != nil {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(subsetPath), 0755); err != nil {
		return false
	}
	if err := writeFileAtomic(subsetPath, buf.Bytes(), 0644); err != nil {
		return false
	}
	defer os.Remove(subsetPath)

	var toolLines []string
	run := bc.stripToolRunner
	if run == nil {
		run = bc.runStripToolWithLog
	}
	if err := run(subsetPath, func(line string) { toolLines = append(toolLines, line) }, "meta-only"); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Strip entry cache: subset strip failed (%v): %s — running the whole-jar strip tool", err, strings.Join(toolLines, " | ")))
		return false
	}
	warns := stripToolWarnings(toolLines)
	zr, err := zip.OpenReader(subsetPath)
	if err != nil {
		return false
	}
	defer zr.Close()
	byName := map[string][]byte{}
	for _, f := range zr.File {
		if f.Name == stripReflectMarker || strings.HasSuffix(f.Name, "/") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return false
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return false
		}
		byName[f.Name] = data
	}
	for _, e := range misses {
		out, ok := byName[e.name]
		if !ok {
			bc.lgr.Dbg("Strip entry cache: subset strip produced no " + e.name + " — running the whole-jar strip tool")
			return false
		}
		e.out = out
		e.warn = warns[e.name]
		e.dropped = e.warn == "" && !keepMetadata &&
			classHasKotlinMetadata(e.data) && !classHasSerializable(e.data)
	}
	return true
}

// deferStripStore runs one strip-cache store (the per-entry
// segment+index write below, or the whole-jar entry write in
// strip_cache.go) on a goroutine overlapped with the rest of
// the build instead of on the strip step's critical path
// (2026-12-16: one changed class rewrote the whole ~1.3 MB
// index plus a segment and a prune stat — 356ms of a 611ms
// sandbox warm-edit strip, ~2.1s of strip on the phone —
// while the shrinker and dexer that follow take seconds the
// store can hide behind). The caller captures everything the
// store reads before deferring (miss bytes and the index are
// already in memory; the whole-jar store snapshots the jar
// bytes first, because the shrinker rewrites that jar next),
// so the goroutine touches no live build state — only the
// mutex-guarded logger on a failure line. Run joins the
// stores before returning (flushStripStores, deferred in
// Run); a crash before the store lands is just a cache miss
// next build, never wrong output: segment and index writes
// are atomic per file, slices are hash-verified on load, and
// an index saved without its segment (or the reverse) turns
// those entries back into misses.
func (bc *BuildCommand) deferStripStore(store func()) {
	bc.stripStoreWG.Add(1)
	go func() {
		defer bc.stripStoreWG.Done()
		t0 := time.Now()
		store()
		bc.lgr.Dbg(fmt.Sprintf("Strip cache store took %s (deferred, overlapped with the rest of the build)", time.Since(t0).Round(time.Millisecond)))
	}()
}

// flushStripStores joins every deferred strip-cache store.
// Idempotent; Run defers it, tests call it before asserting
// on the cache contents.
func (bc *BuildCommand) flushStripStores() {
	bc.stripStoreWG.Wait()
}

// storeStripEntries appends the miss outputs as a new segment,
// updates the index, prunes over-cap generations, and saves
// the index. Best-effort throughout. Callers defer it through
// deferStripStore; it reads only its arguments and the
// mutex-guarded logger.
func (bc *BuildCommand) storeStripEntries(dir string, idx *stripEntryIndex, misses []*stripJarEntry, usedKeys map[string]bool) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return
	}
	segName := fmt.Sprintf("seg-%d-%d.bin", time.Now().UnixNano(), os.Getpid())
	var seg bytes.Buffer
	for _, e := range misses {
		idx.Entries[e.key] = stripEntryRef{
			Seg:     segName,
			Off:     int64(seg.Len()),
			Len:     len(e.out),
			SHA256:  fmt.Sprintf("%x", sha256.Sum256(e.out)),
			Dropped: e.dropped,
			Warn:    e.warn,
		}
		seg.Write(e.out)
	}
	if err := writeFileAtomic(filepath.Join(dir, segName), seg.Bytes(), 0644); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Strip entry cache store failed (%v) — the build is unaffected", err))
		return
	}
	idx.Segments[segName] = time.Now().Unix()
	pruneStripEntryCache(dir, idx, segName, usedKeys)
	if err := saveStripEntryIndex(dir, idx); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Strip entry cache index save failed (%v) — the build is unaffected", err))
	}
}

// pruneStripEntryCache drops oldest segments while over the
// caps. Entries the current build used are compacted into a
// fresh segment before their segment is dropped, so the
// classes every edit reuses are never evicted by their own
// generation aging out. keepSeg (just written) is never
// pruned by its own store.
func pruneStripEntryCache(dir string, idx *stripEntryIndex, keepSeg string, usedKeys map[string]bool) {
	segBytes := func(name string) int64 {
		if st, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return st.Size()
		}
		return 0
	}
	total := int64(0)
	for name := range idx.Segments {
		total += segBytes(name)
	}
	for total > maxStripEntryCacheBytes || len(idx.Entries) > maxStripEntryCacheEntries {
		// Oldest segment that is not the one just written.
		victim := ""
		var victimCreated int64
		for name, created := range idx.Segments {
			if name == keepSeg {
				continue
			}
			if victim == "" || created < victimCreated || (created == victimCreated && name < victim) {
				victim, victimCreated = name, created
			}
		}
		if victim == "" {
			return
		}
		// Compact the still-used entries out of the victim.
		var compactKeys []string
		for key, ref := range idx.Entries {
			if ref.Seg == victim && usedKeys[key] {
				compactKeys = append(compactKeys, key)
			}
		}
		if len(compactKeys) > 0 {
			sort.Strings(compactKeys)
			if data, err := os.ReadFile(filepath.Join(dir, victim)); err == nil {
				newSeg := fmt.Sprintf("seg-%d-%d-compact.bin", time.Now().UnixNano(), os.Getpid())
				var buf bytes.Buffer
				ok := true
				for _, key := range compactKeys {
					ref := idx.Entries[key]
					if ref.Off < 0 || ref.Off+int64(ref.Len) > int64(len(data)) {
						ok = false
						break
					}
					slice := data[ref.Off : ref.Off+int64(ref.Len)]
					if fmt.Sprintf("%x", sha256.Sum256(slice)) != ref.SHA256 {
						ok = false
						break
					}
					ref.Seg = newSeg
					ref.Off = int64(buf.Len())
					idx.Entries[key] = ref
					buf.Write(slice)
				}
				if ok && writeFileAtomic(filepath.Join(dir, newSeg), buf.Bytes(), 0644) == nil {
					idx.Segments[newSeg] = time.Now().Unix()
					total += int64(buf.Len())
				} else {
					// Compaction failed: the used entries in
					// the victim drop with it and re-strip
					// next build. Restore their refs so the
					// drop below removes them consistently.
					for _, key := range compactKeys {
						ref := idx.Entries[key]
						ref.Seg = victim
						idx.Entries[key] = ref
					}
				}
			}
		}
		for key, ref := range idx.Entries {
			if ref.Seg == victim {
				delete(idx.Entries, key)
			}
		}
		total -= segBytes(victim)
		delete(idx.Segments, victim)
		os.Remove(filepath.Join(dir, victim))
	}
	// Orphan segments (a crashed/concurrent store wrote the
	// segment but not the index): remove only old ones, so a
	// concurrent build's in-flight segment is never deleted
	// under it — and even then its entries would just miss.
	if files, err := filepath.Glob(filepath.Join(dir, "seg-*.bin")); err == nil {
		cutoff := time.Now().Add(-time.Hour)
		for _, f := range files {
			if _, known := idx.Segments[filepath.Base(f)]; known {
				continue
			}
			if st, err := os.Stat(f); err == nil && st.ModTime().Before(cutoff) {
				os.Remove(f)
			}
		}
	}
}
