package commands

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/services"
)

// R8 classpath trim (T8).
//
// R8's library load is most of a cache-miss run: measured with a
// direct harness on XtendTest, an EMPTY program jar plus android.jar
// plus the 78 --classpath jars costs 5.5s of the 7.7s full run
// (android.jar ~2.1s, the 78 jars ~3.1s, JVM+R8 load ~0.25s; the
// 2,727 program classes add only ~2.2s). The 78 jars are the whole
// MIT runtime closure — Barcode, twitter4j, osmdroid, jetty, ... —
// but a given extension references types from only a handful of
// them. This pass drops the --classpath jars that nothing in the
// program can reach, so R8 never indexes them.
//
// What "reachable" means here, and why it is enough for R8's
// decisions to stay identical:
//
//   - Every type the program classes reference: CONSTANT_Class
//     entries plus every type named in a Utf8 descriptor/signature
//     (field and method descriptors, generic signatures, annotation
//     types — those live in Utf8 strings, not always as Class
//     entries), internal-name Utf8s (InnerClasses / NestMembers /
//     PermittedSubclasses names), and dotted-name Utf8s (a
//     Class.forName("...") string constant naming a library class).
//     The scan deliberately over-approximates: a false positive only
//     keeps a jar, never drops one.
//   - The supertype fixpoint of those types: for every referenced
//     library type, its superclass and interfaces, recursively,
//     resolved across android.jar and the whole classpath. R8
//     resolves members, overrides, casts and common supertypes
//     through exactly this hierarchy, so the fixpoint gives it the
//     same complete picture for every type the program touches.
//   - Types named after extends/implements in the keep rules: a
//     `-keep class * extends com.example.Base` rule can only match
//     when R8 can resolve Base, even if no program class references
//     it directly.
//
// A jar is kept whole when it provides any reachable type (when a
// type lives in several jars — android.jar and http-legacy.jar share
// 11 classes — every providing classpath jar is kept, so whichever
// copy R8 would have picked is still there). android.jar itself is
// always passed as --lib, unpruned: a pruned android.jar was
// measured and rejected — R8 errors on missing member-signature
// types of the library classes it loads, so the signature closure
// keeps ~2,876 of android.jar's 6,227 classes and the run got no
// faster (5.75s vs 5.52s jar-trim-only, XtendTest harness).
//
// Safety valves, all falling back to the FULL classpath (today's
// behaviour): any jar that cannot be listed, any program class that
// cannot be parsed, any reachable library class that cannot be read
// or parsed. A referenced type that exists in NO jar (e.g.
// java/lang/invoke/LambdaMetafactory, covered by -dontwarn) is not a
// fallback trigger: it is missing from the full classpath too, so
// trimming cannot change how R8 treats it.
//
// Measured (sandbox; direct R8 harness on the captured merged jars,
// then live --maven --force cache-miss builds; output jar, mapping
// and .aix pin byte-identical in every case): XtendTest 78 -> 2 jars
// (AndroidRuntime + appcompat), r8 run 9.3s -> 5.5s harness /
// 9.5s -> 5.9-6.6s live under load; KtBasic 78 -> 3 jars
// (+ kawa, reached through a supertype chain), 9.5s -> 5.9s harness
// / 6.3s live; AdMob 77 -> 21 jars, 35.9s -> 32.9s harness /
// 37.2s -> 33.7s live (its 4,956 program classes dominate). The trim
// scan itself costs ~0.1-0.5s sandbox depending on program size
// (102ms KtBasic, ~200ms XtendTest, 485ms AdMob, load-noisy), paid
// on cache hits too because the trimmed list feeds the cache key.
//
// The R8 output cache key covers the TRIMMED list (execR8 passes
// the list R8 actually gets), so a trim change can never serve a
// stale hit: the first build after this change misses once, then
// caches normally. AIXFY_R8_CLASSPATH_TRIM=0 disables the trim.

