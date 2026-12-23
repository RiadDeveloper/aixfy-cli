package commands

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// compile_cache.go — the compile-output content cache (M1,
// speed-mechanism round 2026-12-14).
//
// The compile stage (AIDL gen, Xtend gen, Kotlin/kapt, the javac
// pre-pass and the single annotation-processor pass) is a pure
// function of its inputs, but until now it re-ran in full on
// every rebuild that was not a fingerprint skip — including an
// edit-then-revert, a branch switch back, a fresh clone/copy of
// a project built before, and a --force repeat, where every
// downstream cache (R8, dex, strip, docs+blocks) already hit.
// Sandbox baseline: a KtBasic revert paid ~18s cold (the Kotlin
// JVM class loading) although nothing it produced was new.
//
// This cache stores the whole compile output bundle — the
// classes dir, the kapt dir (stubs), the AIDL/Xtend generated
// Java, components.json, component_build_infos.json and the
// aiwebres icon tree the processor stages — in the shared
// per-install cache, keyed by a SHA-256 of EVERYTHING that can
// change those bytes:
//
//   - every source file (Java/Kotlin/Xtend/AIDL): src-relative
//     path + content hash, in compile order;
//   - the compile classpath: every jar's content hash + file
//     name, IN ORDER (classpath order decides which copy of a
//     duplicated class the compilers see);
//   - the compiler/processor jars that will actually run
//     (processor, AixfyC or the KaptCli fallback jars, the
//     AixfyXtend driver or the Eclipse fallback jars, the aidl
//     tool binary, annotations.jar, a JDK tools.jar when one
//     rides on the engine classpath);
//   - the JDK identity string (`java -version` output — javac
//     and the Kotlin engine both run on it);
//   - the flag/config slice the compile reads: debug (-g),
//     min_sdk (CLI override included), java release / Kotlin
//     jvm-target, the pinned Kotlin version, kotlin/xtend
//     enablement, keepKotlin, the exact javac language args and
//     JVM args, GOOS/GOARCH;
//   - the project files the annotation processor reads beyond
//     the sources: the config file Go loaded plus every
//     aixfy.yml/yaml candidate the processor itself searches,
//     the merged AndroidManifest.xml (and the src/ one it falls
//     back to), the `xmls:` file contents it embeds, and the
//     assets/ tree it copies the component icon from;
//   - the processor env values that can reach the output
//     (AIXFY_VERSION / AIXFY_BUILT_WITH) and the JVM option env
//     vars (JAVA_TOOL_OPTIONS and friends — they can inject
//     compiler flags).
//
// The key deliberately does NOT hash the aixfy binary: the
// compiler/processor jar hashes already cover the tools that
// produce the bytes, so entries survive an Aixfy release (the
// R8/dex/strip caches key on buildstate.PipelineLogicVersion
// for the same reason; here the Go side only orchestrates). The
// trade-off is the pipeline-version constant below: a Go-side
// change to how the compilers are invoked (new flags, a new
// stage, a different output set) MUST bump it, or a stale entry
// could be served for inputs the new orchestration would
// compile differently. The explicit flag slice in the key
// covers the known knobs; the constant covers the rest.
//
// A hit restores the bundle byte-for-byte, replays the compiler
// log lines captured on the storing build (warnings included,
// folded exactly as they were), and regenerates the args files
// a real compile writes (javac_pre/javac/javac_proc, kotlinc,
// xtendc) so classpath checks and debugging see the same files.
// A corrupt, partial or hash-mismatched entry is a miss, never
// an error; a key that cannot be computed compiles uncached.
// The cache never fails a build.
//
// Expected shape (sandbox): revert/repeat/branch-switch builds
// drop the whole compile stage — KtBasic revert ~18s cold to
// the downstream-cache floor (~2.5s), Xtend ~5.7s to ~2s,
// AdMob ~4.6s to ~3s. A brand-new edit still misses, by
// construction: its classes have never existed.

const compileCacheVersion = "compile-cache-v1"

// compileCachePipelineVersion is bumped whenever the Go-side
// compile orchestration changes in a way that can change the
// output bytes for the same inputs (compiler flags constructed
// in Go, stage order, the captured output set). It is part of
// the key domain, so a bump orphans old entries instead of
// trusting them.
// v2 (2026-12-14): the processor pass names AixfyProcessor with
// -processor instead of letting javac ServiceLoader-discover
// processors across the whole compile classpath — a dependency
// jar's Processor service no longer runs in that pass, so cached
// outputs from the discovery shape must not be trusted.
const compileCachePipelineVersion = "compile-pipeline-v2"

