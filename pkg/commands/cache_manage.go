package commands

// Cache management seam (2026-12-25): `aixfy cache` grew from a
// shared-cache status line into the one place that can see and
// clear every cache Aixfy keeps, so the Android app's storage
// screen (and a human at a terminal) never has to guess paths:
//
//	aixfy cache list --format=json        categories + sizes
//	aixfy cache deps --format=json        downloaded libraries
//	aixfy cache clear <category>          clear one category
//	aixfy cache deps remove <g:a:v>       remove one library
//	aixfy cache deps prune [--dry-run]    deps-clean pruning
//
// The JSON is the contract: the Java side renders exactly what
// these objects say and never resolves a cache path itself.
// Every path here comes from the existing helpers
// (dependencyStoreDir, FileService.SharedCacheDir,
// gradleUserHomes, ResolveLibPath) — the same resolution the
// build itself uses, on every layout (new, old lib/, Android
// app-private).
//
// Safety rules, in order:
//   - The category name is the only user input; paths are never
//     taken from the command line. Unknown categories refuse.
//   - Clearing takes the build lock (in a project) plus, for
//     machine-shared categories, the store-clean lock and the
//     live-build-marker scan — the same exclusion `deps clean`
//     uses, so a clear never deletes under a running build.
//   - temp refuses while a warm daemon is running (its state
//     and sockets live there).
//   - The tool tree, keystores, tokens and the project's own
//     deps/ files are never targets: build/index clear only
//     known cache entries inside cache/, project clear only
//     .AIXFY/build + .AIXFY/cache (deps.json, last_sync.json,
//     the resolution snapshot and .AIXFY/apk/debug.keystore
//     stay), gradle clear keeps init.d/ and gradle.properties.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"

	"github.com/spf13/cobra"
)

// phaseCacheDirNames are the phase-output cache directories
// inside the shared cache dir (see r8_cache.go phaseCacheDirs):
// compile, R8, ProGuard, dex, strip, trim, docs/blocks. The
// "build" category is exactly these — never the whole cache/
// directory, which also holds the index files and dev boxes.
var phaseCacheDirNames = []string{
	"compile-cache",
	"r8-cache",
	"proguard-cache",
	"dex-cache",
	"strip-cache",
	"strip-entry-cache",
	"trim-cache",
	"docs-blocks-cache",
	"block-png-cache",
}

// indexCacheFileNames are the derived index/result files inside
// the shared cache dir: fingerprint, jar-scan, classpath and
// friends. The dependency boxes (ai2-provided-deps.json,
// build-libs.json) are deliberately NOT here — they are the
// record of what was resolved, not a derived index, and
// clearing them would force a full dev-deps re-sync.
var indexCacheFileNames = []string{
	"fingerprint-cache.json",
	"jarscan-cache.gob",
	"jarscan-cache.json",
	"classpath-jars-cache.json",
	"classpath-dedupe-results.json",
	"analyzer-depscan-cache.json",
	"kotlin-ref-cache.gob",
	"trim-refs-cache.gob",
	"jar-verify-cache.json",
	"library-trio-results.json",
	"upgrade-check.json",
}

// gradleClearDirNames are the Gradle user-home entries a clear
// removes. init.d/ and gradle.properties stay: they are user
// configuration (the sandbox proxy init script lives there),
// not cache. Distribution directories (gradle-<version>) are
// matched separately in gradleClearTargets.
var gradleClearDirNames = []string{
	"caches",
	"daemon",
	"native",
	"notifications",
	"tmp",
	"wrapper",
}

type cacheCategoryJSON struct {
	Name      string   `json:"name"`
	Path      string   `json:"path"`
	Paths     []string `json:"paths"`
	Bytes     int64    `json:"bytes"`
	Files     int      `json:"files"`
	Clearable bool     `json:"clearable"`
	Warning   string   `json:"warning"`
}

type cacheListJSON struct {
	Command    string              `json:"command"`
	OK         bool                `json:"ok"`
	Categories []cacheCategoryJSON `json:"categories"`
	TotalBytes int64               `json:"totalBytes"`
	TotalFiles int                 `json:"totalFiles"`
}

type cacheDepJSON struct {
	Group     string   `json:"group"`
	Artifact  string   `json:"artifact"`
	Version   string   `json:"version"`
	Bytes     int64    `json:"bytes"`
	Locations []string `json:"locations"`
	UsedBy    []string `json:"usedBy"`
}

type cacheDepsJSON struct {
	Command      string         `json:"command"`
	OK           bool           `json:"ok"`
	Dependencies []cacheDepJSON `json:"dependencies"`
	TotalBytes   int64          `json:"totalBytes"`
}

type cacheClearJSON struct {
	Command      string `json:"command"`
	OK           bool   `json:"ok"`
	Category     string `json:"category"`
	RemovedFiles int    `json:"removedFiles"`
	FreedBytes   int64  `json:"freedBytes"`
}