// walkClassConstantPool is parseClassConstantPool's lean sibling for
// the trim scan, which walks every program class plus every
// reachable library class on every R8 build (cache hits included —
// the trimmed list feeds the cache key). It records only the Utf8
// strings and the CONSTANT_Class name indexes, in slices indexed by
// constant-pool index: no maps, no per-entry allocation beyond the
// strings themselves.
func walkClassConstantPool(data []byte) (utf8 [][]byte, classNameIdx []int, poolEnd int, ok bool) {
	if len(data) < 10 || binary.BigEndian.Uint32(data[0:4]) != 0xCAFEBABE {
		return nil, nil, 0, false
	}
	cpCount := int(binary.BigEndian.Uint16(data[8:10]))
	utf8 = make([][]byte, cpCount)
	classNameIdx = make([]int, cpCount)
	off := 10
	for i := 1; i < cpCount; i++ {
		if off >= len(data) {
			return nil, nil, 0, false
		}
		switch tag := data[off]; tag {
		case 1: // Utf8
			if off+3 > len(data) {
				return nil, nil, 0, false
			}
			n := int(binary.BigEndian.Uint16(data[off+1 : off+3]))
			off += 3
			if off+n > len(data) {
				return nil, nil, 0, false
			}
			utf8[i] = data[off : off+n]
			off += n
		case 7: // Class
			if off+3 > len(data) {
				return nil, nil, 0, false
			}
			classNameIdx[i] = int(binary.BigEndian.Uint16(data[off+1 : off+3]))
			off += 3
		case 9, 10, 11, 12, 17, 18:
			off += 5
		case 3, 4:
			off += 5
		case 5, 6: // Long, Double: two slots
			off += 9
			i++
		case 8, 16, 19, 20:
			off += 3
		case 15:
			off += 4
		default:
			return nil, nil, 0, false
		}
	}
	if off > len(data) {
		return nil, nil, 0, false
	}
	return utf8, classNameIdx, off, true
}

// classReferencedTypes adds every type name (internal form, e.g.
// "java/lang/String") a .class file references to refs,
// over-approximated as described above, or reports ok=false when
// the constant pool does not parse. The caller owns refs so the
// parallel program scan fills one map per worker, not one per class.
func classReferencedTypes(data []byte, refs map[string]bool) bool {
	utf8, classNameIdx, _, ok := walkClassConstantPool(data)
	if !ok {
		return false
	}
	for _, nameIdx := range classNameIdx {
		if nameIdx == 0 || nameIdx >= len(utf8) {
			continue
		}
		name := utf8[nameIdx]
		if len(name) == 0 {
			continue
		}
		if name[0] == '[' {
			extractDescriptorTypes(string(name), refs)
		} else {
			refs[string(name)] = true
		}
	}
	for _, b := range utf8 {
		// One dispatch scan: most Utf8s are plain identifiers
		// (member names) with none of these characters, and they
		// are never copied out of the class bytes.
		switch {
		case bytes.ContainsRune(b, ';'):
			extractDescriptorTypes(string(b), refs)
		case bytes.ContainsRune(b, '/'):
			if s := string(b); isInternalName(s) {
				refs[s] = true
			}
		case bytes.ContainsRune(b, '.'):
			if s := string(b); isDottedName(s) {
				refs[strings.ReplaceAll(s, ".", "/")] = true
			}
		}
	}
	return true
}

