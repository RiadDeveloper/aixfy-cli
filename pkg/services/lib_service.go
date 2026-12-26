package services

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"aixfy/pkg/config"
	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/resolver"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

const (
	// maxDesugarConfigBytes caps one desugar.json entry read from
	// the configuration jar (FIMP-19): same 10 MiB budget as
	// D-P2-30's aix metadata cap. The real desugar.json is
	// kilobytes; an entry past the cap is refused, never read
	// unbounded into memory.
	maxDesugarConfigBytes = 10 << 20

	AIXFYApCoord = "io.github.aixfy:processor:" + utils.AnnotationProcVersion
	// R8 9.5.33 (2026-11-26, second-pass round): the bundled optimizers/r8/d8.jar
	// and this coordinate must stay in sync — see
	// TestR8CoordMatchesBundledJar. 9.1.29 is the minimum R8 Google's
	// table pairs with Kotlin 2.4, but it was never published on Google
	// Maven (404); 9.1.31 was the earliest published 9.1.x and satisfied
	// the requirement, and it was the bundled version from Batch B
	// (2026-11-22) until this bump to 9.5.33 (Google Maven latest
	// stable). Known history (kept so nobody re-litigates
	// it): OneSignal --r8 used to build to 4.28 MB, over the 4 MB
	// Designer limit, because R8 keeps ~500 KB more of the OneSignal
	// SDK tree than ProGuard (shrunk jar 3,444,701 B vs 2,938,625 B);
	// 8.7.14, 8.13.19 and 8.13.25 overran identically (8.13.25: 4.36 MB),
	// so it was not a version regression. That path never worked — R8
	// 3.3.75 NPE-crashed on it — and OneSignal's real config is
	// proguard: true, which passes at 3,973,597 B. Two things
	// changed it: the R8 debug-attributes strip (2026-11-23)
	// brought OneSignal --r8 to 3,827,339 B, under the limit; and
	// oversize is now a loud warning, not a failure (see
	// aixSizeWarning), so an oversize build succeeds anyway and
	// the author decides whether to shrink. Keep reporting the
	// size in the warning — the warning is the reporting.
	R8Coord = "com.android.tools:r8:9.5.33"
	// GradleVersion is the Gradle release the tool pins: the
	// bundled launcher jar and the extracted distributions in the
	// Gradle user home both carry it, so it lives here once
	// instead of as a hardcoded version at every use site. A bump
	// changes GradleLauncherJar and the uninstall daemon-stop
	// together — neither can silently fall behind the other.
	GradleVersion = "9.9.4"
	// GradleLauncherJar is the bundled Gradle launcher jar the
	// Gradle resolver runs (P2-16): one constant, next to R8Coord,
	// instead of a hardcoded filename at every use site.
	GradleLauncherJar         = "aixfy-gradle-" + GradleVersion + ".jar"
	DesugarJdkLibsCoord       = "com.android.tools:desugar_jdk_libs:2.1.5"
	DesugarJdkLibsConfigCoord = "com.android.tools:desugar_jdk_libs_configuration:2.1.5"
	PgCoord                   = "com.guardsquare:proguard-base:7.10.0"
	DesugarCoord              = "io.github.RiadDeveloper:desugar:1.0.0"

	// AixfyC — our custom Kotlin compiler driver.
	// Update AixfycVersion to ship a new driver build.
	// Update KotlinEngineVersion to change the underlying Kotlin compiler engine.
	// Both versions are fully independent of each other.
	AixfycVersion       = "1.0.0"
	KotlinEngineVersion = "2.4.21"

	// Xtend — the compiler version Aixfy pins, and the two
	// runtime libraries generated Xtend code may need. 2.38.0 is
	// a deliberate pin, not a hard ceiling: 2.40.0 and later
	// moved org.eclipse.xtend.core to groupId org.eclipse.xtext
	// (Maven relocation), so a newer compiler jar exists under
	// the new coordinates — 2.38.0 is simply the newest under
	// the old coordinates, and the version aixfy is verified
	// against. The runtime libraries are small
	// (xtend.lib ~137 KB, xbase.lib ~170 KB) and merge into
	// AndroidRuntime.jar like any compile dependency.
	XtendVersion   = "2.38.0"
	XtendCoreCoord = "org.eclipse.xtend:org.eclipse.xtend.core:2.38.0"
	XtendLibCoord  = "org.eclipse.xtend:org.eclipse.xtend.lib:2.38.0"
	XbaseLibCoord  = "org.eclipse.xtext:org.eclipse.xtext.xbase.lib:2.38.0"
	// AixfyXtendMainClass is the driver entry point inside the
	// AixfyXtend driver jar (aixfy-xtend-compiler/).
	AixfyXtendMainClass = "com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt"
)

const KotlinGroupId = "org.jetbrains.kotlin"

type LibService struct {
	fs                 *FileService
	lgr                *Logger
	Ai2ProvidedDepsBox *resolver.CacheBox
	BuildLibsBox       *resolver.CacheBox
	ExtensionDepsBox   *resolver.CacheBox
	// loggedFindErrs dedupes the missing-library error findArtifact
	// logs: doctor looks the same jar up twice (checkToolJars and
	// checkToolJarVersions both call R8Jar), so one missing jar
	// used to print the identical error twice in the preamble —
	// before the check list reported it a third time.
	loggedFindErrs map[string]bool
}

func NewLibService(fs *FileService, lgr *Logger) (*LibService, error) {
	// A nil logger is legal: the jar-resolution paths log
	// directly on ls.lgr (Err/Log/Warn, warnJarVerificationOnce),
	// so default to a discarding logger instead of panicking on
	// the first warning (D-P2-2). Same default in NewFileService.
	if lgr == nil {
		lgr = NewDiscardingLogger()
	}
	cacheDir := filepath.Join(fs.AIXFYHomeDir, "cache")
	if localCache, ok := fs.ResolveLibPath("cache"); ok {
		cacheDir = localCache
	}

	providedBox, err := resolver.OpenCacheBox(cacheDir, utils.ProvidedDepsBoxName)
	if err != nil {
		return nil, err
	}
	// Route box warnings (a corrupt cache file on load) through
	// the Logger instead of raw stderr — same hook as the
	// resolver's OnWarn.
	providedBox.OnWarn = func(msg string) { lgr.Warn(msg) }

	buildLibsBox, err := resolver.OpenCacheBox(cacheDir, utils.BuildLibsBoxName)
	if err != nil {
		return nil, err
	}
	buildLibsBox.OnWarn = func(msg string) { lgr.Warn(msg) }

	var extBox *resolver.CacheBox
	configFile := fs.ConfigFile()
	if _, err := os.Stat(configFile); err == nil {
		extBox, err = resolver.OpenCacheBox(fs.DotAIXFYDir(), utils.ExtensionDepsBoxName)
		if err != nil {
			return nil, err
		}
		extBox.OnWarn = func(msg string) { lgr.Warn(msg) }
	}

	return &LibService{
		fs:                 fs,
		lgr:                lgr,
		Ai2ProvidedDepsBox: providedBox,
		BuildLibsBox:       buildLibsBox,
		ExtensionDepsBox:   extBox,
	}, nil
}

// bundledDefaultLevel is the API level the build compiles against
// when compile_sdk is unset: the highest level the install ships a
// bundled android.jar for. It falls back to the platform constant
// only when no bundled jar exists at all, so the error in
// AndroidJarPath still names a level.
// SharedCacheDir is the install's shared cache directory (see
// FileService.SharedCacheDir): where the per-jar classpath
// caches live.
func (ls *LibService) SharedCacheDir() string {
	return ls.fs.SharedCacheDir()
}

func (ls *LibService) bundledDefaultLevel() int {
	if levels := ls.BundledAndroidLevels(); len(levels) > 0 {
		return levels[len(levels)-1]
	}
	if n, err := strconv.Atoi(utils.AndroidPlatformSdkVersion); err == nil {
		return n
	}
	return 0
}

func (ls *LibService) AndroidJarPath() (string, error) {
	// 1. Try the highest bundled SDK version folder (e.g. platform/android-36/android.jar)
	defaultLevel := ls.bundledDefaultLevel()
	exactPath := filepath.Join("platform", "android-"+strconv.Itoa(defaultLevel), "android.jar")
	if path, err := ls.fs.ResolveFilePath(exactPath); err == nil {
		return path, nil
	}

	// 2. Fallback: any folder under platform/ — the HIGHEST level
	// present, the same preference as step 1 (see
	// highestPlatformJar). This step runs when step 1's exact path
	// misses — e.g. the default level came from a legacy
	// libs/android-<level>.jar while platform/ holds other levels.
	parentDir, err := ls.fs.ResolveFilePath("platform")
	if err == nil {
		if candidate, ok := highestPlatformJar(parentDir); ok {
			return candidate, nil
		}
	}

	// 3. Fallback: check legacy path libs/android-<level>.jar
	if path, err := ls.fs.ResolveFilePath("libs", "android-"+strconv.Itoa(defaultLevel)+".jar"); err == nil {
		return path, nil
	}

	// 4. Fallback: check runtime/android-<level>.jar (or libs/)
	if path, err := ls.fs.ResolveFilePath("runtime", "android-"+strconv.Itoa(defaultLevel)+".jar"); err == nil {
		return path, nil
	}

	return "", fmt.Errorf("unable to locate android.jar (tried SDK %d; bundled levels: %s)", defaultLevel, formatLevels(ls.BundledAndroidLevels()))
}

// highestPlatformJar scans a platform/ directory for
// android-<level>/android.jar entries and returns the jar of the
// HIGHEST level present.
//
// D-P2-7: the old step-2 loop returned the first entry in
// os.ReadDir order, which is sorted by NAME — the
// lexicographically smallest ("android-16" before "android-36",
// and "android-16" before "android-9"), i.e. nearly always the
// smallest level. The documented intent is the highest: step 1
// takes the highest bundled level, bundledDefaultLevel takes the
// highest, and TestAndroidJarPathPrefersHighestBundledLevel pins
// it — a fallback that silently downgraded the SDK would compile
// against older APIs than the install ships. Levels are compared
// numerically, so android-9 sorts below android-16; dirs without
// an android.jar and non-numeric names are skipped.
func highestPlatformJar(parentDir string) (string, bool) {
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		return "", false
	}
	bestLevel := -1
	best := ""
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "android-") {
			continue
		}
		level, err := strconv.Atoi(strings.TrimPrefix(entry.Name(), "android-"))
		if err != nil {
			continue
		}
		candidate := filepath.Join(parentDir, entry.Name(), "android.jar")
		if _, err := os.Stat(candidate); err != nil {
			continue
		}
		if level > bestLevel {
			bestLevel, best = level, candidate
		}
	}
	return best, best != ""
}