type cacheDepRemoveJSON struct {
	Command              string   `json:"command"`
	OK                   bool     `json:"ok"`
	Coordinate           string   `json:"coordinate"`
	RemovedFiles         int      `json:"removedFiles"`
	FreedBytes           int64    `json:"freedBytes"`
	LocationsRemoved     []string `json:"locationsRemoved"`
	SnapshotsInvalidated int      `json:"snapshotsInvalidated"`
}

type cacheDepPruneJSON struct {
	Command      string `json:"command"`
	OK           bool   `json:"ok"`
	DryRun       bool   `json:"dryRun"`
	RemovedFiles int    `json:"removedFiles"`
	FreedBytes   int64  `json:"freedBytes"`
	KeptFiles    int    `json:"keptFiles"`
}

// cacheTarget is one path a category clear deletes: the path
// itself, or (contentsOnly) everything inside it, keeping the
// directory — the store and temp dirs themselves stay, so
// nothing has to recreate them under a running daemon/tool.
type cacheTarget struct {
	path         string
	contentsOnly bool
}

type cacheCategoryDef struct {
	name      string
	path      string
	paths     []string
	targets   []cacheTarget
	clearable bool
	warning   string
	shared    bool // machine-shared: store-clean lock + marker scan
}

// cachePaths is every resolved cache location for one run.
type cachePaths struct {
	fs          *services.FileService
	store       string
	sharedCache string
	gradleHomes []string
	tempDir     string
	inProject   bool
}

func resolveCachePaths(fs *services.FileService) cachePaths {
	cp := cachePaths{
		fs:          fs,
		store:       dependencyStoreDir(),
		sharedCache: fs.SharedCacheDir(),
		gradleHomes: gradleUserHomes(),
	}
	// temp/ sits under the tool root (compilerTempDir,
	// daemon state dirs); without a tool tree it is the
	// per-user data dir's temp (where upgrade stages). The
	// OS temp dir / $TMPDIR is shared with every other app
	// and is never a clear target.
	if root, ok := fs.ResolveLibPath(); ok && root != "" {
		cp.tempDir = filepath.Join(root, "temp")
	} else {
		cp.tempDir = filepath.Join(fs.AIXFYHomeDir, "temp")
	}
	if _, err := os.Stat(fs.ConfigFile()); err == nil {
		cp.inProject = true
	}
	return cp
}

func (cp cachePaths) categories() []cacheCategoryDef {
	var defs []cacheCategoryDef

	defs = append(defs, cacheCategoryDef{
		name:      "dependencies",
		path:      cp.store,
		paths:     []string{cp.store},
		targets:   []cacheTarget{{path: cp.store, contentsOnly: true}},
		clearable: cp.store != "",
		shared:    true,
		warning:   "Downloaded libraries are deleted; the next sync re-downloads them, so it needs the network. Files in a project's deps/ folder are not touched.",
	})

	// build: the phase-output caches, in the shared cache dir
	// and in AIXFY_SHARED_CACHE when set.
	buildTargets := []cacheTarget{}
	buildPaths := []string{cp.sharedCache}
	for _, name := range phaseCacheDirNames {
		buildTargets = append(buildTargets, cacheTarget{path: filepath.Join(cp.sharedCache, name)})
	}
	buildWarning := "The next build re-runs its compile/shrink/dex phases instead of reusing cached results. Nothing is re-downloaded."
	if shared := os.Getenv("AIXFY_SHARED_CACHE"); shared != "" {
		buildPaths = append(buildPaths, shared)
		for _, name := range phaseCacheDirNames {
			buildTargets = append(buildTargets, cacheTarget{path: filepath.Join(shared, name)})
		}
		buildWarning += " Includes the AIXFY_SHARED_CACHE folder, which other machines may share."
	}
	defs = append(defs, cacheCategoryDef{
		name:      "build",
		path:      cp.sharedCache,
		paths:     buildPaths,
		targets:   buildTargets,
		clearable: true,
		shared:    true,
		warning:   buildWarning,
	})

	indexTargets := []cacheTarget{}
	for _, name := range indexCacheFileNames {
		indexTargets = append(indexTargets, cacheTarget{path: filepath.Join(cp.sharedCache, name)})
	}
	defs = append(defs, cacheCategoryDef{
		name:      "index",
		path:      cp.sharedCache,
		paths:     []string{cp.sharedCache},
		targets:   indexTargets,
		clearable: true,
		shared:    true,
		warning:   "Derived indexes (fingerprint, jar scan, classpath) are rebuilt on the next build, which is slower once. Dependency records are kept.",
	})

	gradlePath := ""
	if len(cp.gradleHomes) > 0 {
		gradlePath = cp.gradleHomes[0]
	}
	defs = append(defs, cacheCategoryDef{
		name:      "gradle",
		path:      gradlePath,
		paths:     cp.gradleHomes,
		targets:   gradleClearTargets(cp.gradleHomes),
		clearable: len(cp.gradleHomes) > 0,
		shared:    true,
		warning:   "Gradle's module cache and downloaded distribution are deleted; the next Gradle sync re-extracts and re-downloads, and an idle Gradle daemon may need one restart. init.d and gradle.properties are kept.",
	})

	// project: this project's build intermediates and phase
	// cache mirrors only. deps.json, last_sync.json, the
	// resolution snapshot, .AIXFY/apk (debug keystore) and
	// deps/ all stay.
	projectDir := cp.fs.DotAIXFYDir()
	projectTargets := []cacheTarget{
		{path: filepath.Join(projectDir, "build")},
		{path: filepath.Join(projectDir, "cache")},
	}
	if scratch := cp.fs.BuildScratchDir(); scratch != "" {
		projectTargets = append(projectTargets, cacheTarget{path: filepath.Dir(scratch)})
	}
	projectWarning := "This project's build intermediates are deleted; the next build is a full build. Dependencies, deps/ files and the debug keystore are kept."
	if !cp.inProject {
		projectWarning = "Not inside an Aixfy project — run this in a project folder to clear its build intermediates."
	}
	defs = append(defs, cacheCategoryDef{
		name:      "project",
		path:      projectDir,
		paths:     []string{projectDir},
		targets:   projectTargets,
		clearable: cp.inProject,
		shared:    false,
		warning:   projectWarning,
	})

	defs = append(defs, cacheCategoryDef{
		name:      "temp",
		path:      cp.tempDir,
		paths:     []string{cp.tempDir},
		targets:   []cacheTarget{{path: cp.tempDir, contentsOnly: true}},
		clearable: true,
		shared:    true,
		warning:   "Compiler and daemon temp files are deleted. Refused while a warm daemon is running — stop the daemons first.",
	})

	return defs
}