// classSupertypesLean is classSuperAndInterfaces on the lean walk,
// for the fixpoint's reachable-library-class reads.
func classSupertypesLean(data []byte) (super string, ifaces []string, ok bool) {
	utf8, classNameIdx, off, ok := walkClassConstantPool(data)
	if !ok {
		return "", nil, false
	}
	u16 := func() (int, bool) {
		if off+2 > len(data) {
			return 0, false
		}
		v := int(binary.BigEndian.Uint16(data[off : off+2]))
		off += 2
		return v, true
	}
	name := func(classIdx int) string {
		if classIdx <= 0 || classIdx >= len(classNameIdx) {
			return ""
		}
		if nameIdx := classNameIdx[classIdx]; nameIdx > 0 && nameIdx < len(utf8) {
			return string(utf8[nameIdx])
		}
		return ""
	}
	if _, ok := u16(); !ok { // access_flags
		return "", nil, false
	}
	if _, ok := u16(); !ok { // this_class
		return "", nil, false
	}
	superIdx, ok := u16()
	if !ok {
		return "", nil, false
	}
	super = name(superIdx)
	n, ok := u16()
	if !ok {
		return "", nil, false
	}
	for i := 0; i < n; i++ {
		idx, ok := u16()
		if !ok {
			return "", nil, false
		}
		ifaces = append(ifaces, name(idx))
	}
	return super, ifaces, true
}

// extractDescriptorTypes adds every L<internal-name>; type in a
// descriptor or generic signature string to refs. Loose by design:
// a segment between L and ; is accepted unless it contains a
// character that cannot appear in a class name, so signatures like
// Ljava/util/List<Lcom/example/Bar;>; yield both types.
func extractDescriptorTypes(s string, refs map[string]bool) {
	for i := 0; i < len(s); i++ {
		if s[i] != 'L' {
			continue
		}
		// Read the name up to its terminator: ';' ends a plain
		// descriptor type, '<' ends the raw type of a generic
		// signature (Ljava/util/List<Lcom/example/Bar;>; yields
		// both). Any other delimiter means this L was not a type
		// start at all.
		j := i + 1
		for j < len(s) && !strings.ContainsRune("<>()[]:;.,*? \t\n\"'", rune(s[j])) {
			j++
		}
		if j < len(s) && (s[j] == ';' || s[j] == '<') && j > i+1 {
			refs[s[i+1:j]] = true
		}
		i = j
	}
}

// isInternalName reports whether s looks like an internal class name
// ("com/example/Outer$Inner"): slash-separated, no descriptor or
// prose characters. Over-approximates on purpose (see the file
// header); a string that matches no library class costs nothing.
func isInternalName(s string) bool {
	if len(s) < 3 || !strings.Contains(s, "/") {
		return false
	}
	if strings.HasPrefix(s, "/") || strings.HasSuffix(s, "/") {
		return false
	}
	return !strings.ContainsAny(s, "<>()[]:;.,*? \t\n\"'\\")
}