// Caps for the shared compile cache dir. One entry is a
// project's own compiled classes + stubs + generated sources +
// metadata, deflated — typically well under a few MB (the
// dependencies never enter it). 48 entries / 256 MiB keeps
// several projects' recent shapes (current + revert + branch)
// without letting the cache grow unbounded on a phone.
// Eviction is least-recently-used: a hit touches the entry's
// accessed time, pruning drops the oldest-accessed first.
const (
	maxCompileCacheEntries = 48
	maxCompileCacheBytes   = 256 << 20
)

// compileCacheEntry is one entry's metadata: the stored zip's
// hash (verified on load), the compiler log lines to replay on
// a hit, and the creation/access times (prune order).
type compileCacheEntry struct {
	Version      string   `json:"version"`
	ZipSHA256    string   `json:"zipSha256"`
	LogLines     []string `json:"logLines,omitempty"`
	CreatedUnix  int64    `json:"createdUnix"`
	AccessedUnix int64    `json:"accessedUnix"`
}

// compileCacheDir is the shared per-install cache dir, next to
// the R8/strip caches, so `aixfy clean` (which wipes .AIXFY)
// does not throw it away and a fresh project copy still hits.
// Empty when there is no file service to resolve one: the cache
// is then disabled, never an error.
func compileCacheDir(fs *services.FileService) string {
	if fs == nil {
		return ""
	}
	return filepath.Join(buildstate.SharedCacheDir(fs), "compile-cache")
}

func compileCacheFilePaths(dir, key string) (zipPath, metaPath string) {
	return filepath.Join(dir, key+".zip"), filepath.Join(dir, key+".json")
}

// compileCacheSources is the source-file slice of the key: the
// four language lists compile() collected, in compile order.
type compileCacheSources struct {
	java, kt, aidl, xtend []string
}

// parallelCacheWork runs fn(i) for i in [0,n) on a worker
// pool, preserving no order of completion — callers write
// results into per-index slots and consume them in index
// order, so keys and assembled jars stay deterministic. Used
// for the hashing/read/verify phases of the compile and
// strip-entry caches: on a phone with several cores, hashing
// ~100 classpath jars or ~5,000 class entries serially is
// pure waiting. Small inputs run inline (goroutine overhead
// would cost more than the work).
func parallelCacheWork(n int, fn func(i int)) {
	if n < 16 {
		for i := 0; i < n; i++ {
			fn(i)
		}
		return
	}
	workers := runtime.NumCPU() * 2
	if workers < 2 {
		workers = 2
	}
	if workers > 16 {
		workers = 16
	}
	if workers > n {
		workers = n
	}
	jobs := make(chan int)
	done := make(chan struct{}, workers)
	for w := 0; w < workers; w++ {
		go func() {
			for i := range jobs {
				fn(i)
			}
			done <- struct{}{}
		}()
	}
	for i := 0; i < n; i++ {
		jobs <- i
	}
	close(jobs)
	for w := 0; w < workers; w++ {
		<-done
	}
}