// gradleClearTargets lists what a gradle clear deletes in each
// Gradle user home: the known cache dirs plus distribution
// directories (gradle-<version>) and their lock files.
func gradleClearTargets(homes []string) []cacheTarget {
	var targets []cacheTarget
	for _, home := range homes {
		for _, name := range gradleClearDirNames {
			targets = append(targets, cacheTarget{path: filepath.Join(home, name)})
		}
		entries, err := os.ReadDir(home)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, "gradle-") && (e.IsDir() || strings.HasSuffix(name, ".lock")) {
				targets = append(targets, cacheTarget{path: filepath.Join(home, name)})
			}
		}
	}
	return targets
}

// countCachePath sums bytes/files under path without following
// symlinks. A missing path counts zero.
func countCachePath(path string) (int64, int) {
	var bytes int64
	var files int
	info, err := os.Lstat(path)
	if err != nil {
		return 0, 0
	}
	if !info.IsDir() {
		return info.Size(), 1
	}
	_ = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		files++
		if fi, err := d.Info(); err == nil {
			bytes += fi.Size()
		}
		return nil
	})
	return bytes, files
}

// dedupeCacheTargets drops targets already covered by an
// earlier, wider target, so counting never double-counts (an
// AIXFY_SHARED_CACHE pointing at the shared cache dir, say).
func dedupeCacheTargets(targets []cacheTarget) []cacheTarget {
	sorted := append([]cacheTarget(nil), targets...)
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i].path) < len(sorted[j].path) })
	var kept []cacheTarget
	for _, t := range sorted {
		if t.path == "" {
			continue
		}
		covered := false
		for _, k := range kept {
			if t.path == k.path || strings.HasPrefix(t.path, k.path+string(os.PathSeparator)) {
				covered = true
				break
			}
		}
		if !covered {
			kept = append(kept, t)
		}
	}
	return kept
}

func (d cacheCategoryDef) measure() cacheCategoryJSON {
	var bytes int64
	var files int
	for _, t := range dedupeCacheTargets(d.targets) {
		b, f := countCachePath(t.path)
		bytes += b
		files += f
	}
	paths := d.paths
	if paths == nil {
		paths = []string{}
	}
	return cacheCategoryJSON{
		Name:      d.name,
		Path:      d.path,
		Paths:     paths,
		Bytes:     bytes,
		Files:     files,
		Clearable: d.clearable,
		Warning:   d.warning,
	}
}

func cacheList(fs *services.FileService) cacheListJSON {
	cp := resolveCachePaths(fs)
	out := cacheListJSON{Command: "cache list", OK: true, Categories: []cacheCategoryJSON{}}
	for _, def := range cp.categories() {
		cat := def.measure()
		out.Categories = append(out.Categories, cat)
		out.TotalBytes += cat.Bytes
		out.TotalFiles += cat.Files
	}
	return out
}