// ai2ProvidedParts returns the two halves of the set MIT's runtime
// actually ships: cached (the Ai2ProvidedDepsBox) and local (the
// runtime/ jars plus android.jar). These are the ground truth for
// what the app already has at runtime — unlike the project's own
// provided_dependencies / compile_time entries, which are only the
// author's assertion that something is provided.
func (ls *LibService) ai2ProvidedParts(cfg *config.Config) (local, cached []resolver.Artifact, appinventorDir string, androidErr error) {
	// Determine the runtime libraries folder
	appinventorDir, err := ls.fs.ResolveFilePath("runtime")
	if err != nil {
		// Fallback to legacy "libs" directory
		appinventorDir, _ = ls.fs.ResolveFilePath("libs")
	}

	var appinventorFiles []string
	if appinventorDir != "" {
		entries, err := os.ReadDir(appinventorDir)
		if err == nil {
			for _, entry := range entries {
				if !entry.IsDir() {
					ext := strings.ToLower(filepath.Ext(entry.Name()))
					if (ext == ".jar" || ext == ".aar") && !strings.HasPrefix(entry.Name(), "android-") {
						appinventorFiles = append(appinventorFiles, entry.Name())
					}
				}
			}
		}
	}

	for _, f := range appinventorFiles {
		ext := strings.TrimPrefix(filepath.Ext(f), ".")
		local = append(local, resolver.Artifact{
			Coordinate:   f,
			Scope:        resolver.ScopeProvided,
			ArtifactFile: filepath.Join(appinventorDir, f),
			Packaging:    ext,
			Dependencies: []string{},
		})
	}

	// Resolve the Android.jar file (the compile_sdk level when the
	// project sets one, else the bundled default).
	androidJar, androidErr := ls.AndroidJarForConfig(cfg)
	if androidErr == nil && androidJar != "" {
		local = append(local, resolver.Artifact{
			Coordinate:   filepath.Base(androidJar),
			Scope:        resolver.ScopeProvided,
			ArtifactFile: androidJar,
			Packaging:    "jar",
			Dependencies: []string{},
		})
	}

	// Fetch cached provided deps
	if ls.Ai2ProvidedDepsBox != nil {
		for _, key := range ls.Ai2ProvidedDepsBox.Keys() {
			art, err := ls.Ai2ProvidedDepsBox.Get(key)
			if err == nil && art != nil {
				ls.adjustArtifactPaths(art)
				cached = append(cached, *art)
			}
		}
	}
	// CacheBox.Keys iterates a Go map, so the cached order flipped
	// between builds (kotlin-stdlib vs annotations first) — and
	// with it the R8/D8 library-jar order and their cache keys, so
	// Kotlin projects carried two dex/R8 cache variants and paid
	// an extra miss per variant. Sort the cached half by
	// coordinate (then file), the same canonical order
	// ExtensionDependencies already returns. Only this half is
	// sorted: the local runtime jars keep their directory order
	// after it, exactly as before, so the chosen order is one of
	// the two the random iteration already produced — and the two
	// jars in this box today (kotlin-stdlib, annotations) share
	// no classes, so their relative order cannot change
	// duplicate-class resolution either.
	sort.Slice(cached, func(i, j int) bool {
		if cached[i].Coordinate != cached[j].Coordinate {
			return cached[i].Coordinate < cached[j].Coordinate
		}
		return cached[i].ArtifactFile < cached[j].ArtifactFile
	})
	return local, cached, appinventorDir, androidErr
}

// MitProvidedDependencies returns only the jars MIT's runtime
// actually ships (the Ai2ProvidedDepsBox plus the runtime/ jars and
// android.jar) — the ground truth for the filter_mit_classes merge
// filter. Unlike ProvidedDependencies it deliberately excludes the
// project's own provided_dependencies / compile_time entries.
//
// FP1-1: a library that is compile-reachable but also listed as
// provided must ship its classes: the provided listing is only an
// assertion, and the merge already decided the library is needed at
// runtime. Feeding the project's provided jars into the filter
// stripped exactly those classes from the merged jar again, so the
// scope promotion alone could never put them in the .aix. A class
// MIT genuinely provides is still filtered — it is in the AI2 jars
// themselves.
func (ls *LibService) MitProvidedDependencies(cfg *config.Config) ([]resolver.Artifact, error) {
	local, cached, appinventorDir, androidErr := ls.ai2ProvidedParts(cfg)
	seen := make(map[string]bool)
	deduped := make([]resolver.Artifact, 0, len(cached)+len(local))
	for _, art := range append(append([]resolver.Artifact(nil), cached...), local...) {
		key := art.Coordinate
		if key == "" {
			key = art.ArtifactFile
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		deduped = append(deduped, art)
	}
	if len(deduped) == 0 && appinventorDir == "" && androidErr != nil {
		return nil, fmt.Errorf("no runtime libraries found and no android.jar: %v (is the tool tree present next to the aixfy binary? run `aixfy doctor`)", androidErr)
	}
	return ls.applyOverrides(cfg, deduped), nil
}

func (ls *LibService) ProvidedDependencies(cfg *config.Config) ([]resolver.Artifact, error) {
	local, cached, appinventorDir, androidErr := ls.ai2ProvidedParts(cfg)

	if cfg == nil {
		// The error return used to be dead (always nil): with no
		// appinventor dir, no android.jar AND nothing cached, the
		// build cannot compile anything — say so instead of
		// returning an empty list that fails much later with a
		// confusing error. Cached deps alone are enough to proceed.
		if len(cached) == 0 && len(local) == 0 {
			return nil, fmt.Errorf("no runtime libraries found and no android.jar: %v (is the tool tree present next to the aixfy binary? run `aixfy doctor`)", androidErr)
		}
		return append(cached, local...), nil
	}

	// Fetch extension remote provided dependencies
	var extProvided []resolver.Artifact
	if ls.ExtensionDepsBox != nil {
		for _, depCoord := range cfg.ProvidedDependencies {
			if HasExtFold(depCoord, ".jar") || HasExtFold(depCoord, ".aar") {
				continue // handled as local jar/aar
			}
			art, err := ls.ExtensionDepsBox.Get(depCoord)
			if err == nil && art != nil {
				ls.adjustArtifactPaths(art)
				extProvided = append(extProvided, *art)
			}
		}
		for _, depCoord := range cfg.CompileTime {
			if HasExtFold(depCoord, ".jar") || HasExtFold(depCoord, ".aar") {
				continue // handled as local jar/aar
			}
			art, err := ls.ExtensionDepsBox.Get(depCoord)
			if err == nil && art != nil {
				ls.adjustArtifactPaths(art)
				extProvided = append(extProvided, *art)
			}
		}
	}

	// Local provided deps in cfg
	for _, dep := range cfg.ProvidedDependencies {
		if HasExtFold(dep, ".jar") || HasExtFold(dep, ".aar") {
			ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(dep), "."))
			extProvided = append(extProvided, resolver.Artifact{
				Coordinate:   dep,
				Scope:        resolver.ScopeProvided,
				ArtifactFile: filepath.Join(ls.fs.LocalDepsDir(), dep),
				Packaging:    ext,
				Dependencies: []string{},
			})
		}
	}
	for _, dep := range cfg.CompileTime {
		if HasExtFold(dep, ".jar") || HasExtFold(dep, ".aar") {
			ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(dep), "."))
			extProvided = append(extProvided, resolver.Artifact{
				Coordinate:   dep,
				Scope:        resolver.ScopeProvided,
				ArtifactFile: filepath.Join(ls.fs.LocalDepsDir(), dep),
				Packaging:    ext,
				Dependencies: []string{},
			})
		}
	}

	// Dedupe: a coordinate in both the provided list and the
	// compile_time list used to be appended twice, so the same jar
	// was compiled/merged twice.
	seen := make(map[string]bool)
	deduped := make([]resolver.Artifact, 0, len(cached)+len(extProvided)+len(local))
	for _, art := range append(append(cached, extProvided...), local...) {
		key := art.Coordinate
		if key == "" {
			key = art.ArtifactFile
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		deduped = append(deduped, art)
	}
	if len(deduped) == 0 && appinventorDir == "" && androidErr != nil {
		return nil, fmt.Errorf("no runtime libraries found and no android.jar: %v (is the tool tree present next to the aixfy binary? run `aixfy doctor`)", androidErr)
	}
	// An `override:` entry replaces its provided library here too,
	// so the compile classpath, D8/R8 library jars and the desugar
	// classpath all see the replacement, not the original.
	return ls.applyOverrides(cfg, deduped), nil
}