// computeCompileCacheKey hashes everything that can change the
// compile output bytes (see the file header). Any component
// that cannot be hashed is an error; the caller then compiles
// uncached, exactly as before the cache existed.
func (bc *BuildCommand) computeCompileCacheKey(cfg *config.Config, classpath []string, srcs compileCacheSources, keepKotlin bool) (string, error) {
	if bc.fs == nil || bc.lib == nil {
		return "", fmt.Errorf("no file/lib service")
	}
	h := sha256.New()
	line := func(format string, args ...any) {
		fmt.Fprintf(h, format+"\n", args...)
	}
	line(compileCacheVersion)
	line("pipeline:%s", compileCachePipelineVersion)
	line("os:%s/%s", runtime.GOOS, runtime.GOARCH)

	hc := bc.fileHashCache()
	hashCached := func(what, path string) (string, error) {
		sha, err := hc.Hash(path)
		if err != nil {
			return "", fmt.Errorf("hashing %s %s for the compile cache key: %w", what, path, err)
		}
		return sha, nil
	}
	// hashPath hashes a file, or a whole directory tree
	// (relative path + content hash per file, sorted) when the
	// classpath entry is a directory.
	hashPath := func(what, path string) (string, error) {
		fi, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("stat %s %s for the compile cache key: %w", what, path, err)
		}
		if !fi.IsDir() {
			return hashCached(what, path)
		}
		dh := sha256.New()
		err = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(path, p)
			if err != nil {
				return err
			}
			sha, err := hashCached(what, p)
			if err != nil {
				return err
			}
			fmt.Fprintf(dh, "%s\x00%s\n", filepath.ToSlash(rel), sha)
			return nil
		})
		if err != nil {
			return "", err
		}
		return hex.EncodeToString(dh.Sum(nil)), nil
	}

	// Flag/config slice the compile reads. The whole aixfy.yml
	// is hashed below as well (the processor parses it), but the
	// CLI-side values (debug, the --minSdk override, keepKotlin
	// after the .kt-source flip) exist only here.
	line("debug:%v", bc.debugBuild)
	line("minSdk:%d", cfg.MinSDK)
	line("javaRelease:%d", cfg.JavaRelease())
	line("jvmTarget:%s", cfg.JvmTarget())
	line("kotlinVersion:%s", cfg.Kotlin.CompilerVersion)
	line("kotlinEnabled:%v", cfg.Kotlin.Enabled)
	line("xtend:%v", cfg.Xtend)
	line("keepKotlin:%v", keepKotlin)
	line("javacLangArgs:%s", strings.Join(bc.javaLangArgs(cfg), " "))
	line("jvmArgs:%s", strings.Join(fastJVMArgs(), " "))
	line("aixfyVersion:%s", utils.PackageVersion)
	line("builtWith:%s", utils.BuiltWithString)
	for _, envName := range []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS"} {
		line("env:%s=%s", envName, os.Getenv(envName))
	}
	line("jdk:%s", bc.r8CacheJDKString())

	// Sources: src-relative path + content, per language, in
	// the order compile() feeds them to the compilers. The
	// relative path (not the absolute one) is what a fresh
	// clone/copy shares with the original project.
	srcDir := bc.fs.SrcDir()
	groups := []struct {
		name  string
		files []string
	}{
		{"java", srcs.java}, {"kt", srcs.kt}, {"aidl", srcs.aidl}, {"xtend", srcs.xtend},
	}
	// Hash every source in parallel (results consumed in
	// group/file order below, so the key is unchanged).
	type srcHash struct {
		rel, sha string
		err      error
	}
	groupHashes := make([][]srcHash, len(groups))
	for gi, group := range groups {
		groupHashes[gi] = make([]srcHash, len(group.files))
	}
	{
		type job struct{ gi, fi int }
		var jobs []job
		for gi, group := range groups {
			for fi := range group.files {
				jobs = append(jobs, job{gi, fi})
			}
		}
		parallelCacheWork(len(jobs), func(i int) {
			j := jobs[i]
			f := groups[j.gi].files[j.fi]
			rel, err := filepath.Rel(srcDir, f)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				groupHashes[j.gi][j.fi].err = fmt.Errorf("source %s is not under src/ (%s)", f, srcDir)
				return
			}
			sha, err := sha256File(f)
			if err != nil {
				groupHashes[j.gi][j.fi].err = fmt.Errorf("hashing source %s for the compile cache key: %w", f, err)
				return
			}
			groupHashes[j.gi][j.fi] = srcHash{rel: filepath.ToSlash(rel), sha: sha}
		})
	}
	for gi, group := range groups {
		line("sources:%s:%d", group.name, len(group.files))
		for _, sh := range groupHashes[gi] {
			if sh.err != nil {
				return "", sh.err
			}
			line("src:%s:%s", sh.rel, sh.sha)
		}
	}

	// Compile classpath, in order, name + content per entry.
	// Hashing runs in parallel; the key lines stay in
	// classpath order.
	line("classpath:%d", len(classpath))
	cpHashes := make([]string, len(classpath))
	cpErrs := make([]error, len(classpath))
	parallelCacheWork(len(classpath), func(i int) {
		cpHashes[i], cpErrs[i] = hashPath("classpath entry", classpath[i])
	})
	for i, jar := range classpath {
		if cpErrs[i] != nil {
			return "", cpErrs[i]
		}
		line("cp:%s:%s", filepath.Base(jar), cpHashes[i])
	}

	// The tools that will actually run.
	procJar, err := bc.lib.ProcessorJar()
	if err != nil {
		return "", fmt.Errorf("locating the processor jar for the compile cache key: %w", err)
	}
	if sha, err := hashCached("processor jar", procJar); err != nil {
		return "", err
	} else {
		line("processor:%s:%s", filepath.Base(procJar), sha)
	}
	if annJar, err := bc.fs.ResolveFilePath("runtime", "annotations.jar"); err == nil {
		if sha, err := hashCached("annotations jar", annJar); err != nil {
			return "", err
		} else {
			line("annotations:%s", sha)
		}
	} else {
		line("annotations:absent")
	}
	if len(srcs.kt) > 0 {
		if aixfycCp, err := bc.lib.AixfycClasspath(); err == nil && len(aixfycCp) > 0 {
			// Driver + every engine jar, in classpath order: an
			// engine-only change must invalidate the cache exactly
			// like a driver change (the split made them separate
			// files; the old fat jar hashed as one).
			for _, jar := range aixfycCp {
				sha, err := hashCached("AixfyC jar", jar)
				if err != nil {
					return "", err
				}
				line("kotlin-engine:aixfyc:%s:%s", filepath.Base(jar), sha)
			}
		} else {
			// KaptCli fallback: the kotlinc + kapt jars it
			// will run, in order.
			kotlincJars, err := bc.lib.KotlincJars(cfg.Kotlin.CompilerVersion)
			if err != nil {
				return "", fmt.Errorf("locating the kotlinc jars for the compile cache key: %w", err)
			}
			kaptJars, err := bc.lib.KaptJars(cfg.Kotlin.CompilerVersion)
			if err != nil {
				return "", fmt.Errorf("locating the kapt jars for the compile cache key: %w", err)
			}
			line("kotlin-engine:kaptcli")
			for _, jar := range append(append([]string(nil), kotlincJars...), kaptJars...) {
				sha, err := hashCached("kotlin engine jar", jar)
				if err != nil {
					return "", err
				}
				line("kotlin-jar:%s:%s", filepath.Base(jar), sha)
			}
		}
		// A JDK tools.jar rides on the Kotlin engine classpath
		// when one exists (pre-JDK-9 layout); hash it so its
		// presence/content is part of the key either way.
		toolsJar := ""
		if jh, err := bc.fs.JavaHomeDir(); err == nil {
			tj := filepath.Join(jh, "lib", "tools.jar")
			if _, err := os.Stat(tj); err == nil {
				toolsJar = tj
			}
		}
		if toolsJar != "" {
			sha, err := hashCached("tools jar", toolsJar)
			if err != nil {
				return "", err
			}
			line("tools-jar:%s", sha)
		} else {
			line("tools-jar:absent")
		}
	}
	if len(srcs.xtend) > 0 {
		if driverCp, err := bc.lib.AixfyXtendClasspath(); err == nil && len(driverCp) > 0 {
			// Driver + engine jar: an engine-only change must
			// invalidate the cache exactly like a driver change.
			for _, jar := range driverCp {
				sha, err := hashCached("AixfyXtend jar", jar)
				if err != nil {
					return "", err
				}
				line("xtend-engine:driver:%s:%s", filepath.Base(jar), sha)
			}
		} else {
			compilerJars, err := bc.lib.XtendCompilerJars()
			if err != nil {
				return "", fmt.Errorf("locating the Xtend compiler jars for the compile cache key: %w", err)
			}
			line("xtend-engine:eclipse")
			for _, jar := range compilerJars {
				sha, err := hashCached("Xtend compiler jar", jar)
				if err != nil {
					return "", err
				}
				line("xtend-jar:%s:%s", filepath.Base(jar), sha)
			}
		}
	}
	if len(srcs.aidl) > 0 {
		tool, err := findAidlTool(bc.fs)
		if err != nil {
			return "", fmt.Errorf("locating the aidl tool for the compile cache key: %w", err)
		}
		sha, err := hashCached("aidl tool", tool)
		if err != nil {
			return "", err
		}
		line("aidl:%s:%s:%s", filepath.Base(tool), aidlToolVersion(bc.fs), sha)
	}

	// Project files the processor reads beyond the sources.
	// The config Go loaded (a --yml override included) plus
	// every candidate the processor itself searches in the
	// project root, in its search order, existence included.
	if sha, err := sha256File(bc.fs.ConfigFile()); err != nil {
		return "", fmt.Errorf("hashing the config file for the compile cache key: %w", err)
	} else {
		line("config:%s:%s", filepath.Base(bc.fs.ConfigFile()), sha)
	}
	for _, name := range []string{"aixfy.yml", "aixfy.yaml", "AIXFY.yml", "AIXFY.yaml"} {
		p := filepath.Join(bc.fs.Cwd, name)
		if sha, err := sha256File(p); err == nil {
			line("processor-config:%s:%s", name, sha)
		} else {
			line("processor-config:%s:absent", name)
		}
	}
	// The merged manifest the processor prefers, and the src/
	// manifest it falls back to.
	for _, m := range []struct{ name, path string }{
		{"merged-manifest", filepath.Join(bc.fs.BuildFilesDir(), "AndroidManifest.xml")},
		{"src-manifest", filepath.Join(bc.fs.SrcDir(), "AndroidManifest.xml")},
	} {
		if sha, err := sha256File(m.path); err == nil {
			line("%s:%s", m.name, sha)
		} else {
			line("%s:absent", m.name)
		}
	}
	// The `xmls:` contents the processor embeds.
	line("xmls:%d", len(cfg.Xmls))
	for _, entry := range cfg.Xmls {
		sha, err := sha256File(filepath.Join(bc.fs.Cwd, filepath.FromSlash(entry)))
		if err != nil {
			return "", fmt.Errorf("hashing xmls file %s for the compile cache key: %w", entry, err)
		}
		line("xml:%s:%s", entry, sha)
	}
	// The assets/ tree: the processor copies the component
	// icon out of it into aiwebres/. Hash the whole tree
	// (sorted relative paths + contents) rather than guessing
	// which file the iconName annotations name.
	assetsDir := filepath.Join(bc.fs.Cwd, "assets")
	if fi, err := os.Stat(assetsDir); err == nil && fi.IsDir() {
		var assetFiles []string
		err := filepath.WalkDir(assetsDir, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				assetFiles = append(assetFiles, p)
			}
			return nil
		})
		if err != nil {
			return "", fmt.Errorf("listing assets for the compile cache key: %w", err)
		}
		sort.Strings(assetFiles)
		line("assets:%d", len(assetFiles))
		assetHashes := make([]string, len(assetFiles))
		assetErrs := make([]error, len(assetFiles))
		parallelCacheWork(len(assetFiles), func(i int) {
			assetHashes[i], assetErrs[i] = hashCached("asset", assetFiles[i])
		})
		for i, p := range assetFiles {
			rel, err := filepath.Rel(assetsDir, p)
			if err != nil {
				return "", err
			}
			if assetErrs[i] != nil {
				return "", assetErrs[i]
			}
			line("asset:%s:%s", filepath.ToSlash(rel), assetHashes[i])
		}
	} else {
		line("assets:absent")
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// compileCacheOutputRoots maps each captured output tree to
// its prefix inside the entry zip. The raw/ entries are the
// processor's staging outputs (metadata + icon); everything
// else under raw/ is staged later by Go and must not be
// captured here.
func (bc *BuildCommand) compileCacheOutputRoots() []struct{ prefix, dir string } {
	raw := bc.fs.BuildRawDir()
	return []struct{ prefix, dir string }{
		{"classes", bc.fs.BuildClassesDir()},
		{"kapt", bc.fs.BuildKaptDir()},
		{"gen-aidl", bc.fs.BuildGenAidlDir()},
		{"gen-xtend", bc.fs.BuildGenXtendDir()},
		{"raw/aiwebres", filepath.Join(raw, "aiwebres")},
	}
}

// compileCacheOutputFiles are the single files captured beside
// the trees above.
func (bc *BuildCommand) compileCacheOutputFiles() []struct{ name, path string } {
	raw := bc.fs.BuildRawDir()
	return []struct{ name, path string }{
		{"raw/components.json", filepath.Join(raw, "components.json")},
		{"raw/files/component_build_infos.json", filepath.Join(raw, "files", "component_build_infos.json")},
	}
}

// packCompileCacheOutputs zips the compile output bundle.
// Entry order is deterministic (roots in declared order, files
// sorted within each) and timestamps are pinned, so packing
// the same outputs twice yields the same zip bytes.
func (bc *BuildCommand) packCompileCacheOutputs() ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetModTime(utils.ReproducibleTime())
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	for _, root := range bc.compileCacheOutputRoots() {
		var files []string
		if _, err := os.Stat(root.dir); err == nil {
			err := filepath.WalkDir(root.dir, func(p string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if !d.IsDir() {
					files = append(files, p)
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
		sort.Strings(files)
		for _, p := range files {
			rel, err := filepath.Rel(root.dir, p)
			if err != nil {
				return nil, err
			}
			if err := add(root.prefix+"/"+filepath.ToSlash(rel), p); err != nil {
				return nil, err
			}
		}
	}
	for _, f := range bc.compileCacheOutputFiles() {
		if err := add(f.name, f.path); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// unpackCompileCacheOutputs restores a packed bundle into the
// build dirs compile() just cleaned. Every entry name must sit
// under a known output prefix and must not escape it; anything
// else rejects the whole entry (the caller then compiles for
// real). The metadata files must both be present — a bundle
// without them is not a successful compile's output.
func (bc *BuildCommand) unpackCompileCacheOutputs(zipBytes []byte) error {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return err
	}
	destFor := func(name string) (string, bool) {
		for _, f := range bc.compileCacheOutputFiles() {
			if name == f.name {
				return f.path, true
			}
		}
		for _, root := range bc.compileCacheOutputRoots() {
			if strings.HasPrefix(name, root.prefix+"/") {
				rel := strings.TrimPrefix(name, root.prefix+"/")
				if rel == "" || strings.Contains(rel, "..") {
					return "", false
				}
				return filepath.Join(root.dir, filepath.FromSlash(rel)), true
			}
		}
		return "", false
	}
	seen := map[string]bool{}
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "/") {
			continue
		}
		dest, ok := destFor(f.Name)
		if !ok {
			return fmt.Errorf("compile cache entry holds unexpected file %q", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		if err := writeFileAtomic(dest, data, 0644); err != nil {
			return err
		}
		seen[f.Name] = true
	}
	for _, f := range bc.compileCacheOutputFiles() {
		if !seen[f.name] {
			return fmt.Errorf("compile cache entry is missing %s", f.name)
		}
	}
	return nil
}

// loadCompileCacheEntry reads and verifies one entry: the
// metadata must parse and name this version, and the stored
// zip must hash to the recorded value. ANY failure is an
// error — the caller treats it as a miss, never a build
// failure.
func loadCompileCacheEntry(dir, key string) (*compileCacheEntry, []byte, error) {
	zipPath, metaPath := compileCacheFilePaths(dir, key)
	rawMeta, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, nil, err
	}
	var meta compileCacheEntry
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		return nil, nil, fmt.Errorf("corrupt compile cache metadata %s: %w", metaPath, err)
	}
	if meta.Version != compileCacheVersion {
		return nil, nil, fmt.Errorf("compile cache entry %s is version %q, want %q", key, meta.Version, compileCacheVersion)
	}
	zipBytes, err := os.ReadFile(zipPath)
	if err != nil {
		return nil, nil, err
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(zipBytes)); got != meta.ZipSHA256 {
		return nil, nil, fmt.Errorf("compile cache zip %s hashes %s, metadata says %s", zipPath, got, meta.ZipSHA256)
	}
	return &meta, zipBytes, nil
}

// storeCompileCacheEntry writes one entry atomically per file,
// then prunes. A crash between the renames leaves a partial
// entry, which loadCompileCacheEntry rejects as a miss.
func storeCompileCacheEntry(dir, key string, zipBytes []byte, meta *compileCacheEntry) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	zipPath, metaPath := compileCacheFilePaths(dir, key)
	now := time.Now().Unix()
	meta.Version = compileCacheVersion
	meta.ZipSHA256 = fmt.Sprintf("%x", sha256.Sum256(zipBytes))
	if meta.CreatedUnix == 0 {
		meta.CreatedUnix = now
	}
	meta.AccessedUnix = now
	rawMeta, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(zipPath, zipBytes, 0644); err != nil {
		return err
	}
	if err := writeFileAtomic(metaPath, rawMeta, 0644); err != nil {
		return err
	}
	pruneCompileCache(dir, key)
	return nil
}

// pruneCompileCache drops the least-recently-used entries
// while the dir holds more than the caps. keepKey (the entry
// just stored or just hit) is never pruned by its own store.
// Best-effort, like pruneR8Cache.
func pruneCompileCache(dir, keepKey string) {
	metas, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(metas) == 0 {
		return
	}
	type entry struct {
		key      string
		accessed int64
		bytes    int64
	}
	var entries []entry
	var total int64
	for _, metaPath := range metas {
		key := strings.TrimSuffix(filepath.Base(metaPath), ".json")
		zipPath, _ := compileCacheFilePaths(dir, key)
		var size int64
		for _, p := range []string{metaPath, zipPath} {
			if st, err := os.Stat(p); err == nil {
				size += st.Size()
			}
		}
		accessed := int64(0)
		if raw, err := os.ReadFile(metaPath); err == nil {
			var meta compileCacheEntry
			if json.Unmarshal(raw, &meta) == nil {
				accessed = meta.AccessedUnix
				if accessed == 0 {
					accessed = meta.CreatedUnix
				}
			}
		}
		if accessed == 0 {
			if st, err := os.Stat(metaPath); err == nil {
				accessed = st.ModTime().Unix()
			}
		}
		entries = append(entries, entry{key: key, accessed: accessed, bytes: size})
		total += size
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].accessed != entries[j].accessed {
			return entries[i].accessed < entries[j].accessed
		}
		return entries[i].key < entries[j].key
	})
	for len(entries) > maxCompileCacheEntries || total > maxCompileCacheBytes {
		// Oldest-accessed first, but never the entry this
		// prune was triggered by.
		idx := -1
		for i, e := range entries {
			if e.key != keepKey {
				idx = i
				break
			}
		}
		if idx < 0 {
			return
		}
		victim := entries[idx]
		entries = append(entries[:idx], entries[idx+1:]...)
		total -= victim.bytes
		zipPath, metaPath := compileCacheFilePaths(dir, victim.key)
		os.Remove(zipPath)
		os.Remove(metaPath)
	}
}