// validateCacheTarget is the last line of defence before a
// delete: the path must be absolute, reasonably deep, and not
// a directory that must never be cleared wholesale (home, the
// project, the AIXFY home, the tool root, or a tool-tree /
// project-deps directory by name). Targets are constructed
// from helpers, never from user input; this guards against an
// environment pointing a helper somewhere dangerous.
func validateCacheTarget(fs *services.FileService, path string) error {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return fmt.Errorf("refusing to clear non-absolute cache path %q", path)
	}
	parts := strings.Split(strings.Trim(clean, string(os.PathSeparator)), string(os.PathSeparator))
	if len(parts) < 3 {
		return fmt.Errorf("refusing to clear %q: too close to the filesystem root", clean)
	}
	forbidden := []string{fs.Cwd, fs.AIXFYHomeDir, fs.LocalDepsDir()}
	if home, err := os.UserHomeDir(); err == nil {
		forbidden = append(forbidden, home)
	}
	if root, ok := fs.ResolveLibPath(); ok {
		forbidden = append(forbidden, root)
	}
	for _, f := range forbidden {
		if f != "" && filepath.Clean(f) == clean {
			return fmt.Errorf("refusing to clear %q: it is not a cache directory", clean)
		}
	}
	switch filepath.Base(clean) {
	case "platform", "runtime", "compilers", "optimizers", "tools", "deps", ".git", "apk":
		return fmt.Errorf("refusing to clear %q: it is not a cache directory", clean)
	}
	if strings.Contains(filepath.ToSlash(clean), "/.AIXFY/apk") {
		return fmt.Errorf("refusing to clear %q: it holds the debug keystore", clean)
	}
	return nil
}

// acquireCacheLocks takes the exclusion a cache mutation
// needs, in the same order deps clean takes it: the project
// build lock first (when in a project), then for
// machine-shared state the store-clean lock and the
// live-build-marker scan.
func acquireCacheLocks(fs *services.FileService, shared bool, action string) (func(), error) {
	cp := resolveCachePaths(fs)
	var releases []func()
	release := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	if cp.inProject {
		unlock, err := acquireBuildLock(fs)
		if err != nil {
			return nil, err
		}
		releases = append(releases, unlock)
	}
	if shared {
		releaseStoreLock, err := acquireStoreCleanLock(fs.AIXFYHomeDir)
		if err != nil {
			release()
			return nil, err
		}
		releases = append(releases, releaseStoreLock)
		if err := checkNoLiveBuildMarkers(fs.AIXFYHomeDir, action); err != nil {
			release()
			return nil, err
		}
	}
	return release, nil
}

// runningDaemonNames names the warm daemons whose state file
// under the temp dir carries a live PID. Their state, logs and
// sockets live in temp/, so a temp clear refuses while any run.
func runningDaemonNames(tempDir string) []string {
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() || !strings.HasSuffix(e.Name(), "-daemon") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(tempDir, e.Name(), "daemon.json"))
		if err != nil {
			continue
		}
		var st compilerDaemonState
		if err := json.Unmarshal(data, &st); err != nil || st.PID <= 0 {
			continue
		}
		if alive, known := pidLiveness(int(st.PID)); known && alive {
			names = append(names, strings.TrimSuffix(e.Name(), "-daemon"))
		}
	}
	sort.Strings(names)
	return names
}

// deleteCacheTargets deletes validated targets and reports
// what was there. Symlinks are removed as links, never
// followed (RemoveAll does not follow a symlink to a dir).
func deleteCacheTargets(fs *services.FileService, targets []cacheTarget) (removedFiles int, freedBytes int64, err error) {
	targets = dedupeCacheTargets(targets)
	for _, t := range targets {
		if err := validateCacheTarget(fs, t.path); err != nil {
			return 0, 0, err
		}
	}
	for _, t := range targets {
		b, f := countCachePath(t.path)
		if t.contentsOnly {
			entries, readErr := os.ReadDir(t.path)
			if readErr != nil {
				continue // missing dir: nothing to clear
			}
			for _, e := range entries {
				if rmErr := os.RemoveAll(filepath.Join(t.path, e.Name())); rmErr != nil {
					return removedFiles, freedBytes, fmt.Errorf("could not remove %s: %w", filepath.Join(t.path, e.Name()), rmErr)
				}
			}
		} else if rmErr := os.RemoveAll(t.path); rmErr != nil {
			return removedFiles, freedBytes, fmt.Errorf("could not remove %s: %w", t.path, rmErr)
		}
		removedFiles += f
		freedBytes += b
	}
	return removedFiles, freedBytes, nil
}