// isDottedName reports whether s looks like a dotted class name
// ("com.example.Outer$Inner") as it would appear in a
// Class.forName string constant: identifier characters and dots
// only. Loose on purpose — "mapping.txt" also matches, but it only
// costs anything if a library class is literally named
// mapping/txt, in which case keeping its jar is the safe side.
func isDottedName(s string) bool {
	if !strings.Contains(s, ".") || len(s) == 0 ||
		(s[0] >= '0' && s[0] <= '9') {
		return false
	}
	for _, r := range s {
		if r != '.' && r != '_' && r != '$' &&
			(r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return !strings.HasPrefix(s, ".") && !strings.HasSuffix(s, ".")
}

// rulesSupertypeNames returns the internal names of the types named
// after extends/implements in the keep rules. Those types must stay
// resolvable for the rules to match the same program classes. Other
// rule names (the class spec itself, -dontwarn/-dontnote patterns)
// do not need their jar: keep rules match program classes, and a
// warning-suppression pattern matches by name whether or not the
// class is present.
func rulesSupertypeNames(rules []string) []string {
	var names []string
	for _, rule := range rules {
		fields := strings.Fields(rule)
		for i := 0; i+1 < len(fields); i++ {
			if fields[i] != "extends" && fields[i] != "implements" {
				continue
			}
			name := strings.TrimSuffix(fields[i+1], ",")
			if strings.Contains(name, "*") || !isDottedName(name) && !strings.Contains(name, ".") {
				continue
			}
			names = append(names, strings.ReplaceAll(name, ".", "/"))
		}
	}
	return names
}

// trimR8Classpath drops the --classpath jars no reachable type
// lives in (see the file header). Any doubt returns libraryJars
// unchanged: the trim is a speed optimisation, never a correctness
// risk the build should fail or shrink differently over.
//
// The scan result is cached across builds (T7 follow-up): the
// scan costs ~0.1-0.5s sandbox and was paid on R8-output-cache
// hits too, where it was most of the remaining shrink phase. The
// cache key covers every scan input exactly — merged jar bytes,
// android.jar, each library jar's path+bytes in order, the rules
// (their extends/implements names feed the fixpoint), and the
// pipeline logic version (the scan logic itself) — so a hit
// is the same
// list the scan would have produced, never an approximation. A
// stored list that is not an in-order subset of this build's
// library jars is a miss, and any key/store failure just rescans.
func (bc *BuildCommand) trimR8Classpath(programJar, androidJar string, libraryJars, rules []string) []string {
	if os.Getenv("AIXFY_R8_CLASSPATH_TRIM") == "0" || len(libraryJars) == 0 {
		return libraryJars
	}
	t0 := time.Now()
	key, keyErr := bc.computeTrimCacheKey(programJar, androidJar, libraryJars, rules)
	if keyErr == nil {
		if kept, refs, ok := loadTrimCacheEntry(bc.fs, key, libraryJars); ok {
			bc.profile("r8 classpath trim", t0)
			if len(kept) < len(libraryJars) {
				bc.lgr.Dbg(fmt.Sprintf("R8 classpath trim: passing %d of %d library jars (%d referenced types reach them; cached scan)", len(kept), len(libraryJars), refs))
			}
			return kept
		}
	} else {
		bc.lgr.Dbg(fmt.Sprintf("R8 classpath trim cache disabled for this build (%v) — scanning", keyErr))
	}
	trimmed, kept, refs, err := bc.computeR8ClasspathTrim(programJar, androidJar, libraryJars, rules)
	bc.profile("r8 classpath trim", t0)
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("R8 classpath trim skipped (%v) — passing all %d library jars", err, len(libraryJars)))
		return libraryJars
	}
	if keyErr == nil {
		storeTrimCacheEntry(bc.fs, key, trimmed, refs)
	}
	if kept < len(libraryJars) {
		bc.lgr.Dbg(fmt.Sprintf("R8 classpath trim: passing %d of %d library jars (%d referenced types reach them; the rest hold nothing this extension uses)", kept, len(libraryJars), refs))
	}
	return trimmed
}

// trimCacheDir is the shared per-install trim-result cache,
// next to the R8 output cache. Empty without a file service:
// the cache is then disabled, never an error.
func trimCacheDir(fs *services.FileService) string {
	if fs == nil {
		return ""
	}
	return filepath.Join(buildstate.SharedCacheDir(fs), "trim-cache")
}

const trimCacheVersion = 1
const maxTrimCacheEntries = 32

type trimCacheEntry struct {
	Version     int      `json:"version"`
	Kept        []string `json:"kept"`
	Refs        int      `json:"refs"`
	CreatedUnix int64    `json:"createdUnix"`
}