func (ls *LibService) ExtensionDependencies(
	cfg *config.Config,
	includeAi2ProvidedDeps bool,
	includeProjectProvidedDeps bool,
	includeLocal bool,
) ([]resolver.Artifact, error) {
	var results []resolver.Artifact

	// A nil config used to panic dereferencing cfg.Dependencies
	// below. With no project config there are no project deps —
	// only the AI2 provided ones, if asked for.
	if cfg == nil {
		if includeAi2ProvidedDeps {
			ai2Prov, err := ls.ProvidedDependencies(nil)
			if err == nil {
				results = append(results, ai2Prov...)
			}
		}
		return results, nil
	}

	// Load all cached deps
	var allExtRemote []resolver.Artifact
	if ls.ExtensionDepsBox != nil {
		for _, key := range ls.ExtensionDepsBox.Keys() {
			art, err := ls.ExtensionDepsBox.Get(key)
			if err == nil && art != nil {
				ls.adjustArtifactPaths(art)
				allExtRemote = append(allExtRemote, *art)
			}
		}
	}

	requiredMap := make(map[string]resolver.Artifact)
	requiredProvidedMap := make(map[string]resolver.Artifact)

	// With `xtend: true` the two runtime libraries are compile
	// roots exactly as if the author had listed them under
	// `dependencies:` (the sync injects them there too) — this
	// function recomputes reachability from the config, so the
	// flag has to be the source of truth here as well, or the
	// libs resolve at sync and then get dropped before the compile
	// classpath is built.
	compileDeps := cfg.Dependencies
	if cfg.Xtend {
		compileDeps = append(append([]string(nil), cfg.Dependencies...), XtendRuntimeLibCoords()...)
	}

	// A library listed under `dependencies:`/`shared_deps:` is a
	// direct compile root: the build ships it. The box scope of the
	// winning version can say otherwise — an `override:` to a newer
	// version resolves that version as provided (it is a provided
	// root too), and a library listed under both `dependencies:`
	// and `provided_dependencies:` collapses to one box artifact
	// whose scope is whatever the sync stored. Either way the
	// merge loop (which only merges compile/runtime scope) would
	// silently skip a library the author asked to ship. A direct
	// compile root therefore forces compile scope here; a library
	// listed ONLY as provided is untouched by this set.
	compileRootKeys := make(map[string]bool)
	// Bare g:a:v roots (no packaging spelled) also match by
	// group:artifact:version triple: a resolved AAR carries
	// g:a:aar:v while the root's conflict key says g:a:jar, so
	// the key alone would miss it and the root would keep its
	// box scope instead of being forced to compile (same shape
	// as the J12 seed-miss; see findArtifactByCoordOrKey).
	compileRootTriples := make(map[string]bool)
	for _, dep := range append(append([]string(nil), compileDeps...), cfg.SharedDeps...) {
		if HasExtFold(dep, ".jar") || HasExtFold(dep, ".aar") {
			continue // local files are compile scope already
		}
		compileRootKeys[artifactConflictKey(dep)] = true
		if coordIsBare(dep) {
			compileRootTriples[artifactTriple(dep)] = true
		}
	}
	isCompileRoot := func(coord string) bool {
		if compileRootKeys[artifactConflictKey(coord)] {
			return true
		}
		return compileRootTriples[artifactTriple(coord)]
	}

	// A box written without dependency edges (an old Gradle sync:
	// the Gradle sync used to store no Dependencies edges) cannot
	// feed the Maven branch's edge closure below — the closure
	// would keep only the direct roots and silently drop every
	// transitive (J12 AarRes: the Maven build shipped a 4 KB .aix
	// with "libraries": []). The Gradle sync now stores the graph
	// (printDependencyGraph task + attachGradleDepGraph), so a fresh
	// sync has edges; this fallback stays for boxes synced before
	// that fix. Fall back to the Gradle branch's full-box
	// collection, which is exactly the set a Gradle build would
	// merge.
	mavenBoxHasEdges := false
	for _, art := range allExtRemote {
		if len(art.Dependencies) > 0 {
			mavenBoxHasEdges = true
			break
		}
	}

	if cfg != nil && (cfg.Resolver == "gradle" || !mavenBoxHasEdges) {
		for _, art := range allExtRemote {
			if isCompileRoot(art.Coordinate) {
				// Clone: the artifact object is shared with
				// allExtRemote, and only this map's copy changes
				// scope.
				c := art
				c.Scope = resolver.ScopeCompile
				requiredMap[c.Coordinate] = c
			} else if art.Scope == resolver.ScopeProvided {
				requiredProvidedMap[art.Coordinate] = art
			} else {
				requiredMap[art.Coordinate] = art
			}
		}
		// FP1-1: re-derive scope from reachability for a stale
		// box. A sync from before the collapse fix stored the
		// provided winner (lib:2.0, provided) and dropped the
		// compile loser's scope, so the merge loop would skip it.
		// Any provided entry reachable from a compile entry over
		// the stored graph edges is compile-reachable and moves
		// to the compile map with compile scope. Boxes without
		// edges (old Gradle syncs) cannot feed this walk, so the
		// promotion is a no-op for them and the next sync heals
		// the box instead.
		if len(requiredMap) > 0 && len(requiredProvidedMap) > 0 {
			byCoord := make(map[string]resolver.Artifact, len(allExtRemote))
			for _, art := range allExtRemote {
				byCoord[art.Coordinate] = art
			}
			// Resolve an edge to the box's winning version of
			// its conflict key: a stale box stores the parent's
			// edge at the version the parent was resolved against
			// (lib:1.0), while the collapse kept only the winner
			// (lib:2.0, provided). Following the raw edge would
			// miss the winner entirely — and, when the box holds
			// both versions, following the loser would leave the
			// provided winner unpromoted while the compile map
			// ships the old version.
			winnerCoord := make(map[string]string, len(allExtRemote))
			for _, art := range allExtRemote {
				key := artifactConflictKey(art.Coordinate)
				if cur, ok := winnerCoord[key]; !ok || artifactVersion(art.Coordinate).GreaterThan(artifactVersion(cur)) {
					winnerCoord[key] = art.Coordinate
				}
			}
			resolveEdge := func(coord string) string {
				if w, ok := winnerCoord[artifactConflictKey(coord)]; ok {
					return w
				}
				return coord
			}
			seen := make(map[string]bool, len(requiredMap))
			var queue []string
			for coord := range requiredMap {
				seen[coord] = true
				queue = append(queue, coord)
			}
			for len(queue) > 0 {
				coord := queue[0]
				queue = queue[1:]
				art, ok := byCoord[coord]
				if !ok {
					continue
				}
				for _, childCoord := range art.Dependencies {
					childCoord = resolveEdge(childCoord)
					if seen[childCoord] {
						continue
					}
					seen[childCoord] = true
					queue = append(queue, childCoord)
					if prov, ok := requiredProvidedMap[childCoord]; ok {
						prov.Scope = resolver.ScopeCompile
						delete(requiredProvidedMap, childCoord)
						requiredMap[childCoord] = prov
					}
				}
			}
		}
		// The box can still hold a loser version of an artifact —
		// from a sync that ran before Retain existed, from a
		// resolver switch, or from a hand edit — and the maps
		// above are keyed by full coordinate, so both versions
		// reached the build and the same classes were compiled
		// twice. Collapse each map by conflict key keeping the
		// highest version, Gradle's own rule (and the Maven
		// branch's). DeduplicateVersions is not used here: its
		// BFS closure walks Dependencies edges, which old
		// Gradle-box artifacts do not carry (fresh Gradle syncs
		// store them since the graph fix, but an old box must
		// still not drop transitives), so it would drop
		// transitives.
		requiredMap = collapseByConflictKey(requiredMap)
		requiredProvidedMap = collapseByConflictKey(requiredProvidedMap)
	} else {
		// Collapse to one version per artifact: the box can hold
		// losers from a sync that ran before conflict resolution
		// existed, and the build must never see two versions of the
		// same artifact. The Gradle branch above is left alone —
		// Gradle resolves conflicts itself and its artifacts do not
		// carry the Dependencies edges this filter walks.
		//
		// Shared dependencies (config `shared_deps:`) are roots
		// here too: they are resolved like `dependencies:` (the
		// sync downloads them), their transitive deps are collected
		// like any other direct dep's, and the build's merge loop
		// then ships the shared artifact itself whole instead of
		// merging it. A shared dep that is also in `dependencies:`
		// is the same root twice — collectRequiredDeps dedupes by
		// coordinate, so it is collected once.
		roots := append(append(append(append([]string(nil), compileDeps...), cfg.SharedDeps...), cfg.ProvidedDependencies...), cfg.CompileTime...)
		// FP1-1: only the compile roots seed the scope promotion
		// in DeduplicateVersions — a provided root must never
		// promote its own closure to compile.
		compileRoots := append(append([]string(nil), compileDeps...), cfg.SharedDeps...)
		allExtRemote = resolver.DeduplicateVersions(allExtRemote, roots, compileRoots)

		// Direct dependencies. The scope is forced, not taken from
		// the box: DeduplicateVersions above collapses every
		// version of a library to the highest one, and the winner
		// can carry provided scope (an `override:` to a newer
		// version resolves as provided) — the merge loop would
		// then silently skip a library the author asked to ship.
		// Clone: the artifact object is shared with allExtRemote.
		var direct []resolver.Artifact
		for _, coord := range append(append([]string(nil), compileDeps...), cfg.SharedDeps...) {
			if HasExtFold(coord, ".jar") || HasExtFold(coord, ".aar") {
				continue // skip local
			}
			if art := findArtifactByCoordOrKey(allExtRemote, coord); art != nil {
				c := *art
				c.Scope = resolver.ScopeCompile
				direct = append(direct, c)
			}
		}
		ls.collectRequiredDeps(allExtRemote, direct, requiredMap)

		// Direct project provided dependencies. Same forcing in
		// the other direction: a library the author listed as
		// provided stays provided even when the box's winning
		// version was stored as compile (dual-listed libraries).
		var directProvided []resolver.Artifact
		for _, coord := range cfg.ProvidedDependencies {
			if HasExtFold(coord, ".jar") || HasExtFold(coord, ".aar") {
				continue
			}
			if art := findArtifactByCoordOrKey(allExtRemote, coord); art != nil {
				c := *art
				c.Scope = resolver.ScopeProvided
				directProvided = append(directProvided, c)
			}
		}
		for _, coord := range cfg.CompileTime {
			if HasExtFold(coord, ".jar") || HasExtFold(coord, ".aar") {
				continue
			}
			if art := findArtifactByCoordOrKey(allExtRemote, coord); art != nil {
				c := *art
				c.Scope = resolver.ScopeProvided
				directProvided = append(directProvided, c)
			}
		}
		ls.collectRequiredDeps(allExtRemote, directProvided, requiredProvidedMap)
	}

	var required []resolver.Artifact
	for _, art := range requiredMap {
		required = append(required, art)
	}

	var requiredProjectProvided []resolver.Artifact
	for _, art := range requiredProvidedMap {
		requiredProjectProvided = append(requiredProjectProvided, art)
	}

	// Local JARs/AARs
	var local []resolver.Artifact
	var localAars []string
	if includeLocal {
		// A local file listed under both `dependencies:` and
		// `shared_deps:` is one artifact, not two — the merge
		// loop must see it once (as shared, whole).
		seenLocal := make(map[string]bool)
		for _, dep := range append(append([]string(nil), cfg.Dependencies...), cfg.SharedDeps...) {
			if seenLocal[dep] {
				continue
			}
			seenLocal[dep] = true
			if HasExtFold(dep, ".jar") || HasExtFold(dep, ".aar") {
				ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(dep), "."))
				localPath := filepath.Join(ls.fs.LocalDepsDir(), dep)
				local = append(local, resolver.Artifact{
					Coordinate:   dep,
					Scope:        resolver.ScopeCompile,
					ArtifactFile: localPath,
					Packaging:    ext,
					Dependencies: []string{},
				})

				if ext == "aar" {
					localAars = append(localAars, localPath)
				}
			}
		}

		// Extract local AARs
		if len(localAars) > 0 {
			if _, err := ls.ExtractAars(localAars); err != nil {
				return nil, err
			}
		}
	}

	results = append(results, required...)
	if includeLocal {
		results = append(results, local...)
	}
	if includeAi2ProvidedDeps {
		ai2Prov, err := ls.ProvidedDependencies(cfg)
		if err == nil {
			results = append(results, ai2Prov...)
		}
	}
	if includeProjectProvidedDeps {
		results = append(results, requiredProjectProvided...)
	}

	// An `override:` entry replaces its provided library here too:
	// a compile/runtime dependency with the same group:artifact as
	// an override is merged at the override version, not the
	// declared one (see applyOverrides). Applied before the sort
	// so the result order stays deterministic.
	results = ls.applyOverrides(cfg, results)

	// The required maps above iterate in Go's random map order, so
	// the result order changed on every run — and with it the merge
	// order, AndroidRuntime.jar, the DEX output and the libraries
	// list, breaking reproducible builds on any project with more
	// than a couple of dependencies. Sort by coordinate (then file)
	// so every caller sees the same order every time.
	sort.Slice(results, func(i, j int) bool {
		if results[i].Coordinate != results[j].Coordinate {
			return results[i].Coordinate < results[j].Coordinate
		}
		return results[i].ArtifactFile < results[j].ArtifactFile
	})

	return results, nil
}

// findArtifactByCoordOrKey returns the artifact with the exact
// coordinate, or — when conflict resolution replaced that version
// with a higher one — the highest-version artifact with the same
// group:artifact:type[:classifier]. It returns nil when the key is absent.
// A direct dependency that loses to a higher transitive version must
// still resolve (to the winner); an exact-coordinate lookup would
// silently drop it.
// A bare g:a:v coordinate (no packaging spelled, the aixfy.yml
// form) also matches by group:artifact:version triple: it parses
// with packaging "jar", so its conflict key (g:a:jar) never matches
// a resolved AAR (g:a:aar:v) — without the triple fallback a direct
// AAR root resolved to nothing and the build shipped an .aix with
// an empty "libraries" list (J12 AarRes, Phase 4). An explicitly
// packaged coordinate never takes the triple fallback.
func findArtifactByCoordOrKey(all []resolver.Artifact, coord string) *resolver.Artifact {
	var best *resolver.Artifact
	var bestVer resolver.MavenVersion
	for i := range all {
		art := &all[i]
		if art.Coordinate == coord {
			return art
		}
		if artifactConflictKey(art.Coordinate) != artifactConflictKey(coord) {
			continue
		}
		if v := artifactVersion(art.Coordinate); best == nil || v.GreaterThan(bestVer) {
			best, bestVer = art, v
		}
	}
	if best != nil || !coordIsBare(coord) {
		return best
	}
	for i := range all {
		art := &all[i]
		if artifactTriple(art.Coordinate) != artifactTriple(coord) {
			continue
		}
		if v := artifactVersion(art.Coordinate); best == nil || v.GreaterThan(bestVer) {
			best, bestVer = art, v
		}
	}
	return best
}

// coordIsBare reports whether a coordinate spells no packaging
// (exactly three colon-separated parts, g:a:v). A bare coordinate
// takes the packaging the POM declares; an explicit one does not.
func coordIsBare(coord string) bool {
	return len(strings.Split(coord, ":")) == 3
}

// artifactTriple returns the group:artifact:version triple of a
// coordinate (packaging-agnostic), or the raw coordinate when it
// does not parse.
func artifactTriple(coord string) string {
	c, err := resolver.ParseArtifactCoordinate(coord)
	if err != nil {
		return coord
	}
	return c.GroupID + ":" + c.ArtifactID + ":" + c.Version
}

// collapseByConflictKey keeps one artifact per conflict key
// (group:artifact:type[:classifier]) — the highest version — and
// drops the rest. The result is keyed by the winning coordinate,
// like the maps it collapses.
func collapseByConflictKey(m map[string]resolver.Artifact) map[string]resolver.Artifact {
	best := make(map[string]resolver.Artifact)
	for _, art := range m {
		key := artifactConflictKey(art.Coordinate)
		if cur, ok := best[key]; !ok || artifactVersion(art.Coordinate).GreaterThan(artifactVersion(cur.Coordinate)) {
			best[key] = art
		}
	}
	out := make(map[string]resolver.Artifact, len(best))
	for _, art := range best {
		out[art.Coordinate] = art
	}
	return out
}