func clearCacheCategory(fs *services.FileService, name string) (cacheClearJSON, error) {
	cp := resolveCachePaths(fs)
	var def *cacheCategoryDef
	var names []string
	for _, d := range cp.categories() {
		names = append(names, d.name)
		if d.name == name {
			dd := d
			def = &dd
		}
	}
	if def == nil {
		return cacheClearJSON{}, fmt.Errorf("unknown cache category %q — want one of: %s", name, strings.Join(names, ", "))
	}
	if !def.clearable {
		return cacheClearJSON{}, fmt.Errorf("the %s cache cannot be cleared here: %s", name, def.warning)
	}
	release, err := acquireCacheLocks(fs, def.shared, "clearing the "+name+" cache")
	if err != nil {
		return cacheClearJSON{}, err
	}
	defer release()
	if name == "temp" {
		if running := runningDaemonNames(cp.tempDir); len(running) > 0 {
			return cacheClearJSON{}, fmt.Errorf("warm daemon(s) running (%s) — stop them first (aixfy daemon disable, or the *-daemon stop commands), then clear temp", strings.Join(running, ", "))
		}
	}
	removed, freed, err := deleteCacheTargets(fs, def.targets)
	if err != nil {
		return cacheClearJSON{}, err
	}
	return cacheClearJSON{
		Command:      "cache clear",
		OK:           true,
		Category:     name,
		RemovedFiles: removed,
		FreedBytes:   freed,
	}, nil
}

// scanStoreDependencies lists every group:artifact:version in
// the dependency store with its on-disk size. A version
// directory is <group path>/<artifact>/<version> holding
// files; dot-directories (.aixfy-resolutions) are not
// artifacts.
func scanStoreDependencies(store string) map[string]*cacheDepJSON {
	out := map[string]*cacheDepJSON{}
	if store == "" {
		return out
	}
	_ = filepath.WalkDir(store, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && path != store {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(store, path)
		if err != nil {
			return nil
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) < 4 {
			return nil
		}
		version := parts[len(parts)-2]
		artifact := parts[len(parts)-3]
		if !looksLikeVersion(version) {
			return nil
		}
		group := strings.Join(parts[:len(parts)-3], ".")
		key := group + ":" + artifact + ":" + version
		dep := out[key]
		if dep == nil {
			dep = &cacheDepJSON{Group: group, Artifact: artifact, Version: version, Locations: []string{"store"}, UsedBy: []string{}}
			out[key] = dep
		}
		if fi, err := d.Info(); err == nil {
			dep.Bytes += fi.Size()
		}
		return nil
	})
	return out
}

// scanGradleDependencies merges Gradle's module caches into
// the dependency map: files-2.1/<group>/<artifact>/<version>/
// <sha1>/<file>.
func scanGradleDependencies(homes []string, into map[string]*cacheDepJSON) {
	for _, home := range homes {
		root := gradleModuleCacheDir(home)
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return nil
			}
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if len(parts) != 5 {
				return nil
			}
			group, artifact, version := parts[0], parts[1], parts[2]
			key := group + ":" + artifact + ":" + version
			dep := into[key]
			if dep == nil {
				dep = &cacheDepJSON{Group: group, Artifact: artifact, Version: version, Locations: []string{}, UsedBy: []string{}}
				into[key] = dep
			}
			found := false
			for _, loc := range dep.Locations {
				if loc == "gradle" {
					found = true
				}
			}
			if !found {
				dep.Locations = append(dep.Locations, "gradle")
			}
			if fi, err := d.Info(); err == nil {
				dep.Bytes += fi.Size()
			}
			return nil
		})
	}
}

// projectUsedCoordinates reads the current project's deps.json
// box keys as a g:a:v set, for the usedBy column. Only this
// project is visible to one CLI run — other projects' boxes
// are not registered anywhere — so usedBy names this project
// or is empty, never a guess.
func projectUsedCoordinates(fs *services.FileService) map[string]bool {
	used := map[string]bool{}
	data, err := os.ReadFile(filepath.Join(fs.DotAIXFYDir(), "deps.json"))
	if err != nil {
		return used
	}
	var box map[string]json.RawMessage
	if err := json.Unmarshal(data, &box); err != nil {
		return used
	}
	for key := range box {
		if coord, err := resolver.ParseArtifactCoordinate(key); err == nil {
			used[coord.GroupID+":"+coord.ArtifactID+":"+coord.Version] = true
		}
	}
	return used
}

func cacheDepsList(fs *services.FileService) cacheDepsJSON {
	cp := resolveCachePaths(fs)
	deps := scanStoreDependencies(cp.store)
	scanGradleDependencies(cp.gradleHomes, deps)
	used := projectUsedCoordinates(fs)
	out := cacheDepsJSON{Command: "cache deps", OK: true, Dependencies: []cacheDepJSON{}}
	for key, dep := range deps {
		if used[key] {
			dep.UsedBy = []string{fs.Cwd}
		}
		out.Dependencies = append(out.Dependencies, *dep)
		out.TotalBytes += dep.Bytes
	}
	sort.Slice(out.Dependencies, func(i, j int) bool {
		a, b := out.Dependencies[i], out.Dependencies[j]
		if a.Group != b.Group {
			return a.Group < b.Group
		}
		if a.Artifact != b.Artifact {
			return a.Artifact < b.Artifact
		}
		return resolver.ParseMavenVersion(a.Version).LessThan(resolver.ParseMavenVersion(b.Version))
	})
	return out
}