// computeTrimCacheKey hashes every input the trim scan reads.
// Library jar paths are part of the key (not just their bytes):
// the stored result is a list of paths, and the same bytes at a
// different path are a different result. Tool/library hashes
// come from the fingerprint cache the build already populated.
// The merged jar hash is stashed on the command for the R8
// output cache key, which needs the same hash moments later.
func (bc *BuildCommand) computeTrimCacheKey(programJar, androidJar string, libraryJars, rules []string) (string, error) {
	h := sha256.New()
	line := func(format string, args ...any) {
		fmt.Fprintf(h, format+"\n", args...)
	}
	line("r8-trim-cache-v1")
	mergedSHA, err := sha256File(programJar)
	if err != nil {
		return "", fmt.Errorf("hashing the merged jar for the trim cache key: %w", err)
	}
	bc.mergedJarSHA = mergedSHA
	bc.mergedJarSHAPath = programJar
	line("merged:%s", mergedSHA)
	line("rules:%x", sha256.Sum256([]byte(strings.Join(rules, "\n"))))
	hc := bc.fileHashCache()
	androidSHA, err := hc.Hash(androidJar)
	if err != nil {
		return "", fmt.Errorf("hashing android.jar for the trim cache key: %w", err)
	}
	line("android:%s:%s", androidJar, androidSHA)
	for _, jar := range libraryJars {
		sha, err := hc.Hash(jar)
		if err != nil {
			return "", fmt.Errorf("hashing library jar %s for the trim cache key: %w", jar, err)
		}
		line("lib:%s:%s", jar, sha)
	}
	line("logic:%d", buildstate.PipelineLogicVersion)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// loadTrimCacheEntry returns the stored kept-list when it is a
// valid entry AND an in-order subset of libraryJars — the subset
// check is the belt to the key's braces: even a hand-corrupted
// entry can only ever drop jars this build was going to pass,
// in the order it was going to pass them, and the key already
// proves the scan inputs are identical. Anything else is a miss.
func loadTrimCacheEntry(fs *services.FileService, key string, libraryJars []string) (kept []string, refs int, ok bool) {
	dir := trimCacheDir(fs)
	if dir == "" {
		return nil, 0, false
	}
	var raw []byte
	var err error
	dirs := phaseCacheDirs(fs, dir)
	for _, d := range dirs {
		raw, err = os.ReadFile(filepath.Join(d, key+".json"))
		if err == nil {
			for _, other := range dirs {
				if other != d {
					if os.MkdirAll(other, 0755) == nil {
						_ = writeFileAtomic(filepath.Join(other, key+".json"), raw, 0644)
					}
				}
			}
			break
		}
	}
	if err != nil {
		return nil, 0, false
	}
	var entry trimCacheEntry
	if json.Unmarshal(raw, &entry) != nil || entry.Version != trimCacheVersion {
		return nil, 0, false
	}
	i := 0
	for _, jar := range libraryJars {
		if i < len(entry.Kept) && entry.Kept[i] == jar {
			i++
		}
	}
	if i != len(entry.Kept) {
		return nil, 0, false
	}
	return entry.Kept, entry.Refs, true
}

// storeTrimCacheEntry writes one entry atomically and prunes
// oldest-first. Best effort throughout: a store failure costs
// the next build a rescan, never a build failure.
func storeTrimCacheEntry(fs *services.FileService, key string, kept []string, refs int) {
	dir := trimCacheDir(fs)
	if dir == "" {
		return
	}
	if kept == nil {
		kept = []string{}
	}
	data, err := json.Marshal(trimCacheEntry{
		Version:     trimCacheVersion,
		Kept:        kept,
		Refs:        refs,
		CreatedUnix: time.Now().Unix(),
	})
	if err != nil {
		return
	}
	for _, d := range phaseCacheDirs(fs, dir) {
		if err := os.MkdirAll(d, 0755); err != nil {
			continue
		}
		if err := writeFileAtomic(filepath.Join(d, key+".json"), data, 0644); err != nil {
			continue
		}
		pruneTrimCache(d)
	}
}

func pruneTrimCache(dir string) {
	metas, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(metas) <= maxTrimCacheEntries {
		return
	}
	type entry struct {
		path    string
		created int64
	}
	var entries []entry
	for _, metaPath := range metas {
		created := int64(0)
		if raw, err := os.ReadFile(metaPath); err == nil {
			var meta trimCacheEntry
			if json.Unmarshal(raw, &meta) == nil {
				created = meta.CreatedUnix
			}
		}
		if created == 0 {
			if st, err := os.Stat(metaPath); err == nil {
				created = st.ModTime().Unix()
			}
		}
		entries = append(entries, entry{path: metaPath, created: created})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].created < entries[j].created })
	for len(entries) > maxTrimCacheEntries {
		os.Remove(entries[0].path)
		entries = entries[1:]
	}
}