// touchCompileCacheEntry records a hit for LRU pruning.
// Best-effort: a failed touch only risks an earlier prune.
func touchCompileCacheEntry(dir, key string, meta *compileCacheEntry) {
	meta.AccessedUnix = time.Now().Unix()
	rawMeta, err := json.Marshal(meta)
	if err != nil {
		return
	}
	_, metaPath := compileCacheFilePaths(dir, key)
	_ = writeFileAtomic(metaPath, rawMeta, 0644)
}

// tryCompileCacheHit restores a cached compile bundle and
// replays its compiler log lines. Any miss or failure reports
// false — the caller has already cleaned the output dirs, and
// a failed restore may have written some of them, so the
// caller re-cleans before compiling for real. Never an error.
func (bc *BuildCommand) tryCompileCacheHit(key string) bool {
	if bc.forceRebuild {
		return false // -f: rebuild from scratch, no cache reuse
	}
	dir := compileCacheDir(bc.fs)
	if dir == "" {
		return false
	}
	t0 := time.Now()
	var meta *compileCacheEntry
	var zipBytes []byte
	var err error
	hitDir := dir
	dirs := phaseCacheDirs(bc.fs, dir)
	for _, d := range dirs {
		meta, zipBytes, err = loadCompileCacheEntry(d, key)
		if err == nil {
			hitDir = d
			for _, other := range dirs {
				if other != d {
					m := *meta
					_ = storeCompileCacheEntry(other, key, zipBytes, &m)
				}
			}
			break
		}
	}
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Compile cache miss (key %s): %v", shortR8Key(key), err))
		return false
	}
	if err := bc.unpackCompileCacheOutputs(zipBytes); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Compile cache hit for key %s but the bundle could not be restored (%v) — compiling", shortR8Key(key), err))
		return false
	}
	touchCompileCacheEntry(hitDir, key, meta)
	for _, line := range meta.LogLines {
		bc.logLine(line)
	}
	bc.profile("compile cache hit", t0)
	bc.lgr.Info("Compile cache reused — sources and libraries are unchanged since the last compile")
	bc.lgr.Dbg(fmt.Sprintf("Compile cache key %s", shortR8Key(key)))
	return true
}