// invalidateSnapshotsFor deletes recorded resolution snapshots
// (shared, plus this project's) that reference the coordinate,
// so a removed library is not silently restored by the next
// sync's snapshot path. Returns how many were deleted.
func invalidateSnapshotsFor(fs *services.FileService, store, gav string) int {
	invalidated := 0
	references := func(artifacts map[string]json.RawMessage) bool {
		for key := range artifacts {
			if coord, err := resolver.ParseArtifactCoordinate(key); err == nil &&
				coord.GroupID+":"+coord.ArtifactID+":"+coord.Version == gav {
				return true
			}
		}
		return false
	}
	if store != "" {
		dir := filepath.Join(store, ".aixfy-resolutions")
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
					continue
				}
				data, err := os.ReadFile(filepath.Join(dir, e.Name()))
				if err != nil {
					continue
				}
				var snap struct {
					Artifacts map[string]json.RawMessage `json:"artifacts"`
				}
				if err := json.Unmarshal(data, &snap); err == nil && references(snap.Artifacts) {
					if err := os.Remove(filepath.Join(dir, e.Name())); err == nil {
						invalidated++
					}
				}
			}
		}
	}
	projectSnap := filepath.Join(fs.DotAIXFYDir(), "resolution-snapshot.json")
	if data, err := os.ReadFile(projectSnap); err == nil {
		var proj struct {
			Snapshot struct {
				Artifacts map[string]json.RawMessage `json:"artifacts"`
			} `json:"snapshot"`
		}
		if err := json.Unmarshal(data, &proj); err == nil && references(proj.Snapshot.Artifacts) {
			if err := os.Remove(projectSnap); err == nil {
				invalidated++
			}
		}
	}
	return invalidated
}

func removeCacheDependency(fs *services.FileService, gav string) (cacheDepRemoveJSON, error) {
	parts := strings.Split(gav, ":")
	if len(parts) != 3 {
		return cacheDepRemoveJSON{}, fmt.Errorf("want a coordinate as group:artifact:version, got %q", gav)
	}
	coord, err := resolver.ParseArtifactCoordinate(gav)
	if err != nil || coord.GroupID == "" || coord.ArtifactID == "" || coord.Version == "" {
		return cacheDepRemoveJSON{}, fmt.Errorf("want a coordinate as group:artifact:version, got %q", gav)
	}
	release, err := acquireCacheLocks(fs, true, "removing a cached dependency")
	if err != nil {
		return cacheDepRemoveJSON{}, err
	}
	defer release()

	cp := resolveCachePaths(fs)
	var targets []cacheTarget
	var locations []string
	if cp.store != "" {
		dir := storeVersionDir(cp.store, coord.GroupID, coord.ArtifactID, coord.Version)
		if _, err := os.Stat(dir); err == nil {
			targets = append(targets, cacheTarget{path: dir})
			locations = append(locations, "store")
		}
	}
	gradleFound := false
	for _, home := range cp.gradleHomes {
		dir := filepath.Join(gradleModuleCacheDir(home), coord.GroupID, coord.ArtifactID, coord.Version)
		if _, err := os.Stat(dir); err == nil {
			targets = append(targets, cacheTarget{path: dir})
			gradleFound = true
		}
	}
	if gradleFound {
		locations = append(locations, "gradle")
	}
	removed, freed, err := deleteCacheTargets(fs, targets)
	if err != nil {
		return cacheDepRemoveJSON{}, err
	}
	if cp.store != "" {
		removeEmptyDirs(cp.store)
	}
	for _, home := range cp.gradleHomes {
		removeEmptyDirs(gradleModuleCacheDir(home))
	}
	invalidated := invalidateSnapshotsFor(fs, cp.store, gav)
	if len(targets) == 0 && invalidated == 0 {
		return cacheDepRemoveJSON{}, fmt.Errorf("%s is not in the dependency store or the Gradle cache — nothing removed", gav)
	}
	if locations == nil {
		locations = []string{}
	}
	return cacheDepRemoveJSON{
		Command:              "cache deps remove",
		OK:                   true,
		Coordinate:           gav,
		RemovedFiles:         removed,
		FreedBytes:           freed,
		LocationsRemoved:     locations,
		SnapshotsInvalidated: invalidated,
	}, nil
}