// artifactConflictKey returns the group:artifact[:classifier] of a
// coordinate, or the raw coordinate when it does not parse.
func artifactConflictKey(coord string) string {
	c, err := resolver.ParseArtifactCoordinate(coord)
	if err != nil {
		return coord
	}
	return c.ConflictKey()
}

// artifactVersion parses the version out of a coordinate; an
// unparseable coordinate yields the zero version.
func artifactVersion(coord string) resolver.MavenVersion {
	c, err := resolver.ParseArtifactCoordinate(coord)
	if err != nil {
		return resolver.MavenVersion{}
	}
	return resolver.ParseMavenVersion(c.Version)
}

// collectRequiredDeps walks the kept graph from the direct roots
// (already scope-forced by the caller: compile for the compile
// roots, provided for the provided roots) and records every
// reachable artifact in collected.
//
// FP1-1: the scope is re-derived from reachability along the walk,
// not taken from the box. A child reached from a compile/runtime
// parent is needed at runtime even when the box stored it as
// provided (a higher provided version won the conflict), so a
// below-compile child of such a parent is promoted to compile.
// The promotion target is always compile, never the parent's
// scope: the child was provided, hence on the javac classpath,
// and promoting it to runtime would drop it from that classpath.
// A compile/runtime child keeps its own scope, so a runtime
// winner never becomes compile. First visit wins: within one walk
// every parent promotes the same way, so the result does not
// depend on visit order.
func (ls *LibService) collectRequiredDeps(
	all []resolver.Artifact,
	direct []resolver.Artifact,
	collected map[string]resolver.Artifact,
) {
	byCoord := make(map[string]resolver.Artifact, len(all))
	for _, item := range all {
		byCoord[item.Coordinate] = item
	}
	var walk func(art resolver.Artifact, effScope resolver.Scope)
	walk = func(art resolver.Artifact, effScope resolver.Scope) {
		if _, exists := collected[art.Coordinate]; exists {
			return
		}
		cp := art
		cp.Scope = effScope
		collected[art.Coordinate] = cp
		for _, childCoord := range art.Dependencies {
			child, ok := byCoord[childCoord]
			if !ok {
				continue
			}
			childScope := child.Scope
			if scopeRankOf(effScope) >= scopeRankOf(resolver.ScopeCompile) && scopeRankOf(childScope) < scopeRankOf(resolver.ScopeCompile) {
				childScope = resolver.ScopeCompile
			}
			walk(child, childScope)
		}
	}
	for _, art := range direct {
		walk(art, art.Scope)
	}
}

// scopeRankOf orders scopes for the FP1-1 promotion: compile and
// runtime ship, provided and test do not.
func scopeRankOf(s resolver.Scope) int {
	switch s {
	case resolver.ScopeCompile, resolver.ScopeRuntime:
		return 2
	case resolver.ScopeProvided:
		return 1
	default:
		return 0
	}
}

// ExtractAars extracts every AAR that needs it and reports how many
// were actually extracted: a warm sync extracts none (the validity
// check below reuses a complete, fresh extraction), so callers must
// not announce "Extracting N AARs..." before the call — on a warm
// sync that line claimed work that never happened.
// ExtractAars extracts every AAR that is missing, partial or
// stale, and returns how many were actually extracted. The
// extractions run in parallel (item 12): each AAR unzips into its
// own dest dir, so the workers never touch each other's output —
// the dest is a function of the AAR's path (see aarExtractDest),
// and the same AAR listed twice is deduped by dest before the
// fan-out, so two workers can never extract into one directory.
// Workers are capped at 8, like the download pool and the
// fingerprint hasher. The first error in INPUT order is the one
// returned (same AAR named as the old sequential loop named),
// with the count of extractions that did succeed; the callers
// only read the count when there is no error.
func (ls *LibService) ExtractAars(aars []string) (int, error) {
	if len(aars) == 0 {
		return 0, nil
	}
	type job struct {
		aar  string
		dest string
	}
	jobs := make([]job, 0, len(aars))
	seen := map[string]bool{}
	for _, aar := range aars {
		dest := ls.aarExtractDest(aar)
		if seen[dest] {
			continue
		}
		seen[dest] = true
		jobs = append(jobs, job{aar, dest})
	}
	type result struct {
		extracted bool
		err       error
	}
	results := make([]result, len(jobs))
	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	if workers < 1 {
		workers = 1
	}
	if workers > len(jobs) {
		workers = len(jobs)
	}
	work := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				results[i].extracted, results[i].err = ls.extractOneAar(jobs[i].aar, jobs[i].dest)
			}
		}()
	}
	for i := range jobs {
		work <- i
	}
	close(work)
	wg.Wait()
	extracted := 0
	for i := range jobs {
		if results[i].err != nil {
			return extracted, results[i].err
		}
		if results[i].extracted {
			extracted++
		}
	}
	return extracted, nil
}

// aarExtractDest is the directory an AAR extracts into: local
// AARs under .AIXFY/build/extracted-aars/<name> (the name a
// function of the path relative to deps/, so two AARs sharing a
// basename in different sub-directories get different dirs),
// remote AARs next to the AAR itself.
func (ls *LibService) aarExtractDest(aar string) string {
	if strings.HasPrefix(aar, ls.fs.LocalDepsDir()) {
		// The extraction dir name is a function of the AAR's
		// path relative to deps/ (see
		// resolver.LocalAarExtractName): two AARs sharing a
		// basename in different sub-directories get different
		// dirs instead of extracting into each other.
		name := strings.TrimSuffix(filepath.Base(aar), filepath.Ext(aar))
		if rel, err := filepath.Rel(ls.fs.LocalDepsDir(), aar); err == nil {
			name = resolver.LocalAarExtractName(rel)
		}
		return filepath.Join(ls.fs.BuildAarsDir(), name)
	}
	name := strings.TrimSuffix(filepath.Base(aar), filepath.Ext(aar))
	return filepath.Join(filepath.Dir(aar), name)
}

// extractOneAar extracts a single AAR into dest when the
// extraction there is missing, partial/corrupt, or older than the
// AAR — and reports whether it extracted anything. A stale
// extraction used to be reused forever; a resource-only AAR used
// to be re-extracted on every build because classes.jar was
// required unconditionally (see aarExtractionValid).
func (ls *LibService) extractOneAar(aar, dest string) (bool, error) {
	if ls.aarExtractionValid(aar, dest) {
		return false, nil
	}
	_ = os.RemoveAll(dest)
	if err := utils.Unzip(aar, dest); err != nil {
		return false, err
	}
	return true, nil
}

// aarExtractionValid reports whether dest holds a complete, fresh
// extraction of aar: AndroidManifest.xml present, and classes.jar
// present — unless the AAR itself ships no classes.jar (a
// resource-only AAR), in which case the manifest alone proves the
// extraction. Freshness is judged against the AAR's mtime using the
// manifest when there is no classes.jar. A resource-only extraction
// used to be re-extracted on every build because classes.jar was
// required unconditionally.
func (ls *LibService) aarExtractionValid(aar, dest string) bool {
	manifest := filepath.Join(dest, "AndroidManifest.xml")
	manInfo, err := os.Stat(manifest)
	if err != nil {
		return false
	}
	aarInfo, err := os.Stat(aar)
	if err != nil {
		return false
	}
	if jarInfo, err := os.Stat(filepath.Join(dest, "classes.jar")); err == nil {
		return !jarInfo.ModTime().Before(aarInfo.ModTime())
	}
	// No classes.jar in the extraction: valid only if the AAR
	// itself ships none, otherwise the extraction is partial.
	if aarHasClassesJar(aar) {
		return false
	}
	return !manInfo.ModTime().Before(aarInfo.ModTime())
}

// aarHasClassesJar reports whether the AAR archive contains a
// classes.jar entry. On any read error it returns true (conservative:
// treat the extraction as incomplete so it is redone, surfacing the
// real error from the unzip).
func aarHasClassesJar(aar string) bool {
	r, err := zip.OpenReader(aar)
	if err != nil {
		return true
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name == "classes.jar" {
			return true
		}
	}
	return false
}

func (ls *LibService) BuildLibArtifacts() ([]resolver.Artifact, error) {
	var res []resolver.Artifact
	for _, key := range ls.BuildLibsBox.Keys() {
		art, err := ls.BuildLibsBox.Get(key)
		if err == nil && art != nil {
			ls.adjustArtifactPaths(art)
			res = append(res, *art)
		}
	}
	return res, nil
}

func (ls *LibService) findArtifact(box *resolver.CacheBox, coord string) (*resolver.Artifact, error) {
	art, err := box.Get(coord)
	if err != nil || art == nil {
		ls.logFindArtifactErrorOnce(coord)
		return nil, fmt.Errorf("missing library in cache: %s", coord)
	}
	ls.adjustArtifactPaths(art)
	return art, nil
}

// logFindArtifactErrorOnce reports a missing library in the cache
// only the first time that exact coordinate is missed in this
// process: several callers resolve the same jar in one run
// (doctor checks it twice), and the error is still returned every
// time — only the preamble noise is deduped. Different coordinates
// still print each once.
func (ls *LibService) logFindArtifactErrorOnce(coord string) {
	if ls.loggedFindErrs == nil {
		ls.loggedFindErrs = make(map[string]bool)
	}
	if ls.loggedFindErrs[coord] {
		return
	}
	ls.loggedFindErrs[coord] = true
	ls.lgr.Err(fmt.Sprintf("Unable to find a required library in cache: %s", coord))
	ls.lgr.Log(color.GreenString("→ ")+"Try running `aixfy sync`", "    ")
}

func (ls *LibService) ProcessorJar() (string, error) {
	if path, err := ls.fs.ResolveFilePath("tools", "aixfy-processor.jar"); err == nil {
		if err := ls.verifyOwnJar(path); err != nil {
			return "", err
		}
		return path, nil
	}
	art, err := ls.findArtifact(ls.BuildLibsBox, AIXFYApCoord)
	if err != nil {
		return "", err
	}
	jar, err := art.ClassesJar()
	if err != nil {
		return "", err
	}
	// CacheBox fallback: outside the signed manifest (Maven
	// checksum-verified instead) — warn, do not fail.
	ls.warnJarOutsideManifest(jar)
	return jar, nil
}

// CategoryCheckJar resolves tools/aixfy-category-check.jar — the
// tiny diagnostic-only processor the editors run at typing time
// (see apt.go). It is verified against the signed tools manifest
// like the other own jars (verifyOwnJar warns and proceeds when
// the manifest has no entry for it, e.g. a stale install). There
// is no CacheBox fallback: the jar ships only in the tool tree,
// never as a Maven artifact.
func (ls *LibService) CategoryCheckJar() (string, error) {
	path, err := ls.fs.ResolveFilePath("tools", "aixfy-category-check.jar")
	if err != nil {
		return "", err
	}
	if err := ls.verifyOwnJar(path); err != nil {
		return "", err
	}
	return path, nil
}

// AsmJar resolves tools/asm-9.11.1.jar — the ASM library the R8
// debug-attribute strip (runStripTool), deannotateSources and
// obfuscate_strings all put on a JVM classpath. It is verified
// against the signed tools manifest like the other own jars
// (verifyOwnJar warns and proceeds when the manifest has no
// entry for it, e.g. a stale install). There is no CacheBox
// fallback: the jar ships only in the tool tree, never as a
// Maven artifact. Doctor checks it (C8R10-01): a body-corrupt
// asm jar used to install with exit 0 and fail only later, at
// the first --r8 build.
func (ls *LibService) AsmJar() (string, error) {
	path, err := ls.fs.ResolveFilePath("tools", "asm-9.11.1.jar")
	if err != nil {
		return "", err
	}
	if err := ls.verifyOwnJar(path); err != nil {
		return "", err
	}
	return path, nil
}