func (bc *BuildCommand) computeR8ClasspathTrim(programJar, androidJar string, libraryJars, rules []string) (trimmed []string, kept, refCount int, err error) {
	// Owner map over android.jar (index 0) + the classpath jars,
	// from the shared jarScan listings the dedup trio already made.
	allJars := append([]string{androidJar}, libraryJars...)
	ownersT0 := time.Now()
	owners := make(map[string][]int)
	jarClassCounts := make([]int, len(allJars))
	for idx, jar := range allJars {
		classes, lerr := bc.jarClasses(jar)
		if lerr != nil {
			return nil, 0, 0, fmt.Errorf("listing %s: %w", filepath.Base(jar), lerr)
		}
		jarClassCounts[idx] = len(classes)
		for _, cls := range classes {
			name := strings.TrimSuffix(cls, ".class")
			owners[name] = append(owners[name], idx)
		}
	}

	bc.profileNested("r8 trim owners", ownersT0)
	// Program classes and everything they reference.
	prog, err := zip.OpenReader(programJar)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("opening the merged jar: %w", err)
	}
	defer prog.Close()
	programClasses := make(map[string]bool)
	for _, f := range prog.File {
		if strings.HasSuffix(f.Name, ".class") {
			programClasses[strings.TrimSuffix(f.Name, ".class")] = true
		}
	}
	needed := make(map[string]bool)
	var queue []string
	add := func(name string) {
		// Only types some jar actually provides can keep a jar or
		// lead the fixpoint anywhere; a type in no jar is missing
		// from the full classpath too (see the file header).
		if name == "" || programClasses[name] || needed[name] {
			return
		}
		if _, owned := owners[name]; !owned {
			return
		}
		needed[name] = true
		queue = append(queue, name)
	}
	// Scan the program classes in parallel: decompressing and
	// constant-pool-walking a few thousand classes is the trim's
	// main cost, and it runs on every R8 build, cache hits
	// included. zip.File.Open is safe for concurrent use (each
	// open gets its own section reader over the shared file).
	scanT0 := time.Now()
	var classFiles []*zip.File
	for _, f := range prog.File {
		if strings.HasSuffix(f.Name, ".class") && !f.FileInfo().IsDir() {
			classFiles = append(classFiles, f)
		}
	}
	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	if workers > len(classFiles) {
		workers = len(classFiles)
	}
	if workers < 1 {
		workers = 1
	}
	// Per-entry refs cache (trim_refs_cache.go): an unchanged
	// class's referenced types come from the cache by central-
	// directory identity, no decompression. Workers read the
	// loaded map concurrently and collect their misses for the
	// merge below; the cache is saved once, after the fixpoint.
	refsCache := bc.loadTrimRefsCache()
	type scanResult struct {
		refs  map[string]bool
		fresh map[string][]string
		err   error
	}
	results := make([]scanResult, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			refs := make(map[string]bool)
			fresh := make(map[string][]string)
			for i := w; i < len(classFiles); i += workers {
				f := classFiles[i]
				if refsCache != nil {
					if cached, ok := refsCache.data.Refs[trimRefsKey(f.Name, f.CRC32, f.UncompressedSize64)]; ok {
						for _, ref := range cached {
							refs[ref] = true
						}
						continue
					}
				}
				data, rerr := readZipEntry(f)
				if rerr != nil {
					results[w].err = fmt.Errorf("reading %s from the merged jar: %w", f.Name, rerr)
					return
				}
				classRefs := make(map[string]bool)
				if !classReferencedTypes(data, classRefs) {
					results[w].err = fmt.Errorf("parsing %s in the merged jar", f.Name)
					return
				}
				list := make([]string, 0, len(classRefs))
				for ref := range classRefs {
					refs[ref] = true
					list = append(list, ref)
				}
				sort.Strings(list)
				fresh[trimRefsKey(f.Name, f.CRC32, f.UncompressedSize64)] = list
			}
			results[w].refs = refs
			results[w].fresh = fresh
		}(w)
	}
	wg.Wait()
	if refsCache != nil {
		for _, res := range results {
			for key, list := range res.fresh {
				refsCache.data.Refs[key] = list
				refsCache.dirty = true
			}
		}
		defer refsCache.save()
	}
	for _, res := range results {
		if res.err != nil {
			return nil, 0, 0, res.err
		}
		for ref := range res.refs {
			add(ref)
		}
	}
	for _, name := range rulesSupertypeNames(rules) {
		add(name)
	}
	bc.profileNested("r8 trim program scan", scanT0)
	fixpointT0 := time.Now()
	defer bc.profileNested("r8 trim fixpoint", fixpointT0)

	// Supertype fixpoint: walk each reachable library type's
	// superclass/interfaces, in every jar that provides it.
	readers := make(map[int]*zip.ReadCloser)
	defer func() {
		for _, r := range readers {
			r.Close()
		}
	}()
	entryIndex := make(map[int]map[string]*zip.File)
	libraryClassBytes := func(jarIdx int, class string) ([]byte, error) {
		r, ok := readers[jarIdx]
		if !ok {
			var oerr error
			r, oerr = zip.OpenReader(allJars[jarIdx])
			if oerr != nil {
				return nil, oerr
			}
			readers[jarIdx] = r
			idx := make(map[string]*zip.File, len(r.File))
			for _, f := range r.File {
				idx[f.Name] = f
			}
			entryIndex[jarIdx] = idx
		}
		f := entryIndex[jarIdx][class+".class"]
		if f == nil {
			return nil, fmt.Errorf("%s not in %s", class, filepath.Base(allJars[jarIdx]))
		}
		return readZipEntry(f)
	}
	jarPrefixes := make(map[int]string)
	supersKey := func(jarIdx int, class string) (string, bool) {
		if refsCache == nil {
			return "", false
		}
		prefix, ok := jarPrefixes[jarIdx]
		if !ok {
			info, err := os.Stat(allJars[jarIdx])
			if err != nil {
				return "", false
			}
			prefix = trimSupersPrefix(allJars[jarIdx], info.Size(), info.ModTime().UnixNano())
			jarPrefixes[jarIdx] = prefix
		}
		return prefix + class, true
	}
	for len(queue) > 0 {
		class := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, jarIdx := range owners[class] {
			if key, ok := supersKey(jarIdx, class); ok {
				if cached, hit := refsCache.data.Supers[key]; hit {
					for _, name := range cached {
						add(name)
					}
					continue
				}
			}
			data, rerr := libraryClassBytes(jarIdx, class)
			if rerr != nil {
				return nil, 0, 0, fmt.Errorf("reading reachable library class %s: %w", class, rerr)
			}
			super, ifaces, ok := classSupertypesLean(data)
			if !ok {
				return nil, 0, 0, fmt.Errorf("parsing reachable library class %s in %s", class, filepath.Base(allJars[jarIdx]))
			}
			if key, ok := supersKey(jarIdx, class); ok {
				refsCache.data.Supers[key] = append([]string{super}, ifaces...)
				refsCache.dirty = true
			}
			add(super)
			for _, iface := range ifaces {
				add(iface)
			}
		}
	}

	keepJar := make([]bool, len(allJars))
	for class := range needed {
		for _, jarIdx := range owners[class] {
			keepJar[jarIdx] = true
		}
	}
	for idx, jar := range libraryJars {
		// A jar with no classes costs R8 nothing to index and may
		// carry resources; keep it rather than guess.
		if keepJar[idx+1] || jarClassCounts[idx+1] == 0 {
			trimmed = append(trimmed, jar)
		}
	}
	return trimmed, len(trimmed), len(needed), nil
}