// pruneCacheDependencies is `aixfy deps clean` through the
// cache seam: the same keep set (this project's box + the two
// shared dev boxes) and the same cleanDepStore rules (newest
// version per artifact and every POM survive). A dry run takes
// no lock, exactly like deps clean.
func pruneCacheDependencies(fs *services.FileService, dryRun bool) (cacheDepPruneJSON, error) {
	lgr := services.NewDiscardingLogger()
	lib, err := services.NewLibService(fs, lgr)
	if err != nil {
		return cacheDepPruneJSON{}, err
	}
	if lib.ExtensionDepsBox == nil {
		return cacheDepPruneJSON{}, fmt.Errorf("pruning keeps what this project's cache references — run it inside an extension project, not outside one")
	}
	store := dependencyStoreDir()
	if store == "" {
		return cacheDepPruneJSON{}, fmt.Errorf("cannot locate the dependency store")
	}
	if _, err := os.Stat(store); err != nil || storeIsEmpty(store) {
		return cacheDepPruneJSON{Command: "cache deps prune", OK: true, DryRun: dryRun}, nil
	}
	if !dryRun {
		release, err := acquireCacheLocks(fs, true, "pruning the dependency store")
		if err != nil {
			return cacheDepPruneJSON{}, err
		}
		defer release()
	}
	dc := NewDepsCommand(fs, lgr, lib)
	removed, freed, kept, err := cleanDepStore(store, dc.depStoreKeepFiles(store), dryRun)
	if err != nil {
		return cacheDepPruneJSON{}, fmt.Errorf("failed to prune the dependency store: %w", err)
	}
	return cacheDepPruneJSON{
		Command:      "cache deps prune",
		OK:           true,
		DryRun:       dryRun,
		RemovedFiles: removed,
		FreedBytes:   freed,
		KeptFiles:    kept,
	}, nil
}

// --- command wiring ---

func cacheFileService() (*services.FileService, error) {
	return services.NewFileService(getCwd(), services.NewDiscardingLogger())
}

// cacheRun wraps one cache subcommand: JSON in, one JSON
// object out; human in, human out. Errors follow the same
// split (a JSON error object on stderr, never mixed lines).
func cacheRun(command string, run func(fs *services.FileService) (any, func(), error)) func(cmd *cobra.Command, args []string) {
	return func(cmd *cobra.Command, args []string) {
		fs, err := cacheFileService()
		var payload any
		var human func()
		if err == nil {
			payload, human, err = run(fs)
		}
		if err != nil {
			if jsonEnabled() {
				printJSONError(command, err.Error())
			} else {
				fmt.Fprintln(os.Stderr, "✗", err)
			}
			os.Exit(1)
		}
		if jsonEnabled() {
			printJSONResult(os.Stdout, payload)
		} else if human != nil {
			human()
		}
	}
}

func printCacheListHuman(list cacheListJSON) {
	fmt.Println("Aixfy caches")
	for _, cat := range list.Categories {
		fmt.Printf("  %-12s %10s  %d %s\n", cat.Name, formatBytes(cat.Bytes), cat.Files, pluralize(cat.Files, "file", "files"))
		fmt.Printf("  %-12s %s\n", "", cat.Path)
	}
	fmt.Printf("  %-12s %10s  %d %s\n", "total", formatBytes(list.TotalBytes), list.TotalFiles, pluralize(list.TotalFiles, "file", "files"))
	if os.Getenv("AIXFY_SHARED_CACHE") == "" {
		fmt.Println("Shared build cache (AIXFY_SHARED_CACHE): off — set it to a folder shared between machines and the build caches read/write there too.")
	}
	fmt.Println("Clear one with: aixfy cache clear <category>")
}

func printCacheDepsHuman(list cacheDepsJSON, all bool) {
	if len(list.Dependencies) == 0 {
		fmt.Println("No downloaded dependencies cached yet.")
		return
	}
	deps := list.Dependencies
	fmt.Printf("Downloaded dependencies: %d (%s)\n", len(deps), formatBytes(list.TotalBytes))
	if !all && len(deps) > 25 {
		// The full list runs to hundreds of lines; the biggest
		// ones are what a person cleaning space needs first.
		sorted := append([]cacheDepJSON(nil), deps...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].Bytes > sorted[j].Bytes })
		deps = sorted[:25]
	}
	for _, dep := range deps {
		used := ""
		if len(dep.UsedBy) > 0 {
			used = "  (used by this project)"
		}
		fmt.Printf("  %s:%s:%s  %s  [%s]%s\n", dep.Group, dep.Artifact, dep.Version,
			formatBytes(dep.Bytes), strings.Join(dep.Locations, ", "), used)
	}
	if len(deps) < len(list.Dependencies) {
		fmt.Printf("  … and %d more — `aixfy cache deps --all` shows every one.\n", len(list.Dependencies)-len(deps))
	}
	fmt.Println("Remove one with: aixfy cache deps remove <group:artifact:version>")
}