// RtJar resolves tools/rt.jar — the desugar bootclasspath
// fallback for a JDK-8-layout JDK (the build falls back to it
// when the JDK carries neither jmods/java.base.jmod nor its own
// rt.jar). Verified against the signed tools manifest like the
// other own jars; no CacheBox fallback — it ships only in the
// tool tree. Doctor checks it (C8R10-01): on the supported JDK
// 17 the bundled rt.jar is dormant, but a corrupt one is still
// refused at install time rather than left to break desugar on
// a legacy JDK.
func (ls *LibService) RtJar() (string, error) {
	path, err := ls.fs.ResolveFilePath("tools", "rt.jar")
	if err != nil {
		return "", err
	}
	if err := ls.verifyOwnJar(path); err != nil {
		return "", err
	}
	return path, nil
}

func (ls *LibService) R8Jar() (string, error) {
	// NEW-16: the signed tools manifest was regenerated +
	// re-signed from the current tree (release.sh --dry-run,
	// 2026-11-27), so the bundled 9.5.33 d8.jar hash now
	// matches and this jar is hash-checked like
	// JetifierJar/PgJars. A tampered d8.jar is refused; an
	// unlisted r8.jar (legacy name) warns and resolves.
	if path, err := ls.fs.ResolveFilePath("optimizers", "r8", "d8.jar"); err == nil {
		if err := ls.verifyOwnJar(path); err != nil {
			return "", err
		}
		return path, nil
	}
	if path, err := ls.fs.ResolveFilePath("optimizers", "r8", "r8.jar"); err == nil {
		if err := ls.verifyOwnJar(path); err != nil {
			return "", err
		}
		return path, nil
	}
	art, err := ls.findArtifact(ls.BuildLibsBox, R8Coord)
	if err != nil {
		return "", err
	}
	jar, err := art.ClassesJar()
	if err != nil {
		return "", err
	}
	// CacheBox fallback: outside the signed manifest (Maven
	// checksum-verified instead) — warn, do not fail, like every
	// sibling accessor.
	ls.warnJarOutsideManifest(jar)
	return jar, nil
}

func (ls *LibService) JetifierJar() (string, error) {
	if path, err := ls.fs.ResolveFilePath("tools", "jetifier.jar"); err == nil {
		// D-P2-8: the bundled jetifier jar runs unchecked no
		// longer — it is hash-checked against the signed manifest
		// like the other own jars.
		if err := ls.verifyOwnJar(path); err != nil {
			return "", err
		}
		return path, nil
	}
	// Cache fallback, like ProcessorJar/R8Jar/DesugarJar: a synced
	// jetifier artifact in the build-libs box is usable too.
	if path, err := ls.findCachedJarByArtifact("jetifier"); err == nil {
		// CacheBox fallback: outside the signed manifest (Maven
		// checksum-verified instead) — warn, do not fail.
		ls.warnJarOutsideManifest(path)
		return path, nil
	}
	return "", fmt.Errorf("jetifier library is absent")
}

// findCachedJarByArtifact finds a cached artifact whose artifact id
// is exactly artifactID (case-insensitive) and returns its classes
// jar. The old substring match could return any artifact merely
// containing the name (e.g. "jetifier-processor" for "jetifier"),
// and BuildLibArtifacts iterates the box in map order, so which one
// won was random. Exact matches are now collected and sorted —
// newest version first, full coordinate as tie-break — so the
// winner is deterministic.
func (ls *LibService) findCachedJarByArtifact(artifactID string) (string, error) {
	arts, err := ls.BuildLibArtifacts()
	if err != nil {
		return "", err
	}
	type match struct {
		jar     string
		coord   string
		version resolver.MavenVersion
	}
	var matches []match
	for _, art := range arts {
		if !strings.EqualFold(art.ArtifactId(), artifactID) {
			continue
		}
		jar, err := art.ClassesJar()
		if err != nil || jar == "" {
			continue
		}
		matches = append(matches, match{jar: jar, coord: art.Coordinate, version: resolver.ParseMavenVersion(art.VersionStr())})
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("no cached artifact matching %q", artifactID)
	}
	sort.Slice(matches, func(i, j int) bool {
		if c := matches[i].version.CompareTo(matches[j].version); c != 0 {
			return c > 0 // newest version first
		}
		return matches[i].coord < matches[j].coord
	})
	return matches[0].jar, nil
}

// ErrAixfycAbsent marks "no AixfyC driver jar on disk at all" —
// the one case where callers may fall back to the stock kotlinc /
// KaptCli path. A driver that IS present but whose engine jars
// are missing or fail verification is a broken/tampered install
// and must fail loudly, never silently fall back (docs/
// jar-security.md: the engine jars are hash-verified before any
// JVM spawn).
var ErrAixfycAbsent = errors.New("AixfyC driver jar not found")

// KotlinEngineJarNames are the JetBrains engine jars the AixfyC
// driver runs against, in the exact order the old signed fat jar
// merged them (first wins on duplicate entries — compiler-
// embeddable's kotlin_builtins/kotlin_module copies win over the
// stdlib/reflect ones, exactly as in the merge). They ship
// UNSIGNED, byte-identical to upstream, under
// compilers/kotlin-compiler/engine/: jarsigner-signing 31k engine
// classes made the JVM verify a SHA-256 digest on every class
// load and roughly doubled cold class loading, and the design
// (docs/jar-security.md) never re-signs a third-party engine —
// the Go side hash-verifies every engine jar against the signed
// tools manifest instead. Only our small driver jar
// (kotlin-compiler-<version>.jar, ~17 classes) is signed and
// token-gated.
func KotlinEngineJarNames() []string {
	return []string{
		"kotlin-compiler-embeddable-" + KotlinEngineVersion + ".jar",
		"kotlin-annotation-processing-embeddable-" + KotlinEngineVersion + ".jar",
		"kotlin-stdlib-" + KotlinEngineVersion + ".jar",
		"kotlin-reflect-" + KotlinEngineVersion + ".jar",
		"kotlin-daemon-embeddable-" + KotlinEngineVersion + ".jar",
		"kotlin-script-runtime-" + KotlinEngineVersion + ".jar",
		"kotlinx-coroutines-core-jvm-1.8.0.jar",
		"trove4j-1.0.20200330.jar",
		"annotations-13.0.jar",
	}
}

// jarHasEntry reports whether the jar at path contains entry.
// Used to tell a legacy fat driver jar (engine merged inside,
// pre-split installs) from the split driver: the fat jar carries
// the engine's main class, the split driver does not.
func jarHasEntry(path, entry string) bool {
	r, err := zip.OpenReader(path)
	if err != nil {
		return false
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name == entry {
			return true
		}
	}
	return false
}