// storeCompileCacheResult persists the finished compile bundle
// under key with the compiler log lines captured during the
// compile. Best-effort: a failure is logged at debug level and
// the build is unaffected. A compile that produced no
// metadata (components.json missing — the build is about to
// fail in Run with the clear message) is never stored.
func (bc *BuildCommand) storeCompileCacheResult(key string, logLines []string) {
	dir := compileCacheDir(bc.fs)
	if dir == "" {
		return
	}
	for _, f := range bc.compileCacheOutputFiles() {
		if _, err := os.Stat(f.path); err != nil {
			bc.lgr.Dbg(fmt.Sprintf("Compile cache store skipped: %s was not produced", f.name))
			return
		}
	}
	zipBytes, err := bc.packCompileCacheOutputs()
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Compile cache store skipped: cannot pack the compile outputs: %v", err))
		return
	}
	for _, d := range phaseCacheDirs(bc.fs, dir) {
		meta := &compileCacheEntry{LogLines: logLines}
		if err := storeCompileCacheEntry(d, key, zipBytes, meta); err != nil {
			bc.lgr.Dbg(fmt.Sprintf("Compile cache store failed (%v) — the build is unaffected, the next build just recompiles", err))
		}
	}
}

// regenerateCompileArgsFiles rewrites the args files a real
// compile leaves behind (javac_pre.args + javac.args,
// javac_proc.args, kotlinc.args, xtendc.args) after a cache
// hit, so the classpath check script and a human debugging the
// build see the same files either way. Best-effort: the .aix
// does not depend on them, so a failure only logs at debug.
func (bc *BuildCommand) regenerateCompileArgsFiles(cfg *config.Config, classpath []string, srcs compileCacheSources) {
	// The processor pass sees the Java sources plus the
	// AIDL/Xtend-generated Java, exactly like compile().
	javaFiles := append([]string(nil), srcs.java...)
	for _, genDir := range []string{bc.fs.BuildGenAidlDir(), bc.fs.BuildGenXtendDir()} {
		var generated []string
		_ = filepath.WalkDir(genDir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".java") {
				generated = append(generated, p)
			}
			return nil
		})
		sort.Strings(generated)
		javaFiles = append(javaFiles, generated...)
	}
	if _, _, err := bc.prepareJavacPrePass(cfg, classpath, javaFiles); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Compile cache hit: could not regenerate the javac args files: %v", err))
	}
	if _, _, err := bc.prepareProcessorPass(cfg, classpath, javaFiles); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Compile cache hit: could not regenerate the processor args file: %v", err))
	}
	if len(srcs.kt) > 0 {
		if procJar, err := bc.lib.ProcessorJar(); err == nil {
			args := []string{
				"--out", getShortPath(bc.fs.BuildClassesDir()),
				"--cp", strings.Join(shortPaths(append(append([]string(nil), classpath...), procJar)), getCpSeparator()),
				"--kapt-cp", getShortPath(procJar),
				"--kapt-out", getShortPath(bc.fs.BuildKaptDir()),
				"--jvm-target", cfg.JvmTarget(),
				"--kotlin-ver", cfg.Kotlin.CompilerVersion,
				"--src",
			}
			args = append(args, shortPaths(srcs.kt)...)
			if err := writeArgsFile(bc.fs.KotlincArgsFile(), args); err != nil {
				bc.lgr.Dbg(fmt.Sprintf("Compile cache hit: could not regenerate the kotlinc args file: %v", err))
			}
		}
	}
	if len(srcs.xtend) > 0 {
		if tmpDir, err := xtendTempDir(bc.fs); err == nil {
			argsFile := filepath.Join(bc.fs.BuildFilesDir(), "xtendc.args")
			if err := writeArgsFile(argsFile, aixfyXtendDriverArgs(classpath, bc.xtendSrcDirs(), bc.fs.BuildGenXtendDir(), tmpDir)); err != nil {
				bc.lgr.Dbg(fmt.Sprintf("Compile cache hit: could not regenerate the Xtend args file: %v", err))
			}
		}
	}
}