func newCacheCmd() *cobra.Command {
	listRun := cacheRun("cache list", func(fs *services.FileService) (any, func(), error) {
		list := cacheList(fs)
		return list, func() { printCacheListHuman(list) }, nil
	})
	var depsAll bool
	depsRun := cacheRun("cache deps", func(fs *services.FileService) (any, func(), error) {
		list := cacheDepsList(fs)
		return list, func() { printCacheDepsHuman(list, depsAll) }, nil
	})

	cacheCmd := &cobra.Command{
		Use:   "cache",
		Short: "Inspect and clear Aixfy caches and downloaded dependencies.",
		Long: `Inspect and clear every cache Aixfy keeps: downloaded dependencies, build phase caches, derived indexes, the Gradle cache, this project's build intermediates and temp files.

Bare "aixfy cache" lists the categories with their sizes. The JSON form (--format=json) is the contract the Android app's storage screen renders.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q — run `aixfy cache --help` for the command list", args[0], cmd.CommandPath())
			}
			listRun(cmd, args)
			return nil
		},
	}
	cacheCmd.GroupID = "tooling"

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List cache categories with their sizes and paths.",
		Args:  noPositionalArgs,
		Run:   listRun,
	}

	clearCmd := &cobra.Command{
		Use:   "clear <category>",
		Short: "Clear one cache category (dependencies, build, index, gradle, project, temp).",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return fmt.Errorf("want exactly one category: aixfy cache clear <dependencies|build|index|gradle|project|temp>")
			}
			return nil
		},
		Run: func(cmd *cobra.Command, args []string) {
			cacheRun("cache clear", func(fs *services.FileService) (any, func(), error) {
				res, err := clearCacheCategory(fs, args[0])
				if err != nil {
					return nil, nil, err
				}
				return res, func() {
					fmt.Printf("✓ Cleared the %s cache: %d %s, %s freed.\n", res.Category,
						res.RemovedFiles, pluralize(res.RemovedFiles, "file", "files"), formatBytes(res.FreedBytes))
				}, nil
			})(cmd, args)
		},
	}

	depsCmd := &cobra.Command{
		Use:   "deps",
		Short: "List, remove or prune downloaded dependencies.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q — run `aixfy cache deps --help` for the command list", args[0], cmd.CommandPath())
			}
			depsRun(cmd, args)
			return nil
		},
	}
	depsCmd.Flags().BoolVar(&depsAll, "all", false, "Show every downloaded dependency, not just the 25 biggest.")

	removeCmd := &cobra.Command{
		Use:   "remove <group:artifact:version>",
		Short: "Remove one downloaded dependency from the store and the Gradle cache.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return fmt.Errorf("want exactly one coordinate: aixfy cache deps remove <group:artifact:version>")
			}
			return nil
		},
		Run: func(cmd *cobra.Command, args []string) {
			cacheRun("cache deps remove", func(fs *services.FileService) (any, func(), error) {
				res, err := removeCacheDependency(fs, args[0])
				if err != nil {
					return nil, nil, err
				}
				return res, func() {
					fmt.Printf("✓ Removed %s from %s: %d %s, %s freed. The next sync re-downloads it if a project still needs it.\n",
						res.Coordinate, strings.Join(res.LocationsRemoved, " and "),
						res.RemovedFiles, pluralize(res.RemovedFiles, "file", "files"), formatBytes(res.FreedBytes))
				}, nil
			})(cmd, args)
		},
	}

	var pruneDryRun bool
	pruneCmd := &cobra.Command{
		Use:   "prune",
		Short: "Prune unreferenced files from the dependency store (same rules as aixfy deps clean).",
		Args:  noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			cacheRun("cache deps prune", func(fs *services.FileService) (any, func(), error) {
				res, err := pruneCacheDependencies(fs, pruneDryRun)
				if err != nil {
					return nil, nil, err
				}
				return res, func() {
					verb := "Removed"
					if res.DryRun {
						verb = "Would remove"
					}
					fmt.Printf("%s %d %s (%s) from the dependency store; %d %s kept.\n", verb,
						res.RemovedFiles, pluralize(res.RemovedFiles, "file", "files"), formatBytes(res.FreedBytes),
						res.KeptFiles, pluralize(res.KeptFiles, "file", "files"))
					if res.RemovedFiles > 0 && !res.DryRun {
						fmt.Println("Removed files re-download on the next sync — a project pinned to a removed version needs the network for that sync.")
					}
				}, nil
			})(cmd, args)
		},
	}
	pruneCmd.Flags().BoolVar(&pruneDryRun, "dry-run", false, "Show what would be removed without deleting anything.")

	depsCmd.AddCommand(removeCmd, pruneCmd)
	cacheCmd.AddCommand(listCmd, clearCmd, depsCmd)
	return cacheCmd
}