// AixfycClasspath returns the full classpath the AixfyC driver
// JVM runs on: the signed driver jar first, then the unsigned
// JetBrains engine jars in merge order. Every jar is verified
// against the signed tools manifest before this returns — the
// driver with verifyOwnJar, each engine jar with the strict
// check (a manifest that does not list an engine jar refuses
// it, like the ProGuard jars: an unlisted engine jar is a
// planted jar, not a fallback). A missing engine jar is a loud
// error naming the file. The one exception is a legacy fat
// driver jar (an install from before the split, engine merged
// inside the signed jar): it needs no engine jars and returns
// as a one-entry classpath, hash-verified as before.
func (ls *LibService) AixfycClasspath() ([]string, error) {
	driver, err := ls.aixfycDriverJar()
	if err != nil {
		return nil, err
	}
	if jarHasEntry(driver, "org/jetbrains/kotlin/cli/jvm/K2JVMCompiler.class") {
		return []string{driver}, nil // legacy fat jar
	}
	cp := []string{driver}
	names := KotlinEngineJarNames()
	paths := make([]string, len(names))
	for i, name := range names {
		path, err := ls.fs.ResolveFilePath("compilers", "kotlin-compiler", "engine", name)
		if err != nil {
			return nil, fmt.Errorf("Kotlin engine jar %s not found (expected at compilers/kotlin-compiler/engine/) — the Aixfy install is incomplete: reinstall Aixfy or restore compilers/kotlin-compiler/ from git", name)
		}
		paths[i] = path
	}
	// Verify the nine engine jars in parallel (2026-12-17
	// speed round): on the first build after an install or
	// upgrade none has a persisted verdict yet, and hashing
	// 65 MB one jar at a time sat on the critical path before
	// compiling. Later builds replay persisted verdicts
	// (jarsecurity disk cache) and this is all stat calls.
	// Errors are reported in jar order, exactly as the
	// sequential loop reported them.
	errs := make([]error, len(paths))
	var wg sync.WaitGroup
	for i, path := range paths {
		wg.Add(1)
		go func(i int, path string) {
			defer wg.Done()
			errs[i] = ls.verifyOwnJarStrict(path)
		}(i, path)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return append(cp, paths...), nil
}

// aixfycDriverJar resolves and verifies only the driver jar.
func (ls *LibService) aixfycDriverJar() (string, error) {
	// Primary: versioned path compilers/kotlin-compiler/kotlin-compiler-<version>.jar
	if path, err := ls.fs.ResolveFilePath("compilers", "kotlin-compiler", "kotlin-compiler-"+KotlinEngineVersion+".jar"); err == nil {
		if err := ls.verifyOwnJar(path); err != nil {
			return "", err
		}
		return path, nil
	}
	// Fallback: unversioned compilers/kotlin-compiler/kotlin-compiler.jar.
	// Say so: the unversioned jar may be an older compiler than the
	// versioned one the build expects.
	if path, err := ls.fs.ResolveFilePath("compilers", "kotlin-compiler", "kotlin-compiler.jar"); err == nil {
		ls.lgr.Warn(fmt.Sprintf("Using unversioned kotlin-compiler.jar (expected kotlin-compiler-%s.jar) — it may be an older compiler.", KotlinEngineVersion))
		if err := ls.verifyOwnJar(path); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", fmt.Errorf("%w: kotlin-compiler-%s.jar not found (expected at compilers/kotlin-compiler/)", ErrAixfycAbsent, KotlinEngineVersion)
}

// AixfycJar returns the path to our custom AixfyC Kotlin compiler
// driver JAR (kotlin-compiler-<version>.jar) — since the split
// a small signed driver-only jar; the JetBrains engine jars it
// runs against live unsigned in compilers/kotlin-compiler/
// engine/ (see AixfycClasspath, which is what compile paths must
// put on the JVM classpath). AixfycJar still verifies the whole
// set, so existence checks (doctor, sync self-heal, HasLocalKotlin)
// fail on a missing/tampered engine jar exactly like a spawn
// would. Source lives at aixfy-kotlin-compiler/src/...
func (ls *LibService) AixfycJar() (string, error) {
	cp, err := ls.AixfycClasspath()
	if err != nil {
		return "", err
	}
	return cp[0], nil
}

// ErrAixfyXtendAbsent marks "no AixfyXtend driver jar on disk
// at all" — the one case where callers may fall back to the
// sync-box Eclipse jars. A driver that IS present but whose
// engine jar is missing or fails verification is a broken/
// tampered install and must fail loudly, never silently fall
// back (docs/jar-security.md).
var ErrAixfyXtendAbsent = errors.New("AixfyXtend driver jar not found")

// XtendEngineJarName is the unsigned merged Eclipse engine jar
// beside the driver. The 42 engine jars cannot ship as separate
// upstream files without losing the merged META-INF/services
// concatenation and the plugin.properties key union (+ the two
// EMF package-path copies) the fat jar carried, so they stay
// merged into ONE engine jar — unsigned, which is the point:
// jarsigner-signing 14k engine classes made the JVM verify a
// SHA-256 digest on every class load. Only our small driver jar
// is signed and token-gated; the Go side hash-verifies the
// engine jar against the signed tools manifest instead.
const XtendEngineJarName = "xtend-engine-" + XtendVersion + ".jar"

// AixfyXtendClasspath returns the full classpath the AixfyXtend
// driver JVM runs on: the signed driver jar first, then the
// unsigned Eclipse engine jar. Both are verified against the
// signed tools manifest before this returns — the driver with
// verifyOwnJar, the engine jar with the strict check (a
// manifest that does not list it refuses it). A missing engine
// jar is a loud error naming the file. The one exception is a
// legacy fat driver jar (pre-split install, engine merged
// inside the signed jar): a one-entry classpath, as before.
func (ls *LibService) AixfyXtendClasspath() ([]string, error) {
	driver, err := ls.aixfyXtendDriverJar()
	if err != nil {
		return nil, err
	}
	if jarHasEntry(driver, "org/eclipse/xtend/core/compiler/batch/XtendBatchCompiler.class") {
		return []string{driver}, nil // legacy fat jar
	}
	engine, err := ls.fs.ResolveFilePath("compilers", "xtend-compiler", XtendEngineJarName)
	if err != nil {
		return nil, fmt.Errorf("Xtend engine jar %s not found (expected at compilers/xtend-compiler/) — the Aixfy install is incomplete: reinstall Aixfy or restore compilers/xtend-compiler/ from git", XtendEngineJarName)
	}
	if err := ls.verifyOwnJarStrict(engine); err != nil {
		return nil, err
	}
	return []string{driver, engine}, nil
}

// aixfyXtendDriverJar resolves and verifies only the driver jar.
func (ls *LibService) aixfyXtendDriverJar() (string, error) {
	// Primary: versioned path compilers/xtend-compiler/aixfy-xtend-compiler-<version>.jar
	if path, err := ls.fs.ResolveFilePath("compilers", "xtend-compiler", "aixfy-xtend-compiler-"+XtendVersion+".jar"); err == nil {
		if err := ls.verifyOwnJar(path); err != nil {
			return "", err
		}
		return path, nil
	}
	// Fallback: unversioned compilers/xtend-compiler/aixfy-xtend-compiler.jar.
	// Say so: the unversioned jar may be an older compiler than the
	// versioned one the build expects.
	if path, err := ls.fs.ResolveFilePath("compilers", "xtend-compiler", "aixfy-xtend-compiler.jar"); err == nil {
		ls.lgr.Warn(fmt.Sprintf("Using unversioned aixfy-xtend-compiler.jar (expected aixfy-xtend-compiler-%s.jar) — it may be an older compiler.", XtendVersion))
		if err := ls.verifyOwnJar(path); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", fmt.Errorf("%w: aixfy-xtend-compiler-%s.jar not found (expected at compilers/xtend-compiler/)", ErrAixfyXtendAbsent, XtendVersion)
}

// AixfyXtendJar returns the path to our custom AixfyXtend
// compiler driver JAR (aixfy-xtend-compiler-<version>.jar) —
// since the split a small signed driver-only jar; the Eclipse
// engine ships unsigned beside it as XtendEngineJarName (see
// AixfyXtendClasspath, which is what compile paths must put on
// the JVM classpath). AixfyXtendJar still verifies the whole
// set, so existence checks (doctor, sync self-heal) fail on a
// missing/tampered engine jar exactly like a spawn would.
// Source lives at aixfy-xtend-compiler/src/...
func (ls *LibService) AixfyXtendJar() (string, error) {
	cp, err := ls.AixfyXtendClasspath()
	if err != nil {
		return "", err
	}
	return cp[0], nil
}

// DaemonToolsJar resolves the javac/D8 daemon server jar
// (tools/aixfy-daemon-tools.jar, T4/T5). The jar is hash-checked
// against the signed tools manifest like the other own jars; a
// missing jar is an error, and the callers treat it as "no
// daemon available" — the build falls back to cold javac/D8,
// never fails. An install predating the daemon-tools jar (an
// old install) simply never engages the javac/D8 daemons.
func (ls *LibService) DaemonToolsJar() (string, error) {
	if path, err := ls.fs.ResolveFilePath("tools", "aixfy-daemon-tools.jar"); err == nil {
		if err := ls.verifyOwnJar(path); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", fmt.Errorf("aixfy-daemon-tools.jar not found (expected at tools/ — the javac/D8 daemons need it; rebuild it with scripts/rebuild-daemon-tools-jar.sh)")
}

func (ls *LibService) PgJars() ([]string, error) {
	if dir, err := ls.fs.ResolveFilePath("optimizers", "proguard"); err == nil {
		var jars []string
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, entry := range entries {
				if !entry.IsDir() && HasExtFold(entry.Name(), ".jar") {
					jars = append(jars, filepath.Join(dir, entry.Name()))
				}
			}
		}
		if len(jars) > 0 {
			// FP2-20: the glob puts EVERY *.jar in this dir on
			// ProGuard's classpath, so an unlisted jar must fail
			// loudly here, not warn-and-proceed: verifyOwnJar's
			// once-per-process "no-manifest-entry" warning could
			// already have been spent by an earlier jar, leaving
			// a planted jar fully silent — and ReadDir order puts
			// it ahead of the real ProGuard classes. A missing
			// manifest (or unsigned one) still only warns: with
			// nothing to check against there is no listing to
			// enforce, and dev trees have no manifest at all.
			for _, jar := range jars {
				if err := ls.verifyOwnJarStrict(jar); err != nil {
					return nil, err
				}
			}
			return jars, nil
		}
	}
	if path, err := ls.fs.ResolveFilePath("tools", "proguard.jar"); err == nil {
		if err := ls.verifyOwnJar(path); err != nil {
			return nil, err
		}
		return []string{path}, nil
	}

	art, err := ls.findArtifact(ls.BuildLibsBox, PgCoord)
	if err != nil {
		return nil, err
	}
	all, _ := ls.BuildLibArtifacts()
	idx := ls.buildClasspathIndex(all)
	jars, err := art.ClasspathJars(idx)
	if err != nil {
		return nil, err
	}
	if len(jars) > 0 {
		// CacheBox fallback: outside the signed manifest (Maven
		// checksum-verified instead) — warn, do not fail.
		ls.warnJarOutsideManifest(jars[0])
	}
	return jars, nil
}

func (ls *LibService) DesugarJar() (string, error) {
	if path, err := ls.fs.ResolveFilePath("tools", "aixfy-desugar.jar"); err == nil {
		if err := ls.verifyOwnJar(path); err != nil {
			return "", err
		}
		return path, nil
	}
	art, err := ls.findArtifact(ls.BuildLibsBox, DesugarCoord)
	if err != nil {
		return "", err
	}
	jar, err := art.ClassesJar()
	if err != nil {
		return "", err
	}
	// CacheBox fallback: outside the signed manifest (Maven
	// checksum-verified instead) — warn, do not fail.
	ls.warnJarOutsideManifest(jar)
	return jar, nil
}

// DesugarJdkLibsJar returns the desugared JDK library implementations
// jar (com.android.tools:desugar_jdk_libs:2.1.5): the java.time /
// List.of / streams classes D8 rewrites program references to.
// Primary: tools/desugar_jdk_libs-2.1.5.jar, shipped with the CLI
// like d8.jar. Fallback: the same coordinate in the build-libs box,
// for a CLI installed without the bundled jar.
func (ls *LibService) DesugarJdkLibsJar() (string, error) {
	if path, err := ls.fs.ResolveFilePath("tools", "desugar_jdk_libs-2.1.5.jar"); err == nil {
		// D-P2-8: hash-check the bundled jar against the signed
		// manifest like the other own jars.
		if err := ls.verifyOwnJar(path); err != nil {
			return "", err
		}
		return path, nil
	}
	art, err := ls.findArtifact(ls.BuildLibsBox, DesugarJdkLibsCoord)
	if err != nil {
		return "", err
	}
	jar, err := art.ClassesJar()
	if err != nil {
		return "", err
	}
	// CacheBox fallback: outside the signed manifest (Maven
	// checksum-verified instead) — warn, do not fail.
	ls.warnJarOutsideManifest(jar)
	return jar, nil
}

// DesugarJdkLibsConfig returns the path to the desugared-library
// configuration JSON D8 needs (--desugared-lib): the rewrite rules
// that map java.time.* / java.util.stream.* calls to their j$.*
// implementations. The JSON lives inside the configuration jar
// (META-INF/desugar/d8/desugar.json) and is extracted into the
// project's build files dir, so the path is stable for the D8
// invocation and cleaned with the build. Primary: the bundled
// tools/desugar_jdk_libs_configuration-2.1.5.jar; fallback: the
// same coordinate in the build-libs box.
func (ls *LibService) DesugarJdkLibsConfig() (string, error) {
	configJar := ""
	bundled := false
	if path, err := ls.fs.ResolveFilePath("tools", "desugar_jdk_libs_configuration-2.1.5.jar"); err == nil {
		configJar = path
		bundled = true
	} else {
		art, err := ls.findArtifact(ls.BuildLibsBox, DesugarJdkLibsConfigCoord)
		if err != nil {
			return "", err
		}
		jar, err := art.ClassesJar()
		if err != nil {
			return "", err
		}
		configJar = jar
	}
	// D-P2-8: the configuration jar is manifest-listed and its JSON
	// drives D8's desugaring — hash-check the bundled jar before
	// reading it; the CacheBox fallback is Maven-verified, warn
	// like the other accessors.
	if bundled {
		if err := ls.verifyOwnJar(configJar); err != nil {
			return "", err
		}
	} else {
		ls.warnJarOutsideManifest(configJar)
	}
	outDir := ls.fs.BuildFilesDir()
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", fmt.Errorf("could not create %s: %w", outDir, err)
	}
	outPath := filepath.Join(outDir, "desugar-jdk-libs-config.json")
	zr, err := zip.OpenReader(configJar)
	if err != nil {
		return "", fmt.Errorf("could not open %s: %w", configJar, err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != "META-INF/desugar/d8/desugar.json" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", fmt.Errorf("could not read %s from %s: %w", f.Name, configJar, err)
		}
		defer rc.Close()
		// FIMP-19: cap the config read (same 10 MiB budget as
		// D-P2-30's aix metadata cap): the entry is decompressed
		// without a size check, so a crafted config jar could OOM
		// the build. LimitReader(limit+1) so an entry past the
		// limit is refused instead of silently truncated. The real
		// desugar.json is kilobytes.
		data, err := io.ReadAll(io.LimitReader(rc, maxDesugarConfigBytes+1))
		if err != nil {
			return "", fmt.Errorf("could not read %s from %s: %w", f.Name, configJar, err)
		}
		if len(data) > maxDesugarConfigBytes {
			return "", fmt.Errorf("%s in %s exceeds the %d-byte config size limit", f.Name, configJar, maxDesugarConfigBytes)
		}
		if err := os.WriteFile(outPath, data, 0644); err != nil {
			return "", fmt.Errorf("could not write %s: %w", outPath, err)
		}
		return outPath, nil
	}
	return "", fmt.Errorf("%s has no META-INF/desugar/d8/desugar.json (expected the com.android.tools:desugar_jdk_libs_configuration jar)", configJar)
}

func (ls *LibService) RelocatorJar() (string, error) {
	if path, err := ls.fs.ResolveFilePath("tools", "aixfy-relocator.jar"); err == nil {
		if err := ls.verifyOwnJar(path); err != nil {
			return "", err
		}
		return path, nil
	}
	if path, err := ls.findCachedJarByArtifact("relocator"); err == nil {
		// CacheBox fallback: outside the signed manifest (Maven
		// checksum-verified instead) — warn, do not fail.
		ls.warnJarOutsideManifest(path)
		return path, nil
	}
	return "", fmt.Errorf("aixfy-relocator.jar not found (expected at tools/)")
}

// verifyOwnJar checks one bundled own jar against the signed tools
// manifest (pkg/jarsecurity.VerifyJar). A hash mismatch or a bad
// manifest signature fails loudly — the jar is never run. The
// no-manifest cases (no manifest file, unsigned manifest, jar not
// listed) only warn once per process: a developer checkout or a
// legacy install has no signed manifest yet, and failing those
// would break every build that predates manifest signing. See
// jarsecurity.VerifyJar for the exact policy.
// verifyOwnJarStrict is verifyOwnJar for jars that must be listed
// in the signed manifest when one exists (FP2-20, PgJars glob): an
// unlisted jar is a hard error naming the jar, not a warn-and-proceed
// — a planted jar must never reach an executed classpath silently.
// A missing or unsigned manifest still only warns, as in
// verifyOwnJar: with no trustworthy listing there is nothing to
// enforce against.
func (ls *LibService) verifyOwnJarStrict(path string) error {
	root, ok := ls.fs.ResolveLibPath()
	if !ok {
		ls.warnJarVerificationOnce("no-install-root", "jar security: cannot resolve the install root — skipping manifest verification")
		return nil
	}
	err := jarsecurity.VerifyJar(root, path)
	if err == nil {
		return nil
	}
	if errors.Is(err, jarsecurity.ErrNoManifest) || errors.Is(err, jarsecurity.ErrNoManifestSignature) {
		ls.warnJarVerificationOnce(errKind(err), fmt.Sprintf("%v — proceeding without full manifest verification for %s", err, path))
		return nil
	}
	return err
}

func (ls *LibService) verifyOwnJar(path string) error {
	root, ok := ls.fs.ResolveLibPath()
	if !ok {
		ls.warnJarVerificationOnce("no-install-root", "jar security: cannot resolve the install root — skipping manifest verification")
		return nil
	}
	err := jarsecurity.VerifyJar(root, path)
	if err == nil {
		return nil
	}
	if errors.Is(err, jarsecurity.ErrNoManifest) || errors.Is(err, jarsecurity.ErrNoManifestSignature) || errors.Is(err, jarsecurity.ErrNoManifestEntry) {
		ls.warnJarVerificationOnce(errKind(err), fmt.Sprintf("%v — proceeding without full manifest verification for %s", err, path))
		return nil
	}
	return err
}

// errKind maps a sentinel VerifyJar error to a stable dedup key
// for the once-per-process warning.
func errKind(err error) string {
	switch {
	case errors.Is(err, jarsecurity.ErrNoManifest):
		return "no-manifest"
	case errors.Is(err, jarsecurity.ErrNoManifestSignature):
		return "no-manifest-signature"
	case errors.Is(err, jarsecurity.ErrNoManifestEntry):
		return "no-manifest-entry"
	default:
		return "other"
	}
}

// warnJarOutsideManifest warns (once per process) that a jar came
// from the CacheBox fallback instead of the signed install tree.
func (ls *LibService) warnJarOutsideManifest(path string) {
	ls.warnJarVerificationOnce("box-fallback", fmt.Sprintf("jar security: %s is outside the signed manifest (CacheBox fallback, Maven checksum-verified) — proceeding without manifest verification", path))
}

var (
	jarWarnMu sync.Mutex
	jarWarned = map[string]bool{}
)

// warnJarVerificationOnce logs a jar-security warning at most once
// per process per key: a build resolves the same jars many times,
// and repeating the warning on every call would spam the log.
func (ls *LibService) warnJarVerificationOnce(key, msg string) {
	jarWarnMu.Lock()
	defer jarWarnMu.Unlock()
	if jarWarned[key] {
		return
	}
	jarWarned[key] = true
	ls.lgr.Warn(msg)
}

func (ls *LibService) HasLocalKotlin(ktVersion string) bool {
	if jar, err := ls.AixfycJar(); err == nil && jar != "" {
		return true
	}
	// The lib dir counts only when it holds a compiler: since
	// item 8 ships the Kotlin runtime (kotlin-stdlib.jar) in
	// compilers/kotlinc/<version>/lib, a bare dir lookup would
	// call a runtime-only install "local Kotlin" and sync would
	// stop fetching the compiler/kapt jars the KaptCli fallback
	// needs — then a build without the AixfyC jar would fail
	// with "kapt jar not resolved" instead of fetching them.
	libDir, err := ls.getKotlinLibDir(ktVersion)
	if err != nil {
		return false
	}
	return kotlinLibDirHasCompiler(libDir)
}

// kotlinLibDirHasCompiler reports whether a kotlinc lib dir holds
// a Kotlin compiler: the stock distribution's kotlin-compiler.jar,
// the Maven embeddable variant, or a Maven-assembled layout's
// versioned kotlin-compiler-<version>.jar (getKotlinLibDir already
// accepts a dir carrying that name, so this check must too —
// otherwise the dir is found and then rejected as "not a
// compiler"). The runtime jars alone (kotlin-stdlib.jar,
// annotations-13.0.jar — shipped in the tool tree since item 8 so
// builds never download the stdlib) are not a compiler, and must
// not make HasLocalKotlin or KotlincJars treat the dir as one.
func kotlinLibDirHasCompiler(libDir string) bool {
	for _, name := range []string{"kotlin-compiler-embeddable.jar", "kotlin-compiler.jar"} {
		if _, err := os.Stat(filepath.Join(libDir, name)); err == nil {
			return true
		}
	}
	entries, err := os.ReadDir(libDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if name := e.Name(); strings.HasPrefix(name, "kotlin-compiler-") && strings.HasSuffix(name, ".jar") {
			return true
		}
	}
	return false
}

func (ls *LibService) getKotlinLibDir(ktVersion string) (string, error) {
	// A Kotlin pin comes from aixfy.yml, so a crafted one used to
	// escape the tool tree: "2.4.21/../../../evil" joined into
	// compilers/kotlinc/<pin>/lib climbs out of the install root,
	// and every jar in the attacker's directory then landed on an
	// executed classpath (aixfy test, KaptCli fallback). A pin is a
	// single directory name, never a path — reject anything that
	// looks like one, and verify the resolved directory really
	// sits under compilers/kotlinc before returning it.
	if ktVersion == "" || strings.ContainsAny(ktVersion, `/\`) || strings.Contains(ktVersion, "..") {
		return "", fmt.Errorf("invalid Kotlin version %q", ktVersion)
	}
	exactPath := filepath.Join("compilers", "kotlinc", ktVersion, "lib")
	if dir, err := ls.fs.ResolveFilePath(exactPath); err == nil {
		if parent, perr := ls.fs.ResolveFilePath("compilers", "kotlinc"); perr == nil {
			if rel, rerr := filepath.Rel(parent, dir); rerr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return dir, nil
			}
		}
	}

	// The old fallback returned the FIRST directory under
	// compilers/kotlinc/ containing lib/ — a stale 1.8.0 install
	// shadowed the requested version with no warning. Only accept
	// a directory whose version matches the request: an exact
	// version dir, or one carrying a version marker for it.
	parentDir, err := ls.fs.ResolveFilePath("compilers", "kotlinc")
	if err == nil {
		var found []string
		entries, err := os.ReadDir(parentDir)
		if err == nil {
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				found = append(found, entry.Name())
				candidate := filepath.Join(parentDir, entry.Name(), "lib")
				if _, err := os.Stat(candidate); err != nil {
					continue
				}
				// Accept only when the dir name is the requested
				// version, or a version file inside it says so.
				if entry.Name() == ktVersion {
					return candidate, nil
				}
				if data, err := os.ReadFile(filepath.Join(candidate, "version.txt")); err == nil && strings.TrimSpace(string(data)) == ktVersion {
					return candidate, nil
				}
				if _, err := os.Stat(filepath.Join(candidate, "kotlin-compiler-"+ktVersion+".jar")); err == nil {
					return candidate, nil
				}
			}
		}
		if len(found) > 0 {
			return "", fmt.Errorf("unable to locate Kotlin compiler libraries for version %s (found: %s)", ktVersion, strings.Join(found, ", "))
		}
	}

	return "", fmt.Errorf("unable to locate Kotlin compiler libraries for version %s", ktVersion)
}

func (ls *LibService) KotlinRuntimeJars(ktVersion string) ([]string, error) {
	var jars []string
	if libDir, err := ls.getKotlinLibDir(ktVersion); err == nil {
		stdlib := filepath.Join(libDir, "kotlin-stdlib.jar")
		annotations := filepath.Join(libDir, "annotations-13.0.jar")
		stdlibFound := false
		if _, err := os.Stat(stdlib); err == nil {
			jars = append(jars, stdlib)
			stdlibFound = true
		}
		if _, err := os.Stat(annotations); err == nil {
			jars = append(jars, annotations)
		}
		// The stdlib is the runtime: annotations alone is not a
		// usable Kotlin runtime. Only return early when the
		// stdlib was found (annotations are optional); otherwise
		// fall through to the cache lookup below, which errors
		// when the stdlib is nowhere to be found.
		if stdlibFound {
			// Item 8: the stdlib ships bundled in the tool
			// tree (compilers/kotlinc/<version>/lib) — say
			// so at debug level, so a "where did the stdlib
			// come from" question has an answer in the log
			// instead of a download to go looking for.
			ls.lgr.Dbg(fmt.Sprintf("Kotlin stdlib %s from bundled compilers/kotlinc/%s/lib (no download)", ktVersion, ktVersion))
			return jars, nil
		}
	}

	// Fallback to checking caches, in order: the build-libs box
	// (other dev coordinates live there), the provided box (the
	// stdlib's home as a dev dependency — ensureKotlinDevDeps
	// fetches it there for Kotlin projects, so a stdlib an older
	// sync fetched must be found here; A4-L1: this lookup was
	// missing, so a provided-box stdlib never fed the fallback),
	// then the extension box (a stdlib declared under
	// dependencies: or pulled in transitively).
	coord := "org.jetbrains.kotlin:kotlin-stdlib:" + ktVersion
	for _, box := range []*resolver.CacheBox{ls.BuildLibsBox, ls.Ai2ProvidedDepsBox, ls.ExtensionDepsBox} {
		if box == nil {
			continue
		}
		if art, err := box.Get(coord); err == nil && art != nil {
			ls.adjustArtifactPaths(art)
			if cJar, err := art.ClassesJar(); err == nil && cJar != "" {
				jars = append(jars, cJar)
				return jars, nil
			}
		}
	}

	return nil, fmt.Errorf("unable to locate Kotlin runtime libraries")
}

func (ls *LibService) KotlincJars(ktVersion string) ([]string, error) {
	if libDir, err := ls.getKotlinLibDir(ktVersion); err == nil && kotlinLibDirHasCompiler(libDir) {
		var jars []string
		entries, err := os.ReadDir(libDir)
		if err == nil {
			for _, entry := range entries {
				if !entry.IsDir() && HasExtFold(entry.Name(), ".jar") {
					jars = append(jars, filepath.Join(libDir, entry.Name()))
				}
			}
		}
		if len(jars) > 0 {
			return jars, nil
		}
	}

	coord := KotlinGroupId + ":kotlin-compiler-embeddable:" + ktVersion
	art, err := ls.findArtifact(ls.BuildLibsBox, coord)
	if err != nil {
		return nil, err
	}
	all, _ := ls.BuildLibArtifacts()
	idx := ls.buildClasspathIndex(all)
	return art.ClasspathJars(idx)
}

func (ls *LibService) KaptJars(ktVersion string) ([]string, error) {
	if libDir, err := ls.getKotlinLibDir(ktVersion); err == nil {
		kaptPath := filepath.Join(libDir, "kotlin-annotation-processing.jar")
		if _, err := os.Stat(kaptPath); err == nil {
			return []string{kaptPath}, nil
		}
		// Only the exact embeddable variant is a kapt jar. The
		// old fallback returned the first jar whose name merely
		// contained "annotation" — annotations-13.0.jar sorts
		// first and is not an annotation processor at all.
		embeddablePath := filepath.Join(libDir, "kotlin-annotation-processing-embeddable.jar")
		if _, err := os.Stat(embeddablePath); err == nil {
			return []string{embeddablePath}, nil
		}
	}

	coord := KotlinGroupId + ":kotlin-annotation-processing-embeddable:" + ktVersion
	art, err := ls.findArtifact(ls.BuildLibsBox, coord)
	if err != nil {
		return nil, err
	}
	all, _ := ls.BuildLibArtifacts()
	idx := ls.buildClasspathIndex(all)
	return art.ClasspathJars(idx)
}

// XtendCompilerJars returns the jars the Xtend batch compiler runs
// on: org.eclipse.xtend.core plus its whole transitive tree
// (Xtext, EMF, Guice, ECJ — 42 artifacts), resolved through the
// build-libs box that `aixfy sync` fills when a project sets
// `xtend: true`. Like KotlincJars above, the artifact's own
// ClasspathJars call walks the resolved tree; the compiler jars
// never land on the extension's compile classpath or in the .aix
// — only the two small runtime libraries do (see
// XtendRuntimeLibCoords), which resolve as ordinary project
// dependencies instead.
func (ls *LibService) XtendCompilerJars() ([]string, error) {
	art, err := ls.findArtifact(ls.BuildLibsBox, XtendCoreCoord)
	if err != nil {
		return nil, err
	}
	all, _ := ls.BuildLibArtifacts()
	idx := ls.buildClasspathIndex(all)
	return art.ClasspathJars(idx)
}

// XtendRuntimeLibCoords are the two libraries generated Xtend code
// may reference (string templates, list literals, extension
// methods, …): they resolve as ordinary compile-scope project
// dependencies when `xtend: true`, so they land on the compile
// classpath and merge into AndroidRuntime.jar like any other
// dependency. MIT's runtime does not provide them, so unlike the
// Kotlin stdlib they cannot stay provided-scope.
func XtendRuntimeLibCoords() []string {
	return []string{XtendLibCoord, XbaseLibCoord}
}

// XtendRuntimeJars returns the two runtime libraries generated
// Xtend code may need (see XtendRuntimeLibCoords) as plain paths,
// for callers with no project to resolve through — the Xtend
// daemon's warmup compile (`xtend-daemon start`). They ship
// bundled in compilers/xtend-runtime/ (Maven layout, since the
// 2026-12-11 bundle round), so that tree is tried first; the
// sync box is the fallback for installs without it.
func (ls *LibService) XtendRuntimeJars() ([]string, error) {
	bundled := map[string][]string{
		XtendLibCoord: {"compilers", "xtend-runtime", "org", "eclipse", "xtend", "org.eclipse.xtend.lib", "2.38.0", "org.eclipse.xtend.lib-2.38.0.jar"},
		XbaseLibCoord: {"compilers", "xtend-runtime", "org", "eclipse", "xtext", "org.eclipse.xtext.xbase.lib", "2.38.0", "org.eclipse.xtext.xbase.lib-2.38.0.jar"},
	}
	var jars []string
	for _, coord := range XtendRuntimeLibCoords() {
		if path, err := ls.fs.ResolveFilePath(bundled[coord]...); err == nil {
			jars = append(jars, path)
			continue
		}
		art, err := ls.findArtifact(ls.BuildLibsBox, coord)
		if err != nil {
			return nil, fmt.Errorf("Xtend runtime library %s not found (no bundled compilers/xtend-runtime jar, and %v)", coord, err)
		}
		jars = append(jars, art.ArtifactFile)
	}
	return jars, nil
}

func (ls *LibService) buildClasspathIndex(all []resolver.Artifact) map[string]*resolver.Artifact {
	idx := make(map[string]*resolver.Artifact)
	for i := range all {
		idx[all[i].Coordinate] = &all[i]
	}
	if ls.Ai2ProvidedDepsBox != nil {
		for _, key := range ls.Ai2ProvidedDepsBox.Keys() {
			if art, err := ls.Ai2ProvidedDepsBox.Get(key); err == nil && art != nil {
				ls.adjustArtifactPaths(art)
				idx[art.Coordinate] = art
			}
		}
	}
	return idx
}

// toolDirNewName maps an old-layout tool-dir segment to its new
// name (layout redesign 2026-11-23). Names that did not change
// (tools, dependencies, cache, libs) are absent: they map to
// themselves.
var toolDirNewName = map[string]string{
	"android":         "platform",
	"appinventor":     "runtime",
	"kotlin-compiler": "compilers/kotlin-compiler",
	"xtend-compiler":  "compilers/xtend-compiler",
	"proguard":        "optimizers/proguard",
}

// TranslateToolPath is the exported form of translateToolPath, for
// callers outside services (e.g. the upgrade's cache-box rewrite)
// that must translate an old-layout tool-tree-relative path with
// exactly the same rules the runtime healing uses.
func TranslateToolPath(remainder string) string {
	return translateToolPath(remainder)
}

// translateToolPath maps the first segment of a tool-tree-relative
// path (slash-separated) from its old-layout name to its new one,
// and moves d8.jar/r8.jar from tools/ to optimizers/r8/. Names
// that did not change pass through untouched.
func translateToolPath(remainder string) string {
	slash := filepath.ToSlash(remainder)
	seg, rest, _ := strings.Cut(slash, "/")
	if seg == "tools" && (rest == "d8.jar" || rest == "r8.jar") {
		return filepath.Join("optimizers", "r8", rest)
	}
	if newSeg, ok := toolDirNewName[seg]; ok {
		if rest == "" {
			return filepath.FromSlash(newSeg)
		}
		return filepath.FromSlash(newSeg + "/" + rest)
	}
	return filepath.FromSlash(slash)
}

// oldToolDirs are the tool-tree dir names of the pre-Phase-2 layout,
// as they appear under the old "lib/" wrapper. They are the only
// segments a cross-root stale path may be healed through: a Maven
// path's tool-like segments (com/google/android/...) never follow a
// literal "lib" segment, so Maven-cache paths can never match (J12).
var oldToolDirs = map[string]bool{
	"android":         true,
	"appinventor":     true,
	"kotlin-compiler": true,
	"xtend-compiler":  true,
	"proguard":        true,
	"tools":           true,
	"dependencies":    true,
	"cache":           true,
}

// newToolDirs are the current layout's top-level tool dirs. A
// stale box written by an install in another directory carries
// them without the old "lib/" wrapper (for example
// /tmp/other-install/compilers/kotlin-runtime/.../annotations.jar),
// so healing must recognise them too.
var newToolDirs = map[string]bool{
	"platform":     true,
	"runtime":      true,
	"compilers":    true,
	"optimizers":   true,
	"tools":        true,
	"dependencies": true,
	"cache":        true,
}

// healCrossRootPath tries to interpret path as a tool-tree path
// written under a DIFFERENT install root than libRoot (a stale
// CacheBox index: the repo tree's box read from a temp-dir binary,
// or a per-user cache written by an old install before a reinstall
// to a new directory). It scans the path's segments for a
// "lib/<tool dir>/" pair (old layout) or a bare new-layout tool
// dir, takes the remainder starting at the tool dir, translates
// it with translateToolPath, and joins it under the CURRENT
// libRoot. The first candidate that exists on disk wins; ""
// means no healing applies. Callers must only use the result when
// the stored path itself is missing. A bare tool dir needs at
// least two segments after it, so a random project folder named
// "runtime" with one file in it can never be reinterpreted.
func healCrossRootPath(libRoot, path string) string {
	segs := strings.Split(filepath.ToSlash(path), "/")
	for i := 0; i+1 < len(segs); i++ {
		start := -1
		switch {
		case segs[i] == "lib" && oldToolDirs[segs[i+1]]:
			start = i + 1
		case newToolDirs[segs[i]] && i+2 < len(segs):
			start = i
		default:
			continue
		}
		remainder := strings.Join(segs[start:], "/")
		candidate := filepath.Join(libRoot, translateToolPath(remainder))
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

// AdjustArtifactPaths rebases an artifact's stored file paths onto
// the current install layout (the old lib/ wrapper, a moved install
// root, a renamed tool dir). It is the exported form of
// adjustArtifactPaths for callers that read a box directly instead
// of going through ProvidedDependencies / ExtensionDependencies /
// BuildLibArtifacts — `deps clean` collects its keep set from the
// raw boxes, so without this a box entry recorded under the old
// layout (lib/dependencies/...) names a file that matches nothing
// on disk and the real jar looks unreferenced (M-1). The argument
// is the copy CacheBox.Get returns, so healing it never writes
// back into the box.
func (ls *LibService) AdjustArtifactPaths(art *resolver.Artifact) {
	ls.adjustArtifactPaths(art)
}

func (ls *LibService) adjustArtifactPaths(art *resolver.Artifact) {
	if art == nil {
		return
	}

	// Check if local lib exists
	if _, ok := ls.fs.ResolveLibPath(); !ok {
		return // not in local lib mode
	}

	// We resolve where the local lib root is
	libRoot, _ := ls.fs.ResolveLibPath()

	adjustPath := func(path string) string {
		if path == "" {
			return ""
		}

		// Only translate a path that actually lives under the
		// tool tree: the tool-tree segment must be the FIRST
		// segment of the path relative to the lib root (after
		// an optional old "lib/" wrapper), and it is translated
		// by translateToolPath only. The old code scanned the
		// whole string for a tool-tree segment anywhere and
		// rewrote from there — so a Maven-cache path such as
		// .../maven2/com/google/android/material/material/1.9.0/
		// material-1.9.0.aar matched "/android/" inside the
		// Maven group path com/google/android/material and was
		// rewritten to <libRoot>/platform/material/...,
		// which does not exist (J12 AarRes, Phase 4). Any
		// cached artifact path containing a bare "android"
		// segment (every com.google.android.* group) was
		// mangled the same way. Paths outside the tool tree
		// are healed only through healCrossRootPath below: a
		// missing stored path that carries a literal
		// "lib/<tool dir>/" tail is reinterpreted under the
		// current libRoot, and only when the candidate exists.
		// Anything else outside the tree — Maven caches, user
		// home dirs, other machines' roots — is left untouched:
		// a missing file there is a real miss, and the sync
		// check re-resolves it instead of silently pointing at
		// a nonexistent platform/ path.
		rel, err := filepath.Rel(libRoot, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			// Cross-root stale path: the stored path lives under
			// a different install root than the current one.
			// A stored path that still exists on disk is valid
			// as-is (a Maven-cache hit, or another live root);
			// a missing one may be an old-layout tool-tree path
			// from the other root — reinterpret its tool-tree
			// tail under the current libRoot. Only a literal
			// "lib/<tool dir>/" pair counts, and the candidate
			// is used only when it exists, so a Maven path can
			// never be rewritten (J12) and a miss still names
			// the real file instead of a rewritten one.
			if !filepath.IsAbs(path) {
				return path
			}
			if _, err := os.Stat(path); err == nil {
				return path
			}
			if healed := healCrossRootPath(libRoot, path); healed != "" {
				return healed
			}
			return path
		}
		// The old layout kept the tree under lib/: strip that
		// wrapper so the first segment is the tool dir itself.
		if first, rest, _ := strings.Cut(filepath.ToSlash(rel), "/"); first == "lib" {
			rel = rest
		}
		translated := filepath.Join(libRoot, translateToolPath(rel))
		if filepath.Clean(translated) == filepath.Clean(path) {
			return path
		}
		// A stored path that already resolves on disk is valid
		// as-is — an unmigrated old-layout install keeps its
		// files under the old names, and translating them would
		// break what works. Only move a path when the stored
		// one is missing AND the translated one exists; anything
		// else stays verbatim so the failure names the real
		// file instead of a rewritten one.
		if _, err := os.Stat(path); err == nil {
			return path
		}
		if _, err := os.Stat(translated); err == nil {
			return translated
		}
		return path
	}

	art.ArtifactFile = adjustPath(art.ArtifactFile)
	art.SourcesJar = adjustPath(art.SourcesJar)
}