// compileCacheHitPredicted reports whether compile() will
// restore from the compile cache, computing (and memoizing)
// the key early. The pre-compile checks use it to gate the
// javac-daemon prefetch: warming a daemon an all-cache-hit
// build never uses is pure CPU contention on the critical
// path (measured 2026-12-14: AdMob --force all-hit 2.04s with
// a cold javac daemon warming unused vs 1.28s warm, 1.5-CPU
// sandbox). Prediction is exact, not heuristic: same key
// function, same classpath (the caller only predicts when the
// classpath cannot change before compile()), effective
// keepKotlin including compile()'s .kt-source flip. A corrupt
// entry predicts hit and then misses in compile(), whose own
// prefetch still runs — only the warmup starts later, on a
// path that already failed its cache. Any prediction failure
// reports false (prefetch exactly as before).
func (bc *BuildCommand) compileCacheHitPredicted(cfg *config.Config, classpath []string) bool {
	javaFiles, ktFiles, aidlFiles, xtendFiles, err := listSourceFiles(bc.fs.SrcDir())
	if err != nil {
		return false
	}
	srcs := compileCacheSources{java: javaFiles, kt: ktFiles, aidl: aidlFiles, xtend: xtendFiles}
	key, err := bc.computeCompileCacheKey(cfg, classpath, srcs, bc.keepKotlin || len(ktFiles) > 0)
	if err != nil {
		return false
	}
	bc.compileCacheKeyMemo = key
	bc.compileCacheKeyMemoClasspath = append([]string(nil), classpath...)
	dir := compileCacheDir(bc.fs)
	if dir == "" {
		return false
	}
	for _, d := range phaseCacheDirs(bc.fs, dir) {
		zipPath, metaPath := compileCacheFilePaths(d, key)
		if _, err := os.Stat(metaPath); err != nil {
			continue
		}
		if _, err := os.Stat(zipPath); err != nil {
			continue
		}
		return true
	}
	return false
}
