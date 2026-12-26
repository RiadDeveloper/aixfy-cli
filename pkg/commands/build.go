package commands

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"aixfy/pkg/analyzer"
	pkgblocks "aixfy/pkg/blocks"
	"aixfy/pkg/buildstate"
	"aixfy/pkg/config"
	"aixfy/pkg/diagnostics"
	"aixfy/pkg/docs"
	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/sourcewalk"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

type BuildCommand struct {
	fs        *services.FileService
	lgr       *services.Logger
	lib       *services.LibService
	outputAix string
	// shrinkMapping is the mapping file this build's shrinker
	// wrote (under .AIXFY/build/files/mapping.txt), set by
	// execR8/execProGuard after a successful shrink. Empty when
	// this build did not shrink. assemble() publishes it next to
	// the .aix (see publishShrinkMapping) — or removes a stale
	// one when the build did not shrink.
	shrinkMapping string
	// serviceProviders collects META-INF/services entries during
	// the merge (see shrink_safety.go): service file name ->
	// provider classes, merged across jars.
	serviceProviders map[string][]string
	serviceSeen      map[string]bool
	// shrinkPreClasses / shrinkRules / shrinkServices are the
	// pre-shrink state execR8/execProGuard capture for the
	// post-shrink verification and services restore.
	shrinkPreClasses map[string]bool
	shrinkRules      []string
	shrinkServices   map[string][]byte
	stopwatch        time.Time
	// profileSteps records every timed build step in order (see
	// profile): the final banner renders the slow ones as a
	// compact "where the time went" line, so the author sees
	// at a glance what a build actually cost.
	profileSteps []profileStep
	// kotlinDaemonServed / xtendDaemonServed record that the
	// daemon served that language compile, so the outer
	// profile step (the one the breakdown shows) carries the
	// "(daemon)" label instead of a second inner step
	// double-counting the same seconds.
	kotlinDaemonServed bool
	xtendDaemonServed  bool
	// r8TrimmedLibraryJars is execR8's trimmed --classpath
	// list for this build (nil until R8 runs): execD8 reuses
	// it as its --lib subset instead of handing D8 the full
	// runtime closure to index again.
	r8TrimmedLibraryJars []string
	keepKotlin           bool
	// kotlinRefMemo caches mergedJarsRefKotlin results per build
	// (S14): the same jar list is scanned three times per build
	// (the keepKotlin flip, the stdlib fallback, the stdlib
	// gate), and a scan that finds nothing walks every class of
	// every jar — an Xtend-shaped build paid three full scans of
	// 2,728 classes. The jars do not change during a build, so
	// one scan per list per build is enough.
	kotlinRefMemo map[string]kotlinRefResult
	// extDepsMemo caches LibService.ExtensionDependencies per
	// build (S15): the sync check, the merge, the desugar
	// classpath, the library jars and the ProGuard rules each
	// re-resolved the same closure from the boxes (a box walk
	// plus a reachability recompute, ~106 artifacts on AdMob),
	// and the boxes do not change between those calls — EXCEPT
	// across the build's own auto-sync: the sync check fills
	// this memo BEFORE the sync runs, so Run clears it (with
	// the classpath/library caches) once a sync completes, or
	// the merge/desugar steps would resolve the pre-sync
	// closure and a first build would silently miss the deps
	// the sync just fetched. The on-demand stdlib fetch clears
	// it the same way. Keyed by the three
	// include flags; the config is fixed for one Run. Callers
	// get a fresh shallow copy, so a caller appending to its
	// list can never corrupt the memoized one. An error is
	// cached too, like the classpath cache above.
	extDepsMemo map[extDepsKey]extDepsResult
	// providedMemo / mitProvidedMemo memoize
	// ProvidedDependencies / MitProvidedDependencies per
	// build, same lifetime and invalidation as extDepsMemo:
	// the desugar classpath, library jars, MIT library jars
	// and provided resource defs each re-resolved them.
	providedMemo    *extDepsResult
	mitProvidedMemo *extDepsResult
	// libraryTrioMemo memoizes the dedupe -> android.jar
	// filter -> overlap-trim trio over the provided library
	// jars, keyed by the input list + android.jar: R8,
	// ProGuard and D8 each ran the whole trio (and rewrote
	// the trimmed jars) on the identical list. Cleared with
	// the other dep-resolution caches.
	libraryTrioMemo map[string]libraryTrioResult
	// reflectMemo memoizes jarHasKotlinReflect per jar identity
	// (path+size+mtime) for this build: gather rules, snapshot
	// and strip each asked, re-opening the merged jar's central
	// directory every time (2026-12-17).
	reflectMemo map[string]bool
	blocks      bool
	// docs forces documentation + block images for this build
	// (the --docs flag), whatever gen_docs says. Plain builds
	// stay minimal: docs/blocks are extra outputs, generated
	// only when asked (flag or gen_docs: true).
	docs bool
	// docsSet says --docs was passed explicitly (either value):
	// --docs=false must override gen_docs: true for one build,
	// which a plain bool cannot express.
	docsSet bool
	// versionedAix forces versioned output filenames for this build
	// (see assemble). Set from the --versioned-aix flag.
	versionedAix bool
	// versionedSet is docsSet's twin for --versioned-aix=false
	// overriding versioned_aix: true.
	versionedSet bool
	// againstAix is the explicit previous .aix for the version-bump
	// guard (see version_guard.go): compare the new build's blocks
	// against this file instead of the last built .aix. Set from
	// the --against flag; empty means the guard finds the previous
	// .aix itself.
	againstAix string
	// forceRebuild ignores the incremental-build cache (see Run). Set
	// from the --force flag.
	forceRebuild bool
	// noDaemon disables the warm Kotlin compiler daemon for this
	// build (see --no-daemon / AIXFY_NO_DAEMON in
	// kotlin_daemon.go). A daemon-less build always compiles
	// Kotlin in a fresh JVM, exactly like before the daemon.
	// Set from the --no-daemon flag.
	noDaemon bool
	// daemonStarts dedups background daemon starts (prefetch
	// spawns + cold-fallback starters) to one per tool per build;
	// daemonStartsMu guards it because the starters run on
	// goroutines. Reset at the top of Run. See
	// daemon_prefetch.go.
	// ideJob is the overlapped IDE refresh the auto-sync
	// deferred (see ide_overlap.go), started right after the
	// sync and joined before packaging; ideReplayed guards
	// the one-time replay of its captured log lines. Reset at
	// the top of Run.
	ideJob         *ideRefreshJob
	ideReplayed    bool
	daemonStartsMu sync.Mutex
	daemonStarts   map[string]bool
	// daemonRetireStarts dedups retirement-replacement starts
	// separately (claimDaemonRetirementStart). Reset with
	// daemonStarts at the top of Run.
	daemonRetireStarts map[string]bool
	// daemonStartsWG tracks in-flight background starts (tests
	// wait on it; a build never does — waiting would defeat
	// the background start).
	daemonStartsWG sync.WaitGroup
	// stripStoreWG tracks deferred strip-cache stores (see
	// deferStripStore in strip_entry_cache.go): the store runs
	// overlapped with the shrink/dex/package pipeline and Run
	// joins it before returning, so it never outlives the build
	// into a later one.
	stripStoreWG sync.WaitGroup
	// daemonWarmerSpawner spawns detached post-build warmers
	// (nil means the real spawn; tests inject a fake). The
	// serial in-process background start queue is
	// process-wide (daemon_prefetch.go) — per-command queues
	// leaked a worker goroutine per build.
	daemonWarmerSpawner func(tool string) error
	// syncOnlyDev / syncOnlyProject scope the build's own auto-sync
	// (see Run): set only by `aixfy sync build`, which passes its
	// --dev-deps/--project-deps through so the build step does not
	// re-sync the side the sync step just scoped out. A plain
	// `aixfy build` leaves both false (sync whatever is needed).
	syncOnlyDev     bool
	syncOnlyProject bool
	// lockHeld says the build lock is already held by the caller
	// (B3-L6): `aixfy sync build` takes the lock once for the
	// whole sync+build sequence, so the build step must not take
	// it again — the lock file is not re-entrant, and a second
	// acquire would fail as if another build were running. It is
	// the same shape as SyncOptions.LockHeld for the sync step.
	// A plain `aixfy build` leaves it false and takes the lock
	// itself.
	lockHeld bool
	// shippedAars holds the .aar files that ship whole inside the .aix
	// (under <package>/aars/), because they carry resources. Set during
	// the merge; staged by assemble(). See aar.go.
	shippedAars []string
	// shippedAarArts holds the resolver artifacts behind shippedAars,
	// in the same order — the merge loop records them so repackaging
	// can match repackage_aars entries by coordinate.
	shippedAarArts []resolver.Artifact
	// sharedJarArts holds the shared plain-JAR dependencies (config
	// `shared_deps:`): they ship whole under <package>/files/
	// instead of merging into AndroidRuntime.jar. Set during the
	// merge; staged by assemble(). See shared_deps.go.
	sharedJarArts []resolver.Artifact
	// refOnlyJars holds the classes jars of the dependencies that
	// ship whole and never merge — shared dependencies and
	// resource AARs shipped as-is (A3-M1). Set during the merge,
	// from the same list the Kotlin stdlib gate reads. The
	// kotlin-reflect hatch reads it too (A4-L2): the strip tool
	// scans these jars as well as the merged jar, and
	// gatherProguardRules keeps the metadata when any of them
	// carries reflect.
	refOnlyJars []string
	// sharedJarNames holds the staged file names of sharedJarArts,
	// for the "libraries" field of component_build_infos.json.
	sharedJarNames []string
	// sharedAarPaths is the set of shipped-AAR paths that are shared
	// dependencies: those ship whole even with optimize_aars, because
	// their classes live only inside the AAR (see stageShippedAars).
	sharedAarPaths map[string]bool
	// shippedDepKeys maps a library's conflict key
	// (group:artifact[:packaging][:classifier]) to the coordinate
	// already shipping whole — two versions of one library must
	// never ship in the same .aix (see recordShippedDepKey).
	shippedDepKeys map[string]string
	// repackedAarPaths is the set of shipped-AAR paths that were
	// repackaged (see repackageAars): those ship whole even with
	// optimize_aars, because their relocated classes live only inside
	// the AAR. Membership here — not a ".repacked." substring test —
	// decides that.
	repackedAarPaths map[string]bool
	// minSdkOverride is the explicit --minSdk value (0 = flag
	// absent). The processor reads min_sdk from aixfy.yml
	// itself, so the override travels to it as
	// AIXFY_MIN_SDK_OVERRIDE — without that the descriptor kept
	// the yml value while the rest of the build used the flag.
	minSdkOverride int
	// zipOptimize is the -o/--optimize flag for this build:
	// hardest zip compression everywhere, plus stripping the
	// entries nothing at runtime reads (Kotlin builtins/module
	// metadata without kotlin-reflect, JPMS module-info).
	zipOptimize bool
	// debugBuild keeps intermediate files (sources.jar, desugar
	// output) and compiles Java with -g debug info. Set from --debug.
	debugBuild bool
	// validatedXmls holds the `xmls:` entries validated up front in
	// Run (see ValidateXmls): copyXmls stages exactly these files,
	// and the annotation processor embeds the same contents in
	// component_build_infos.json.
	validatedXmls []XmlFile
	// validatedRes holds the `res/` files validated up front in Run
	// (see ValidateResDir): copyResFiles stages exactly these files,
	// and their XML entries are merged into
	// component_build_infos.json by mergeResXmls (the processor
	// never sees res/ — it reads yaml.xmls only — so Go does the
	// embedding, in the same "dir/name:content" shape).
	validatedRes []ResFile
	// validatedAppAssets holds the `app_assets:` entries validated
	// up front in Run (see ValidateAppAssets): copyAppAssets stages
	// exactly these files, and their names are merged into the
	// "assets" arrays by mergeAppAssets.
	validatedAppAssets []AppAsset
	// validatedNative holds the `native.jni_libs` entries validated
	// up front in Run (see ValidateNativeLibs): copyNativeLibs
	// stages exactly these files, and validateNativeBuildInfos
	// cross-checks them against the annotation processor's
	// "native" arrays after compilation.
	validatedNative []NativeLib
	// diag collects parsed compiler errors so a failed build can show a
	// clean summary instead of only the raw log. Created in compile().
	diag *diagnostics.Collector
	// compileLogCapture, when non-nil, collects the raw
	// subprocess lines logLine receives during compile(), so
	// the compile-output cache can store them with the bundle
	// and replay them on a hit (warnings included, folded the
	// same way). Set only around a cache-miss compile; see
	// compile_cache.go.
	compileLogCapture *[]string
	// stripToolRunner overrides the strip tool invocation for
	// the per-entry strip cache's subset runs (tests inject a
	// fake transform; nil means runStripToolWithLog).
	stripToolRunner func(jarPath string, logFn func(string), extraArgs ...string) error
	// relocation is what relocateArtJar recorded about this build's
	// relocation (original -> relocated class names, plus every
	// class in the merged jar before relocation). gatherProguardRules
	// rewrites the shrinker rules through it, so a local keep naming
	// an original class still matches after the class moved — see
	// proguard_rewrite.go. Nil when there is no `relocate:`.
	relocation *relocationInfo
	// warnedMessages is the set of warning texts this build has
	// already logged (see warnOnce): the stdlib collapse is
	// recomputed at several steps — the auto-sync, the compile
	// classpath, the shrinker and D8 — so the same warning would
	// otherwise print several times with identical text.
	warnedMessages map[string]bool
	// jarClassCache is the per-build jar class-listing cache (see
	// jarClasses): the dedup trio lists every classpath jar three
	// times per D8/shrinker step, and the listing alone dominates
	// the scan once hashing goes lazy. S7: the cache is loaded
	// from disk at the top of Run and saved back when it changed
	// (see jarscan_cache.go), so a build re-lists only jars that
	// are new or changed since the last build.
	jarClassCache map[string]jarClassScan
	// jarScanCacheLoaded marks the persistent cache as loaded
	// (lazily, on first jarScan): a fingerprint-skip build
	// never scans a jar, so it must not pay the cache file's
	// JSON parse plus a stat per entry up front.
	jarScanCacheLoaded bool
	// jarScanCacheDirty is set when jarScan stores a fresh
	// listing: Run saves the persistent cache only then, so a
	// repeat build with no new jars pays no save at all.
	jarScanCacheDirty bool
	// buildDirAbs caches filepath.Abs(BuildDir) for jarScan's
	// fresh-entry check, which runs per duplicate class in the
	// dedup trio: recomputing two Abs calls there cost more
	// than the lookup it guarded.
	buildDirAbs string
	// javaMajorVersion caches the `java -version` probe (see
	// getJavaMajorVersionE): the probe spawns a whole JVM, and a
	// Kotlin build asks for the major twice (kotlinc, desugarer)
	// — on the phone each probe is a cold JVM start through the
	// jvm-runner. The JDK cannot change mid-build, so one probe
	// per build is enough; a failed probe is never cached.
	javaMajorVersion   int
	javaMajorVersionOK bool
	// fpMemo is this build's fingerprint memo (see Run): the
	// `java -version` probe and remote license fetch run once
	// per build across both ComputeFingerprint calls. S10:
	// getJavaMajorVersionE shares the memo's probe instead of
	// spawning a second JVM for the same version string. Nil
	// outside Run (tests, other commands) — the getter falls
	// back to its direct probe then.
	fpMemo *buildstate.FingerprintMemo
	// mergedJarSHA is the SHA-256 of the pre-shrink merged jar,
	// computed by the R8 classpath trim's cache key (T7) and
	// reused by the R8 output cache key so the multi-MB jar is
	// hashed once per shrink, not twice. mergedJarSHAPath names
	// the file it was computed for; a different path re-hashes.
	mergedJarSHA     string
	mergedJarSHAPath string
	// compileClasspathCache memoizes the compile classpath for
	// one Run (see buildCompileClasspath): the pre-compile
	// checks and compile() each resolved it from the boxes
	// (~0.5s on AdMob), and nothing mutates the boxes between
	// the two calls — the sync already ran, and the on-demand
	// stdlib fetch clears the cache before recomputing. An
	// error is cached too: the inputs are identical, so a
	// recompute would fail the same way. Cleared at the top
	// of Run, so a reused BuildCommand never serves a stale
	// classpath to a second build.
	compileClasspathCache []string
	// compileCacheKeyMemo is the compile-cache key computed
	// early by compileCacheHitPredicted (pre-compile checks),
	// reused by compile() when the classpath is unchanged.
	compileCacheKeyMemo          string
	compileCacheKeyMemoClasspath []string
	compileClasspathCacheErr     error
	compileClasspathCacheOK      bool
	// libraryJarsCache memoizes providedLibraryJars for one Run
	// (see providedLibraryJars): R8, D8 and ProGuard each
	// re-resolved the provided + extension closures and
	// re-expanded the library jars, although all three calls
	// run after compile with identical inputs. Same
	// one-Run lifetime as the classpath cache above.
	libraryJarsCache    []string
	libraryJarsCacheErr error
	libraryJarsCacheOK  bool
	// heldLogLine holds one subprocess output line that may be the
	// header of a multi-line R8 diagnostic (see logLine): it is
	// printed unless the next line turns out to be known R8 noise,
	// in which case header and body are folded into one summary
	// line after the shrinker step.
	heldLogLine    string
	heldLogLineSet bool
	// swallowR8Rule is set while logLine is inside a multi-line
	// "Proguard configuration rule does not match anything" dump
	// from R8; the dump ends at the line holding the closing "}`".
	swallowR8Rule bool
	// swallowMalformedInner counts the detail lines left to swallow
	// after an R8 "Malformed inner-class attribute:" line (three:
	// outerTypeInternal, innerTypeInternal, innerName).
	swallowMalformedInner int
	// r8UnmatchedRules / r8MalformedInner count the R8 diagnostics
	// logLine folded away, for the summary printed after the
	// shrinker step.
	r8UnmatchedRules int
	r8MalformedInner int
	// pgKotlinModules / pgKotlinClasses / pgKotlinMetadataErrors
	// count the ProGuard Kotlin-metadata diagnostics logLine folded
	// away, for the summary printed after the shrinker step:
	// ProGuard 7.10.0's metadata reader predates Kotlin 2.4, so
	// every Kotlin build floods it with "Kotlin module errors"
	// and "there were N errors during Kotlin metadata
	// verification" — while the build already handles it (the
	// metadata is stripped before shrinking, the .kotlin_module
	// files are snapshotted and restored after, A5-L1).
	// pgKotlinMetadataErrorsSeen records whether the "there were
	// N errors" total line arrived at all: without it the summary
	// must not print "(0 errors)" for counted modules/classes.
	pgKotlinModules            int
	pgKotlinClasses            int
	pgKotlinMetadataErrors     int
	pgKotlinMetadataErrorsSeen bool
	// pgDuplicateClasses counts the ProGuard "duplicate
	// definition of program/library class" notes logLine folded
	// away, for the same summary. pgDuplicateSummarySeen records
	// whether the "there were N duplicate class definitions"
	// summary arrived: once it has, the count is the summary's N
	// (which already covers the per-class notes) and later
	// per-class notes must not raise it above N.
	pgDuplicateClasses     int
	pgDuplicateSummarySeen bool
	// inShrinker is true while a shrinker subprocess (R8 or
	// ProGuard) runs: logLine's ProGuard fold only applies to
	// that subprocess's output. The fold shapes are
	// ProGuard-specific in practice, but logLine also drains
	// kotlinc, javac, AixfyC and the desugarer — an unscoped
	// fold would hide a real error from any of them if one ever
	// emitted the same shape.
	inShrinker bool
	// expectPgDuplicateURL is set after a ProGuard "there were N
	// duplicate class definitions" note: the troubleshooting URL
	// on the next line belongs to that note (whose head the
	// logger demotes to debug), so it is swallowed with it
	// instead of printing as a stray link. The flag is consumed
	// by exactly one line, so a real warning's URL is never
	// eaten by a stale flag.
	expectPgDuplicateURL bool
	// swallowJavacWarningCount is set after logLine replaces the
	// javac "bootstrap class path not set" warning with a plain
	// note: the next line is javac's "N warning(s)" count for that
	// warning and is swallowed with it.
	swallowJavacWarningCount bool
	// xtendMissingResource records whether logLine already explained
	// the Xtend validator's MissingResourceException noise (see
	// logLine): the note prints once per build.
	xtendMissingResource bool
	// swallowXtendTrace counts the stack-frame lines left to swallow
	// after an Xtend MissingResourceException line (see logLine).
	swallowXtendTrace int
}

// profileStep is one timed build step (see profile).
type profileStep struct {
	name string
	took time.Duration
	// nested marks a step measured inside another profiled
	// step (the R8 trim's owners/program-scan/fixpoint inside
	// "r8 classpath trim"): debug detail only, never in the
	// breakdown, or the same seconds count twice.
	nested bool
}

// profile logs how long a build step took, at debug level only:
// visible with -v, silent in a normal build. The build's untimed
// gaps (sync check, fingerprint, merge, ...) are where the wall
// clock goes on a small project, and these lines are how that
// time is found. Keep the step names stable: tests and the
// speed round read them back. The step is also recorded in
// order on the command, so the final banner can render the slow
// ones as a compact breakdown.
func (bc *BuildCommand) profile(step string, since time.Time) {
	bc.profileDur(step, time.Since(since))
}

// profileDur is profile with an already-measured duration: the
// docs/blocks overlap job measures itself on its goroutine and
// the main goroutine records the step at join time, so the
// profile state is only ever touched by one goroutine.
func (bc *BuildCommand) profileDur(step string, took time.Duration) {
	bc.profileSteps = append(bc.profileSteps, profileStep{name: step, took: took})
	bc.lgr.Dbg(fmt.Sprintf("profile: %s took %s", step, took.Round(time.Millisecond)))
}

// profileNested is profile for a step inside another
// profiled step: recorded for the debug log, excluded from
// the breakdown so nested seconds never double-count.
func (bc *BuildCommand) profileNested(step string, since time.Time) {
	took := time.Since(since)
	bc.profileSteps = append(bc.profileSteps, profileStep{name: step, took: took, nested: true})
	bc.lgr.Dbg(fmt.Sprintf("profile: %s took %s (nested)", step, took.Round(time.Millisecond)))
}

// profileBreakdown renders the slowest recorded steps as one
// compact line — "r8 12.50s · kotlin 2.90s · dex d8 1.10s" —
// slowest first, for the summary's Slowest line. Steps under
// half a second are left out and the line is capped at four:
// it answers "where did the time go" at a glance, the full
// profile stays in the debug log. An empty string means
// nothing was slow enough to show.
func (bc *BuildCommand) profileBreakdown() string {
	var slow []profileStep
	for _, st := range bc.profileSteps {
		if st.nested || st.took < 500*time.Millisecond {
			continue
		}
		slow = append(slow, st)
	}
	sort.SliceStable(slow, func(i, j int) bool { return slow[i].took > slow[j].took })
	if len(slow) > 4 {
		slow = slow[:4]
	}
	parts := make([]string, 0, len(slow))
	for _, st := range slow {
		parts = append(parts, fmt.Sprintf("%s %.2fs", profileStepLabel(st.name), st.took.Seconds()))
	}
	return strings.Join(parts, " · ")
}

// profileStepLabel tidies a profile step name for the summary:
// the mechanism suffixes ("(daemon)", "(parallel)", a trailing
// "run") are debug-log detail, not something the summary line
// needs to explain.
func profileStepLabel(name string) string {
	name = strings.TrimSuffix(name, " (daemon)")
	name = strings.TrimSuffix(name, " (parallel)")
	name = strings.TrimSuffix(name, " run")
	// The internal step names, in the words the phases use.
	switch name {
	case "javac processor pass":
		return "blocks read"
	case "javac pre-pass":
		return "javac"
	case "dex d8":
		return "dex"
	case "assemble":
		return "package"
	case "fingerprint", "fingerprint (post-build)":
		return "change check"
	case "pre-compile checks", "pre-compile analyze", "pre-compile classpath", "analyzer":
		return "source checks"
	case "docs+blocks":
		return "docs + blocks"
	case "ide refresh":
		return "editor files"
	case "strip kotlin metadata":
		return "kotlin notes trim"
	}
	return name
}

// compileWhy is the Compile phase's reason line, naming the
// language when the project declares one.
func compileWhy(cfg *config.Config) string {
	switch {
	case cfg != nil && cfg.Kotlin.Enabled:
		return "turning your Kotlin code into bytecode"
	case cfg != nil && cfg.Xtend:
		return "turning your Xtend code into bytecode"
	default:
		return "turning your Java code into bytecode"
	}
}

// groupThousands renders a count with thousands separators:
// 1027 reads as 1,027 at a glance in the shrink summary.
func groupThousands(n int) string {
	s := fmt.Sprintf("%d", n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

// displayPath renders a path inside the project relative to
// it — ".AIXFY/build/files/r8-rules.pro" instead of the whole
// absolute path — and leaves outside paths as they are.
func displayPath(cwd, path string) string {
	if rel, err := filepath.Rel(cwd, path); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}

// warnOnce logs a warning at most once per build, keyed by its exact
// text (A3-L4). The Kotlin stdlib collapse (F6) is recomputed by
// buildCompileClasspath and again by providedLibraryJars in the
// shrinker and D8 steps — and by the auto-sync before that (the
// editor-lists collapse and refreshIDEFiles, which share this set
// through the sync's DepsCommand) — so one build with a stdlib skew
// warned several times with the same versions; identical text is the
// same fact, so later copies are dropped. It is used for the
// compile-classpath warnings (collapse, compiler-version skew,
// runtime resolution) and the provided-library collapse warning —
// all per-build facts with stable text.
func (bc *BuildCommand) warnOnce(msg string) {
	if bc.warnedMessages == nil {
		bc.warnedMessages = make(map[string]bool)
	}
	if bc.warnedMessages[msg] {
		return
	}
	bc.warnedMessages[msg] = true
	bc.lgr.Warn(msg)
}

// logLine forwards one subprocess output line to the logger and, when a
// build is running, feeds it to the diagnostics collector. Known
// noisy tool output is folded, not dumped raw:
//
//   - javac's "[options] bootstrap class path not set in conjunction
//     with -source 8" (plus its "N warning(s)" count line) becomes
//     one plain-language note: the build compiles against the
//     Android SDK instead; safe to ignore.
//   - R8's "Proguard configuration rule does not match anything"
//     dumps — one per keep rule the extension does not use, each
//     several lines with the full rule text — are counted and
//     replaced by one summary line after the shrinker step.
//   - R8's "Malformed inner-class attribute" dumps about the
//     bundled runtime jars (kawa) are counted the same way.
//   - ProGuard's Kotlin-metadata verification flood — "Kotlin
//     module errors" per stdlib module, "Kotlin metadata errors"
//     per MIT annotation class, and "there were N errors during
//     Kotlin metadata verification" — is counted the same way:
//     ProGuard 7.10.0's metadata reader predates Kotlin 2.4, so
//     these read like a failed build while the build already
//     handles them (metadata stripped pre-shrink, modules
//     restored after). Its duplicate-class notes and the
//     troubleshooting URL after their summary are folded the same
//     way; the URL would otherwise print as a stray link, since
//     the logger demotes the "Note:" head to debug.
//   - The StripDebug tool's "Stripped SourceFile/LineNumberTable
//     attributes: ..." line is dropped; the shrink summary after
//     the shrinker step says what was shrunk.
//   - Build chatter that only repeats what the build already
//     says — AixfyC's duplicate "Picked N source file(s)", the
//     desugarer's input/output paths, the StripDebug metadata byte
//     counts — is demoted to debug level (see
//     isFoldedBuildChatter); the R8 note lines in the shrink
//     summary are debug-only too.
//
// R8 diagnostics arrive as a header line ("Info in <file> at line N,
// column 1:" / "Info in <jar>:<class>:") followed by the body, so the
// header is held one line: when the body is known noise the header
// goes with it, and any other body flushes the header first. A held
// header is flushed by logShrinkerSummary after the shrinker step —
// the only steps that emit these headers — and a header is always
// followed by a body, so one is never stranded at the end of a step.
func (bc *BuildCommand) logLine(line string) {
	if bc.compileLogCapture != nil {
		*bc.compileLogCapture = append(*bc.compileLogCapture, line)
	}
	// Inside an unmatched-rule dump: swallow until the line holding
	// the closing "}`" of the rule text (the rule opens with a
	// backtick before "-keep" and closes with a backtick after "}").
	if bc.swallowR8Rule {
		if strings.Contains(line, "}`") {
			bc.swallowR8Rule = false
		}
		return
	}
	// Inside a malformed-inner-class dump: swallow the three detail
	// lines (outerTypeInternal, innerTypeInternal, innerName).
	if bc.swallowMalformedInner > 0 {
		bc.swallowMalformedInner--
		return
	}
	// Backstop for the Xtend validator's MissingResourceException
	// noise. The shipped jar carries the diagnostic text: the
	// plugin.properties key union sits at the jar root AND at the
	// two EMF package paths DelegatingResourceLocator looks up
	// package-relatively (org/eclipse/emf/ecore/plugin/ and
	// org/eclipse/emf/common/; scripts/rebuild-aixfyxtend-jar.sh
	// gates all three copies), and setup re-extracts the bundle
	// whenever its content identity changes, so a current install
	// cannot produce this line. It can still arrive from a stale
	// or hand-swapped jar, so fold it into one plain note (once
	// per build) and swallow the stack frames that follow it —
	// real Xtend errors still fail the build through the
	// validator's own issue reporting, not these lines.
	if strings.Contains(line, "_UI_DiagnosticRoot_diagnostic") {
		if !bc.xtendMissingResource {
			bc.xtendMissingResource = true
			bc.lgr.Info("Xtend note: the Xtend validator could not find its own diagnostic text — harmless; real Xtend errors still fail the build")
		}
		bc.swallowXtendTrace = 20
		return
	}
	if bc.swallowXtendTrace > 0 {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "at ") && strings.Contains(trimmed, "(") {
			bc.swallowXtendTrace--
			return
		}
		bc.swallowXtendTrace = 0
		// Not a stack frame — fall through and print it.
	}
	// A stack frame from the Xtend validator's own trace can arrive
	// before its MissingResourceException line: the Xtend driver
	// runs with separate stdout/stderr drains, so the two streams
	// interleave and logLine cannot rely on seeing the exception
	// first. A frame naming the Eclipse/Xtext/EMF validator
	// packages or the Aixfy Xtend driver is part of that same
	// known-harmless trace, so fold it even without a preceding
	// resource line. Real Xtend errors still fail the build through
	// the validator's own issue reporting, not these lines.
	if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "at ") && strings.Contains(trimmed, "(") && isXtendTraceFrame(trimmed) {
		return
	}
	// After the bootstrap-classpath note: swallow javac's count line
	// for that warning. The flag is consumed by exactly one line, so
	// a later real warning's count line is never eaten by a stale flag.
	if bc.swallowJavacWarningCount {
		bc.swallowJavacWarningCount = false
		if fields := strings.Fields(line); len(fields) == 2 && (fields[1] == "warning" || fields[1] == "warnings") && isAllDigits(fields[0]) {
			return
		}
		// Not the count line after all — fall through and print it.
	}
	// A held R8 header is decided by this line: known noise swallows
	// header and body together, anything else flushes the header first.
	if bc.heldLogLineSet {
		held := bc.heldLogLine
		bc.heldLogLineSet = false
		bc.heldLogLine = ""
		if strings.Contains(line, "Proguard configuration rule does not match anything:") {
			bc.r8UnmatchedRules++
			bc.swallowR8Rule = true
			return
		}
		if strings.Contains(line, "Malformed inner-class attribute:") {
			bc.r8MalformedInner++
			bc.swallowMalformedInner = 3
			return
		}
		if isOptionalTypeMissingLine(line) {
			// D8 desugaring an OkHttp class that optionally
			// references Conscrypt/BouncyCastle/OpenJSSE (never
			// bundled, probed at runtime): the warning is
			// expected on every OkHttp build and says nothing
			// is wrong. Fold header + body like the R8 noise
			// above; -v still has the captured compile log.
			bc.lgr.MarkActivity()
			return
		}
		bc.emitLogLine(held)
	}
	// ProGuard's Kotlin-metadata verification flood: ProGuard
	// 7.10.0's metadata reader predates Kotlin 2.4, so on every
	// Kotlin build it reports "errors" for the stdlib modules
	// (kotlin-stdlib, -jdk7, -jdk8) and for the MIT annotations,
	// then counts them — "there were 121 errors during Kotlin
	// metadata verification" reads like a failed build, while
	// the build succeeds and the output is unaffected: the
	// @Metadata was already stripped before shrinking and the
	// .kotlin_module files are snapshotted and restored after
	// (A5-L1). Fold the whole block into the shrinker summary:
	// the headers are counted, the detail lines (multi-file part
	// mismatches, missing file facades, dangling class
	// references) are swallowed by shape — they are meaningless
	// without their header, and matching by shape (not by a
	// swallow flag) keeps the fold correct when ProGuard's
	// stdout/stderr drains interleave a foreign line mid-block.
	// Scoped to the shrinker phase (inShrinker): logLine also
	// drains kotlinc, javac, AixfyC and the desugarer, and a
	// real error from one of those must never be folded away.
	if bc.inShrinker && strings.Contains(line, "Kotlin module errors encountered in module ") {
		bc.pgKotlinModules++
		return
	}
	if bc.inShrinker && strings.Contains(line, "Kotlin metadata errors encountered in ") {
		bc.pgKotlinClasses++
		return
	}
	if bc.inShrinker {
		if n, ok := parsePgKotlinMetadataErrorCount(line); ok {
			bc.pgKotlinMetadataErrors += n
			bc.pgKotlinMetadataErrorsSeen = true
			return
		}
	}
	trimmed := strings.TrimSpace(line)
	if isOptionalTypeMissingLine(line) {
		bc.lgr.MarkActivity()
		return
	}
	if bc.inShrinker && (strings.HasPrefix(trimmed, "Mismatch between multi-file class parts and references:") ||
		strings.HasPrefix(trimmed, "Kotlin module part '") ||
		strings.HasPrefix(trimmed, "Kotlin annotation has dangling class reference")) {
		return
	}
	// ProGuard's duplicate-class notes: the same class shipped in
	// two jars (program + library, e.g. annotations.jar vs
	// AndroidRuntime.jar) — expected, the shrinker keeps the
	// first copy. The per-class notes and the "there were N
	// duplicate class definitions" summary are counted (the
	// summary's N already covers the per-class notes, so it
	// replaces the running count instead of adding to it), and
	// the troubleshooting URL on the line after the summary is
	// swallowed with it: the
	// logger demotes "Note:" lines to debug, so without the fold
	// the URL printed as a stray link with no context. Scoped to
	// the shrinker phase, like the metadata fold above.
	if bc.inShrinker && (strings.Contains(line, "duplicate definition of program class") ||
		strings.Contains(line, "duplicate definition of library class")) {
		// Once the summary line has set the count, later
		// per-class notes must not raise it above the summary's
		// N — the summary already covers them.
		if !bc.pgDuplicateSummarySeen {
			bc.pgDuplicateClasses++
		}
		return
	}
	if bc.inShrinker {
		if n, ok := parsePgDuplicateClassCount(line); ok {
			// The summary's N already covers the per-class
			// notes, so it replaces the running count instead
			// of max-ing with it.
			bc.pgDuplicateClasses = n
			bc.pgDuplicateSummarySeen = true
			bc.expectPgDuplicateURL = true
			return
		}
	}
	if bc.expectPgDuplicateURL {
		if strings.HasPrefix(trimmed, "(https://www.guardsquare.com/proguard/manual/troubleshooting#") {
			bc.expectPgDuplicateURL = false
			return
		}
		// Not the URL after all — leave the flag set so the URL
		// is still swallowed when it arrives after an interleaved
		// foreign line, and print this line normally. The flag
		// is cleared when the shrinker step ends (see
		// logShrinkerSummary), so it can never eat a URL from a
		// later step.
	}
	// Hold a possible R8 diagnostic header for one line. The header
	// arrives with R8's level prefix ("Info in <file> ...:", no
	// colon after Info), so strip that prefix for the shape check
	// only — the held line keeps its original text, so a flush
	// prints it verbatim.
	if header := stripLogLevelPrefix(line); strings.HasPrefix(header, "in ") && strings.HasSuffix(header, ":") {
		bc.heldLogLine = line
		bc.heldLogLineSet = true
		return
	}
	if strings.Contains(line, "bootstrap class path not set in conjunction with -source 8") {
		bc.lgr.Info("javac note: compiling for Java 8 without a separate bootstrap classpath — the build compiles against the Android SDK instead; safe to ignore")
		bc.swallowJavacWarningCount = true
		return
	}
	if strings.Contains(line, "Stripped SourceFile/LineNumberTable attributes:") {
		return
	}
	// Tool chatter that only repeats what the build already says,
	// with paths and byte counts nobody reads in a normal build:
	// AixfyC's own "Picked N source file(s)" (the build logs its
	// own count just before compiling — see
	// KotlinCompiler.kt:78), the desugarer's input/output paths,
	// and the StripDebug tool's metadata byte counts. Demoted to
	// debug: the task lines already say each step ran, and -v
	// still shows the detail. The line still marks the task
	// active (see MarkActivity): the child is alive and talking,
	// so folding it must not manufacture a "Still working" line
	// next to the child's own heartbeat.
	if isFoldedBuildChatter(line) {
		// Strip the tool's own level prefix ("info  ") so the
		// debug line does not carry two prefixes.
		bc.lgr.Dbg(strings.TrimSpace(stripLogLevelPrefix(line)))
		bc.lgr.MarkActivity()
		return
	}
	bc.emitLogLine(line)
}

// isFoldedBuildChatter reports whether a subprocess line is build
// chatter (see logLine): exact shapes only, so a real message that
// happens to contain one of the phrases still prints.
func isFoldedBuildChatter(line string) bool {
	// AixfyC logs through its own logger ("info  Picked ..."),
	// so strip one level prefix before matching — the same strip
	// logLine uses for the R8 header shape check.
	trimmed := strings.TrimSpace(stripLogLevelPrefix(line))
	if strings.HasPrefix(trimmed, "Starting clean-room desugaring of: ") ||
		strings.HasPrefix(trimmed, "Desugaring completed successfully. Output written to: ") ||
		strings.HasPrefix(trimmed, "Dropped kotlin.Metadata from ") ||
		strings.HasPrefix(trimmed, "kotlin.Metadata kept (kotlin-reflect present): ") {
		return true
	}
	// AixfyC's "Picked N source file(s)" — digits only in the
	// middle, so a real sentence starting with "Picked" survives.
	if strings.HasPrefix(trimmed, "Picked ") && strings.HasSuffix(trimmed, " source file(s)") {
		mid := strings.TrimSuffix(strings.TrimPrefix(trimmed, "Picked "), " source file(s)")
		return isAllDigits(mid)
	}
	return false
}

// emitLogLine is the single funnel logLine prints through: the logger
// plus the diagnostics collector. The collector gets the RAW line:
// AixfyC-relayed kotlinc messages carry their severity in the log
// prefix ("warn  <message> (file:line:col)"), and the collector's
// aixfyMsgRe reads that prefix — stripping it first would lose
// whether the line is a warning or an error.
func (bc *BuildCommand) emitLogLine(line string) {
	bc.lgr.ParseAndLog(line)
	if bc.diag != nil {
		bc.diag.Feed(line)
	}
}

// flushHeldLogLine prints a held R8 diagnostic header (see logLine)
// that never got its body line — a diagnostic header is always
// followed by a body, so this only fires at the end of a tool's
// output.
func (bc *BuildCommand) flushHeldLogLine() {
	if !bc.heldLogLineSet {
		return
	}
	held := bc.heldLogLine
	bc.heldLogLineSet = false
	bc.heldLogLine = ""
	bc.emitLogLine(held)
}

// logShrinkerSummary prints what a shrinker step did, in plain
// words: how many classes and bytes the merged code shrank by. The
// R8 diagnostics logLine folded away (unmatched keep rules,
// malformed inner-class attributes) are debug-only: on a small
// extension they fire on every build and read like warnings, while
// the one-line summary above already says what the shrinker did.
// The ProGuard notes are the same shape: its Kotlin-metadata
// verification "errors" and duplicate-class notes fire on every
// Kotlin build and read like failures, while the build already
// handles them (metadata stripped pre-shrink, modules restored
// after; duplicates keep the first copy).
func (bc *BuildCommand) logShrinkerSummary(name, artJarPath string, beforeClasses int, beforeSize int64) {
	bc.flushHeldLogLine()
	// The shrinker step is over: a troubleshooting URL that never
	// arrived must not be swallowed from a later step.
	bc.expectPgDuplicateURL = false
	afterClasses := -1
	if count, err := jarClassCount(artJarPath); err == nil {
		afterClasses = count
	}
	afterSize := int64(-1)
	if st, err := os.Stat(artJarPath); err == nil {
		afterSize = st.Size()
	}
	if afterClasses >= 0 && afterSize >= 0 {
		bc.lgr.Info(fmt.Sprintf("%s: %s %s (%s) → %s %s (%s)", name, groupThousands(beforeClasses), pluralClass(beforeClasses), formatBytes(beforeSize), groupThousands(afterClasses), pluralClass(afterClasses), formatBytes(afterSize)))
	}
	if bc.r8UnmatchedRules > 0 {
		bc.lgr.Dbg(fmt.Sprintf("%s note: %d keep rules matched nothing in this extension — expected for a small extension (the same rules cover bigger ones); safe to ignore", name, bc.r8UnmatchedRules))
	}
	if bc.r8MalformedInner > 0 {
		bc.lgr.Dbg(fmt.Sprintf("%s note: %d classes in the bundled runtime jars have malformed inner-class attributes (a known quirk of those jars); safe to ignore", name, bc.r8MalformedInner))
	}
	if bc.pgKotlinModules > 0 || bc.pgKotlinClasses > 0 {
		// The "there were N errors" total line does not always
		// arrive: without it the count is unknown, not zero.
		errs := ""
		if bc.pgKotlinMetadataErrorsSeen {
			errs = fmt.Sprintf(" (%d errors)", bc.pgKotlinMetadataErrors)
		}
		// "Stripped" is conditional: the pre-shrink strip keeps
		// the metadata when kotlin-reflect is in the jar, so the
		// note must not claim a strip that never happened.
		bc.lgr.Dbg(fmt.Sprintf("%s note: ProGuard could not verify Kotlin metadata for %d modules and %d classes%s — its metadata reader predates Kotlin 2.4; safe to ignore: the metadata was stripped before shrinking unless kotlin-reflect is present, and the .kotlin_module files are restored afterwards", name, bc.pgKotlinModules, bc.pgKotlinClasses, errs))
	}
	if bc.pgDuplicateClasses > 0 {
		bc.lgr.Dbg(fmt.Sprintf("%s note: %d duplicate class definitions — the same class shipped in two jars; the shrinker kept the first copy; safe to ignore", name, bc.pgDuplicateClasses))
	}
}

// jarClassCount returns the number of .class entries in a jar,
// counted off the central directory. It used to build the full
// class-name set just to take its length — the count feeds only
// the shrinker summary line, before and after every shrink, so
// the map of thousands of names was pure waste. A jar holding a
// duplicate .class entry (the merge and the shrinkers never
// produce one) counts it twice in that summary line; nothing
// else reads the number.
func jarClassCount(jarPath string) (int, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return 0, err
	}
	defer zr.Close()
	count := 0
	for _, f := range zr.File {
		if !f.FileInfo().IsDir() && strings.HasSuffix(f.Name, ".class") {
			count++
		}
	}
	return count, nil
}

// stripLogLevelPrefix removes one leading level prefix — "Info: ",
// "Warning: ", "Error: ", "Note: ", "Debug: " (either case), with or
// without the colon ("Info in ..." is how R8 prints its diagnostics),
// and AixfyC's own short forms ("info  ", "warn  ", "error ",
// "debug " — see AixfyLogger.kt). The first word must be exactly
// the level word, so a message that merely starts with "info"
// ("Information: ...") is left alone. Used for shape checks and
// display only: the diagnostics collector reads the raw line
// itself (its aixfyMsgRe needs the severity prefix).
func stripLogLevelPrefix(line string) string {
	rest := line
	// "Warning: ..." — colon right after the level word. The
	// colon check runs first, but a line like "Info in
	// /path:5, column 1:" has its first colon at the end — the
	// word before it is not a level word, so the space branch
	// below still gets its turn (an if/else-if that skipped it
	// broke the R8 header shape check).
	if idx := strings.Index(rest, ":"); idx > 0 && isLogLevelWord(rest[:idx]) {
		rest = rest[idx+1:]
	} else if idx := strings.Index(rest, " "); idx > 0 && isLogLevelWord(rest[:idx]) {
		// "Info in ...", "warn  w: ..." — level word then spaces.
		rest = rest[idx+1:]
	}
	return strings.TrimLeft(rest, " ")
}

// isLogLevelWord reports whether word is a log level name, either
// case, in either spelling (AixfyC's short "warn"/"info" or the
// long "warning").
func isLogLevelWord(word string) bool {
	switch strings.ToLower(word) {
	case "info", "warn", "warning", "error", "note", "debug":
		return true
	}
	return false
}

// isXtendTraceFrame reports whether a stack-frame line belongs to
// the Xtend validator's own trace: the Eclipse/Xtext/EMF validator
// packages and the Aixfy Xtend driver. Used by logLine to fold the
// validator's MissingResourceException noise even when the frame
// arrives before its exception line (separate stdout/stderr drains).
func isXtendTraceFrame(line string) bool {
	for _, p := range []string{
		"at org.eclipse.emf.",
		"at org.eclipse.ecore.",
		"at org.eclipse.xtext.",
		"at org.eclipse.xtend.",
		"at com.riaddeveloper.aixfy.xtendcompiler.",
	} {
		if strings.HasPrefix(line, p) {
			return true
		}
	}
	return false
}

// isOptionalTypeMissingLine reports whether a D8/R8 line is the
// "Type `org.conscrypt...` was not found" desugaring warning for
// an optional platform provider OkHttp probes for at runtime and
// never bundles. Only those three packages fold; a missing type
// from the project's own code still prints.
func isOptionalTypeMissingLine(line string) bool {
	if !strings.Contains(line, "was not found, it is required for") {
		return false
	}
	for _, pkg := range []string{"org.conscrypt.", "org.bouncycastle.", "org.openjsse."} {
		if strings.Contains(line, "`"+pkg) {
			return true
		}
	}
	return false
}

// pluralClass renders "class"/"classes" for a class count.
func pluralClass(n int) string {
	if n == 1 {
		return "class"
	}
	return "classes"
}

// parsePgKotlinMetadataErrorCount reads the N out of ProGuard's
// "there were N errors during Kotlin metadata verification."
// line, for the shrinker summary. Anything else reports false.
func parsePgKotlinMetadataErrorCount(line string) (int, bool) {
	return parsePgCountLine(line, "there were ", " errors during Kotlin metadata verification.")
}

// parsePgDuplicateClassCount reads the N out of ProGuard's "there
// were N duplicate class definitions." line, for the shrinker
// summary. Anything else reports false.
func parsePgDuplicateClassCount(line string) (int, bool) {
	return parsePgCountLine(line, "there were ", " duplicate class definitions.")
}

// parsePgCountLine extracts the number between prefix and suffix
// in a ProGuard summary line ("there were 121 errors ..."). The
// match is exact: a line that merely contains the words in
// another order, or a non-numeric count, reports false.
func parsePgCountLine(line, prefix, suffix string) (int, bool) {
	i := strings.Index(line, prefix)
	if i < 0 {
		return 0, false
	}
	rest := line[i+len(prefix):]
	j := strings.Index(rest, suffix)
	if j < 0 {
		return 0, false
	}
	num := rest[:j]
	if !isAllDigits(num) {
		return 0, false
	}
	n := 0
	for _, r := range num {
		n = n*10 + int(r-'0')
	}
	return n, true
}

// isAllDigits reports whether s is a non-empty run of decimal digits.
func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func NewBuildCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *BuildCommand {
	bc := &BuildCommand{
		fs:  fs,
		lgr: lgr,
		lib: lib,
	}
	// On Windows, getShortPath silently no-ops where 8.3 names are
	// disabled (P2-4): wire its warning to this build's logger so
	// a long path that could not be shortened warns loudly here
	// instead of failing later inside javac with a path-too-long
	// error. Builds are single-threaded CLI runs, so a
	// package-level hook is safe; on non-Windows getShortPath
	// never calls it.
	if lgr != nil {
		warnShortPathNoop = func(path string) {
			lgr.Warn(fmt.Sprintf("path could not be shortened to an 8.3 short name (8.3 names may be disabled on this volume) and is %d characters long — javac may fail with a path-too-long error: move the project to a shorter location, e.g. C:\\work\\<project>: %s", len(path), path))
		}
	}
	return bc
}

// resolveShrinkers decides which shrinker a build runs: CLI flags
// win, then the aixfy.yml settings (R8: / proguard:). When neither
// shrinker is chosen, Xtend and Kotlin force R8 on: their runtime
// libraries are too large to ship unshrunk — Xtend pulls in Guava
// (measured 4.17 MB unshrunk for a two-method probe, ~5 KB shrunk)
// and Kotlin bundles the whole stdlib (measured 2.42 MB unshrunk
// for an empty one-method project, ~52 KB shrunk). A user who set
// R8: false explicitly gets the same treatment: with Xtend or
// Kotlin on, no-shrinking is not a working build. keepKotlin must
// be final when this runs (Kotlin project, --kt, or Kotlin found in
// the merged dependencies). info reports the forced choice so the
// build log says why R8 is running.
func resolveShrinkers(cfg *config.Config, pgBuild, r8Build, keepKotlin bool, info func(string)) (runR8, runProguard bool) {
	runR8 = r8Build
	if !pgBuild && !r8Build {
		runR8 = cfg.R8
	}

	runProguard = pgBuild
	if !pgBuild && !r8Build && cfg.Proguard != nil {
		runProguard = *cfg.Proguard
	}

	if cfg.Xtend && !runR8 && !runProguard {
		runR8 = true
		info("Shrinking with R8 — the Xtend runtime libraries are too large to ship whole")
	}

	if keepKotlin && !runR8 && !runProguard {
		runR8 = true
		info("Shrinking with R8 — the Kotlin standard library is too large to ship whole")
	}

	return runR8, runProguard
}

// shrinkersWillRun is the same decision resolveShrinkers makes,
// without its info side effect (the "Xtend enabled: shrinking
// with R8" line still prints once, from resolveShrinkers after
// the merge). The merge needs the answer before the shrinker
// step runs: a class the shrinker would drop as unreachable must
// not be dropped at merge time with a warning (see the
// MethodHandle filter in mergeJarEntries).
func shrinkersWillRun(cfg *config.Config, pgBuild, r8Build, keepKotlin bool) bool {
	runR8, runProguard := resolveShrinkers(cfg, pgBuild, r8Build, keepKotlin, func(string) {})
	return runR8 || runProguard
}

// missingRequestedBuildOutputs names a requested side output
// (docs, block images, shrink mapping, debug intermediates)
// that is missing from disk, or "" when everything this build
// was asked for is present. The fingerprint skip verifies the
// .aix itself; without this check a deleted documentation.md /
// out/blocks / mapping.txt stayed deleted on a repeat build
// that reported success — the command asked for those files.
func (bc *BuildCommand) missingRequestedBuildOutputs(cfg *config.Config, pgBuild, r8Build, blocks, debugBuild bool, aixFile string) string {
	outDir := filepath.Join(bc.fs.Cwd, "out")
	hasBlockPNG := func() bool {
		found := false
		_ = filepath.Walk(filepath.Join(outDir, "blocks"), func(path string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && strings.HasSuffix(strings.ToLower(info.Name()), ".png") {
				found = true
			}
			return nil
		})
		return found
	}
	if bc.effectiveDocs(cfg) {
		if _, err := os.Stat(filepath.Join(outDir, "documentation.md")); err != nil {
			return "out/documentation.md"
		}
		if !hasBlockPNG() {
			return "out/blocks"
		}
	} else if blocks && !hasBlockPNG() {
		return "out/blocks"
	}
	if shrinkersWillRun(cfg, pgBuild, r8Build, bc.keepKotlin) {
		mapping := strings.TrimSuffix(aixFile, ".aix") + ".mapping.txt"
		if _, err := os.Stat(mapping); err != nil {
			return filepath.Base(mapping)
		}
	}
	if debugBuild {
		if _, err := os.Stat(filepath.Join(bc.fs.BuildDir(), "debug", "sources.jar")); err != nil {
			return "debug intermediates"
		}
	}
	return ""
}

// effectiveDocs resolves --docs against gen_docs: an explicit
// flag (either value) wins; otherwise gen_docs decides, and a
// direct caller setting bc.docs still forces docs on.
func (bc *BuildCommand) effectiveDocs(cfg *config.Config) bool {
	if bc.docsSet {
		return bc.docs
	}
	return bc.docs || (cfg != nil && cfg.GenDocs)
}

// genDocsNotice is the one line a plain build prints when it
// generated docs + block images only because aixfy.yml says
// gen_docs: true (the pre-2026-12-16 template default): the
// author may not know the plain build is paying for docs at
// all (500ms on the phone), and the fix is theirs to make —
// the config is never auto-edited. Empty when docs were asked
// for (--docs, either explicit value, or a direct caller
// setting bc.docs) or gen_docs is off. took is the docs job's
// measured time; it overlaps packaging, so the line says what
// the generation took, not what it added to the build.
func (bc *BuildCommand) genDocsNotice(cfg *config.Config, took time.Duration) string {
	if bc.docsSet || bc.docs || cfg == nil || !cfg.GenDocs {
		return ""
	}
	return fmt.Sprintf("Docs + block images took %s because gen_docs: true is set in aixfy.yml — set gen_docs: false for a faster plain build, and use --docs when you want them.", took.Round(time.Millisecond))
}

// effectiveVersionedAix is effectiveDocs' twin for
// --versioned-aix against versioned_aix.
func (bc *BuildCommand) effectiveVersionedAix(cfg *config.Config) bool {
	if bc.versionedSet {
		return bc.versionedAix
	}
	return bc.versionedAix || (cfg != nil && cfg.VersionedAix)
}

func (bc *BuildCommand) Run(debugBuild, pgBuild, r8Build, zipOptimize, r8Dex, blocks, keepManifest, useGradle, useMaven bool, minSdk int, kt bool, versionedAix bool, alphabetical bool) int {
	bc.lgr.Header("Aixfy build")
	bc.keepKotlin = kt
	// --keep-manifest is a deprecated compatibility-only alias:
	// manifest classes are always kept (see gatherProguardRules),
	// so the flag cannot change the output and is not fingerprinted
	// (P2-08: toggling it used to force a full rebuild for a flag
	// documented as a no-op). It stays accepted so old scripts keep
	// working, but passing it says so loudly. The parameter stays
	// in the signature so the call sites do not
	// change.
	if keepManifest {
		bc.lgr.Warn("--keep-manifest is deprecated and no longer changes anything: manifest classes are always kept — drop the flag")
	}
	bc.blocks = blocks
	bc.zipOptimize = zipOptimize
	bc.versionedAix = versionedAix
	bc.debugBuild = debugBuild

	// --r8-dex is a deprecated alias of --r8: there is no separate
	// R8-dexer path, and the two flags must fingerprint (and behave)
	// identically. Fold it into r8Build up front so every check below
	// — and the fingerprint — sees one flag. Say so loudly, like
	// --keep-manifest does: --dx folds into --r8-dex in the runner
	// before Run is called, so this one warning covers both aliases.
	if r8Dex {
		bc.lgr.Warn("--r8-dex / --dx is deprecated: use --r8 instead — there is no separate R8-dexer path, both behave exactly like --r8")
		r8Build = true
		r8Dex = false
	}

	bc.stopwatch = time.Now()
	// Deferred strip-cache stores overlap the shrink/dex/package
	// pipeline; join them before Run returns on every path so a
	// store can never write into a later build (see
	// deferStripStore). The store is best-effort cache
	// bookkeeping — joining it here costs nothing when it
	// already finished behind the shrinker.
	defer bc.flushStripStores()
	bc.lgr.StartTaskWhy("Prepare", "reading your project settings")
	// Per-Run caches (compile classpath, library jars) start
	// empty: a reused BuildCommand must never serve a previous
	// build's resolution to this one.
	bc.daemonStartsMu.Lock()
	bc.daemonStarts = nil
	bc.daemonRetireStarts = nil
	bc.daemonStartsMu.Unlock()
	bc.ideJob = nil
	bc.ideReplayed = false
	bc.compileCacheKeyMemo = ""
	bc.compileCacheKeyMemoClasspath = nil
	bc.clearDepResolutionCaches()
	// S7: the jar class-listing cache persists across builds
	// (jarscan_cache.go) — loaded lazily on the first jarScan
	// (a skipped build never scans, so it never parses the
	// cache file), and saved back on exit only if this build
	// scanned anything new. A repeat build with no new jars
	// pays no save at all.
	bc.jarClassCache = nil
	bc.jarScanCacheLoaded = false
	bc.buildDirAbs = ""
	bc.jarScanCacheDirty = false
	defer func() {
		if bc.jarScanCacheDirty {
			saveJarScanCache(bc.fs, bc.jarClassCache)
		}
	}()

	// Tell the resolver the JDK version up front (release file
	// only, no probe — a probe here would spawn a JVM on the
	// fingerprint-skip path and turn a 0.16s repeat build into a
	// cold start): otherwise every <jdk> profile warns "no JDK
	// version known" whenever the env/probe chain comes up empty,
	// which on the phone is always. The auto-sync below re-runs
	// this with probing allowed, so a real build is covered
	// either way.
	publishKnownJDKVersion(bc.fs, bc.lgr, false)

	// Serialize builds and cleans of this project: two concurrent
	// builds would race on the same build dirs and .aix file.
	// Skipped when the caller already holds the lock (B3-L6:
	// `aixfy sync build` holds one lock across sync+build).
	var unlock func()
	if !bc.lockHeld {
		var lockErr error
		unlock, lockErr = acquireBuildLock(bc.fs)
		if lockErr != nil {
			bc.lgr.StopTask(false)
			bc.lgr.Err(lockErr.Error())
			bc.logFinalLine(false)
			return 1
		}
		defer unlock()
	}

	cfg, err := config.LoadConfig(bc.fs.ConfigFile())
	if err != nil {
		bc.lgr.StopTask(false)
		// Missing file vs unparsable file are different failures
		// with different fixes (same split sync and ci already
		// make): a missing file means the command ran outside a
		// project, an unparsable one means the file needs fixing.
		if _, statErr := os.Stat(bc.fs.ConfigFile()); os.IsNotExist(statErr) {
			bc.lgr.Err("no aixfy.yml here — run `aixfy build` inside an extension project (or run `aixfy create` to start one)")
		} else {
			bc.lgr.Err("Invalid aixfy.yml: " + err.Error())
		}
		bc.logFinalLine(false)
		return 1
	}
	// Keep the project's images out of the Android gallery (the
	// project sits in shared storage on a phone). Runs before the
	// fingerprint skip too, so an unchanged old project still
	// heals on its next build.
	ensureProjectNoMedia(bc.fs.Cwd)
	// A Kotlin project keeps .kotlin_module metadata even without
	// --kt: Kotlin sources cannot work without it.
	bc.keepKotlin = kt || cfg.Kotlin.Enabled
	// A project-level `java_home` pins the JDK that compiles this project.
	bc.fs.SetJavaHome(cfg.JavaHome)
	// Fail fast on a bad `java_home`: JavaExe()/JavacExe() silently fall
	// back to the system JDK on error, which would hide a typo and build
	// with the wrong JDK. A bad path must stop the build here, loudly.
	if _, err := bc.fs.JavaHomeDir(); err != nil {
		bc.lgr.StopTask(false)
		bc.lgr.Err(bc.fs.JavaHomeErrorText(err))
		bc.logFinalLine(false)
		return 1
	}
	bc.lgr.StopTask(true)

	// Contradictory shrinker / resolver choices fail loudly here
	// (P2-01), before any work starts. Each used to be resolved
	// by a silent if/else precedence, so the user's explicit
	// choice was dropped without a word: with -r -s R8 ran and
	// ProGuard never did, and --gradle --maven picked Gradle —
	// the latter only when a sync ran, so the same command
	// rejected one day and silently picked Gradle the next,
	// depending on cache state. The config-only case is the
	// same hole: R8: true + proguard: true in aixfy.yml with no
	// CLI flag. (When either CLI shrinker flag is given the
	// config values are ignored for both — see the runR8 /
	// runProguard computation below — so a CLI flag plus the
	// other shrinker in config cannot conflict.)
	if pgBuild && r8Build {
		bc.lgr.Err("--proguard (-r) and --r8 (-s) cannot be combined: pick one shrinker")
		bc.logFinalLine(false)
		return 1
	}
	if !pgBuild && !r8Build && cfg.R8 && cfg.Proguard != nil && *cfg.Proguard {
		bc.lgr.Err("aixfy.yml sets both R8: true and proguard: true: pick one shrinker")
		bc.logFinalLine(false)
		return 1
	}
	if useGradle && useMaven {
		bc.lgr.Err("--gradle and --maven cannot be combined: pick one resolver")
		bc.logFinalLine(false)
		return 1
	}
	// --minSdk is an override, not a suggestion: it is applied
	// after LoadConfig validated the file, so an out-of-range
	// CLI value used to escape validation entirely (P2-06):
	// --minSdk -1 was silently ignored and --minSdk 99 sailed
	// past the 1-37 range check. 0 means "flag not passed" (the
	// default); an explicitly passed 0 is rejected in the
	// command wiring, where cobra can tell it apart from unset.
	if minSdk != 0 && (minSdk < 1 || minSdk > 37) {
		bc.lgr.Err(fmt.Sprintf("--minSdk %d is out of range (1-37)", minSdk))
		bc.logFinalLine(false)
		return 1
	}
	// B8-04: an explicit --against file that cannot be read fails
	// here, before sync/compile — the same message the snapshot
	// step used to produce after the whole build. A mistyped path
	// must not cost a full build cycle to learn about.
	if err := bc.validateAgainstAix(); err != nil {
		bc.lgr.Err(fmt.Sprintf("version-bump guard failed: %v — fix the --against path and rebuild", err))
		bc.logFinalLine(false)
		return 1
	}
	// Apply the override HERE, before anything compiles: the native
	// C++ compile below derives its platform from cfg.MinSDK
	// (native.platform defaults to max(21, min_sdk)), so applying
	// it after the native step — the old position — built the .so
	// for the yml min_sdk while the rest of the build used the
	// flag. Every later reader (fingerprint, analyzer, manifest)
	// sees the same overridden value either way.
	bc.minSdkOverride = minSdk
	if minSdk > 0 {
		cfg.MinSDK = minSdk
	}

	// Fingerprint-skip decision FIRST, before any validation,
	// CMake compile, sync or IDE refresh: the fingerprint already
	// hashes every input those steps check or produce from —
	// aixfy.yml, src/, assets/, deps/, res/, cpp/ (sources +
	// CMakeLists), the xmls/app_assets/native file contents,
	// last_sync.json + the cached artifact bytes, the tool jars,
	// the runtime/platform trees, the staging dir and the
	// NDK/CMake/strip/aidl versions — so when it matches the
	// recorded build, re-running the checks can only re-derive
	// the same verdict, and a repeat build goes straight to
	// "up to date" with no long pre-checks. Anything those steps
	// would catch changes a hashed input first (a deleted xmls
	// file, an edited CMakeLists, a new dependency in the yml, a
	// missing cached jar), which changes the fingerprint and
	// lands on the rebuild path below, where every validation
	// still runs fail-fast before compile, exactly as before.
	// The one side effect a skip now also skips is the
	// auto-sync's IDE-file refresh when the sync state drifted
	// without changing any hashed input — the .aix is still
	// correct, and `aixfy sync`/`aixfy ide` refresh the editor
	// files. Cheap warnings (non-XML res, unlisted deps/,
	// armeabi, cpp/ without native:) still print on the skip
	// path via emitSkipPathWarnings.
	// Apply the resolver override before the fingerprint: it is a
	// fingerprint input (cfg.Resolver), so --maven/--gradle must
	// be visible to the skip decision, not applied after it.
	if useGradle {
		cfg.Resolver = "gradle"
	} else if useMaven {
		cfg.Resolver = "maven"
	}

	// Sweep stale scratch files out of the staging dir BEFORE the
	// fingerprint is computed: a build killed mid-relocation (or
	// mid-copy, mid-normalize) leaves a temp file in
	// .AIXFY/build/raw/ — the relocator's
	// `.AndroidRuntime.jar.relocated.*.tmp`, Go's `.aixfy-copy-*` /
	// `.aixfy-jar-*` — and no step ever recreates or removes it.
	// Sweeping here means the fingerprint below sees the cleaned
	// staging dir, so a leftover alone never forces a rebuild: the
	// previous .aix is still valid and the skip stays correct.
	// The sweep runs on every build, including one that ends up
	// skipping — a poisoned staging dir is healed even when
	// nothing else changed. assemble() sweeps again and skips
	// scratch files while packing, so a stray that appears
	// mid-build still cannot ship.
	bc.sweepStaleScratchFiles()

	// Round 6 — incremental build + pre-compile source checks.
	// The fingerprint covers sources, assets, local deps, the last sync
	// (which remote versions were resolved) and the build flags. Two
	// builds with the same fingerprint produce byte-identical output
	// (reproducible builds), so when nothing changed the previous .aix
	// is still valid and the whole build can be skipped.
	// The native toolchain versions are fingerprint inputs
	// (D-P2-3): a different NDK recompiles the C/C++ sources, a
	// different CMake reconfigures them, a different strip tool
	// restrips the staged .so files — all three change the .aix
	// bytes while every project input stays identical. The aidl
	// build-tools version is one too (R2-B5): a build-tools
	// upgrade regenerates the AIDL Stubs. Resolved here, where
	// NDK/CMake/strip/aidl discovery lives; an absent tool
	// yields "" and contributes nothing.
	// One fingerprint memo for the whole build: the shared
	// fingerprint-cache object (tool-version probes, both
	// ComputeFingerprint calls, the shrinker cache keys — one
	// parse of fingerprint-cache.json instead of 4-6), the
	// `java -version` probe, and the remote license fetch,
	// which starts now so it overlaps the toolchain discovery
	// and fingerprint hashing instead of sitting serially in
	// front of the skip decision.
	fpMemo := &buildstate.FingerprintMemo{}
	bc.fpMemo = fpMemo
	fpMemo.PrefetchRemoteLicense(cfg.License)
	ndkVersion, cmakeVersion, stripVersion, aidlVersion := bc.fingerprintToolchainVersions(cfg)
	// The Gradle launcher jar is a fingerprint input only when
	// the sync can actually reach Gradle: a non-Gradle resolver,
	// no remote roots, or only bundled roots (offline
	// resolution) never execute it, so hashing its 140 MB on a
	// fresh install is pure cold-build cost. (Android reaches
	// Gradle too now — embedded in the launcher JVM.) Adding a
	// real dependency later changes aixfy.yml and flips this
	// back, so the skip stays sound.
	gradleLauncherUnused := true
	if cfg.Resolver == "gradle" || cfg.Resolver == "" {
		compileRoots, providedRoots := projectSyncCoords(cfg)
		if len(compileRoots)+len(providedRoots) > 0 && !onlyBundledRoots(compileRoots, providedRoots) {
			gradleLauncherUnused = false
		}
	}
	fpOpts := buildstate.FingerprintOptions{
		GradleLauncherUnused: gradleLauncherUnused,
		Debug:                debugBuild, Proguard: pgBuild, R8: r8Build,
		ZipOptimize: zipOptimize, Blocks: blocks, Docs: bc.effectiveDocs(cfg),
		Kt:           kt,
		VersionedAix: bc.effectiveVersionedAix(cfg), MinSdk: cfg.MinSDK,
		Alphabetical: alphabetical,
		NDKVersion:   ndkVersion,
		CMakeVersion: cmakeVersion,
		StripVersion: stripVersion,
		AidlVersion:  aidlVersion,
		Memo:         fpMemo,
	}
	fpT0 := time.Now()
	fp, fpErr := buildstate.ComputeFingerprint(bc.fs, cfg, fpOpts)
	bc.profile("fingerprint", fpT0)
	// auto_version defeats the skip on purpose: the feature's whole
	// point is that every build ships a NEW version, so "nothing
	// changed" can never be true for it — skipping would freeze the
	// version at the first bumped value forever (P1-1). The
	// incremental skip only applies to builds whose output is a
	// pure function of the inputs.
	if fpErr == nil && !bc.forceRebuild && !cfg.AutoVersion {
		if st, err := buildstate.ReadLastBuild(bc.fs); err == nil && st != nil && st.Fingerprint == fp {
			// A fingerprint match is not enough on its own: the
			// recorded .aix may have been deleted, truncated or
			// replaced since the last build. Verify what is actually
			// on disk (size + SHA-256 when recorded) before skipping.
			// The verification is project-scoped (A8R8-03): a
			// copied project dir carries its record with it, still
			// pointing at the original project's out/ — the
			// fingerprint matches (identical inputs) and the
			// foreign .aix would verify, so the copy's first build
			// would "succeed" without compiling anything and
			// report another project's file as its output. A
			// record pointing outside this project is stale.
			if ok, why := buildstate.VerifyLastBuildAixForProject(st, bc.fs.Cwd); ok && bc.missingRequestedBuildOutputs(cfg, pgBuild, r8Build, blocks, debugBuild, st.AixFile) == "" {
				bc.emitSkipPathWarnings(cfg)
				// And re-check the size on the file as it is
				// now, to WARN (not rebuild): an oversize
				// recorded .aix is still valid output — the
				// build succeeded — but the Designer cannot
				// import it until it is under 4 MB. The skip
				// still applies; the warning just says so.
				// The skip path has no validated native list, so
				// re-derive it from the .aix itself — otherwise
				// the warning omits the native itemisation the
				// full-build warning carries.
				if w := aixSizeWarning(st.AixFile, nativeLibsFromAix(st.AixFile), false); w != "" {
					bc.lgr.Warn(w)
				}
				// An explicit --against comparison must run
				// even when the build itself is skipped: the
				// user asked for that comparison, and the
				// recorded .aix is exactly the new build's
				// block surface.
				if bc.againstAix != "" {
					prevComps, prevPath, prevErr := bc.snapshotPreviousComponents()
					if prevErr != nil {
						bc.lgr.Err(fmt.Sprintf("version-bump guard failed: %v — fix the --against path and rebuild", prevErr))
						bc.logFinalLine(false)
						return 1
					}
					if newComps, err := readGuardComponentsFromAix(st.AixFile); err == nil {
						warn, note := versionGuardOutput(prevComps, newComps, prevPath)
						if warn != "" {
							bc.lgr.Warn(warn)
						}
						if note != "" {
							bc.lgr.Info(note)
						}
					}
				}
				bc.outputAix = st.AixFile
				// One self-contained line: the old form passed
				// "up to date " as the log prefix AND said "is
				// up to date" in the message, so it printed as
				// "up to date Nothing changed since the last
				// build — … is up to date."
				bc.lgr.Log(color.GreenString(fmt.Sprintf("✓ Nothing changed since the last build — %s is up to date.", filepath.Base(st.AixFile))))
				bc.logFinalLine(true)
				return 0
			} else if why != "" {
				bc.lgr.Dbg("Ignoring stale last-build record: " + why)
			}
		}
	}

	// Rebuild path: every up-front validation, the CMake native
	// compile, the auto-sync and the shared/override checks run
	// here, fail-fast before compile, in the same order as
	// before the skip decision moved up. The validated lists
	// land on bc for their downstream staging/cross-check uses.
	// Validate `xmls:` up front: a missing, malformed, duplicate or
	// escaping XML file must fail the build here with the file named,
	// not halfway through compilation with a processor stack trace.
	// The validated entries are reused by copyXmls below, and the
	// annotation processor embeds the same files (read from
	// aixfy.yml) in component_build_infos.json.
	validationsT0 := time.Now()
	xmlEntries, err := ValidateXmls(bc.fs.Cwd, cfg.Xmls)
	if err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}
	bc.validatedXmls = xmlEntries

	// Validate `res/` up front, same as `xmls:`: a bad resource
	// path, a malformed XML file, or a file also listed in `xmls:`
	// must fail the build here with the file named.
	resEntries, err := ValidateResDir(bc.fs.Cwd, cfg.Xmls)
	if err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}
	bc.validatedRes = resEntries
	// A non-XML file under res/ ships in the .aix but MIT's build
	// server never merges it into the app (see ValidateResDir) —
	// say so once, up front, instead of letting the author assume
	// it worked.
	if nonXML := nonXMLResFiles(resEntries); len(nonXML) > 0 {
		bc.lgr.Warn(fmt.Sprintf("res files %s are not XML: MIT's build server has no way to merge non-XML extension resources into the app, so they ship in the .aix at <package>/res/... for reference only and never reach the app's res/ or assets/", strings.Join(nonXML, ", ")))
	}

	// Validate `app_assets:` up front, same as `xmls:`: a missing
	// file, a duplicate staging, or a path escaping the project
	// must fail the build here with the file named.
	appAssets, err := ValidateAppAssets(bc.fs.Cwd, cfg.AppAssets, cfg.Assets)
	if err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}
	bc.validatedAppAssets = appAssets

	// Validate `assets:` up front, same as `xmls:`/`app_assets:`:
	// a missing file, a nested path, or a symlink escaping the
	// project must fail the build here with the entry named.
	if err := ValidateAssets(bc.fs.Cwd, cfg.Assets); err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}

	// Missing declared icon: substitute the bundled default
	// (warned) or fail here — never after the library download
	// (phone log 2026-12-21: 2m23s of Gradle downloads, then
	// Compile died copying a missing assets/icon.png).
	if err := bc.ensureDeclaredIcons(func(msg string) { bc.lgr.Warn(msg) }); err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}

	// Validate local deps/ files up front, same as `xmls:`/`assets:`:
	// a file listed in aixfy.yml but missing from deps/ fails here
	// with the entry named (it used to surface later as a javac/zip
	// error), and a deps/*.jar/.aar file listed nowhere is warned
	// about loudly — the build ignores it entirely.
	if err := checkLocalDeps(bc.fs, cfg, func(msg string) { bc.lgr.Warn(msg) }); err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}

	// Phase 2 — compile C/C++ with CMake, before the prebuilt
	// validation below: the compiled .so files join the same
	// validated list as the prebuilt ones, so staging, stripping,
	// the @UsesNativeLibraries cross-check and the 4 MB check all
	// see them through one code path. A failed native compile
	// fails the whole build here, never a silent success. A
	// cpp/CMakeLists.txt with no `native:` key at all is ignored
	// with a loud warning — without the key there is no
	// target_abis and no annotation cross-check for the built
	// files, so compiling them would ship undeclared .so files.
	compiledNative, err := compileCppNative(bc.fs.Cwd, cfg)
	if err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}
	if cfg.Native == nil {
		if _, err := os.Stat(filepath.Join(bc.fs.Cwd, "cpp", "CMakeLists.txt")); err == nil {
			bc.lgr.Warn("cpp/CMakeLists.txt exists but aixfy.yml has no `native:` key — the C/C++ sources are ignored; add a `native:` key (with `compile: true`) to compile them")
		}
	} else {
		// armeabi (ARMv5) can never be compiled — the NDK
		// removed it in r17 — so when target_abis asks for it
		// and no prebuilt armeabi .so is listed, say so now:
		// the @UsesNativeLibraries cross-check below would
		// otherwise fail later without explaining why no
		// armeabi .so was built. This is NOT gated on
		// compiledNative being non-empty: the case that needs
		// the warning most is exactly when compilation produced
		// nothing (armeabi-only target_abis fails loudly in
		// compileCppNative above, and compile: false with no
		// prebuilt armeabi .so still ships without one).
		hasArmeabi := false
		for _, abi := range cfg.NativeTargetABIs() {
			if abi == "armeabi" {
				hasArmeabi = true
			}
		}
		if hasArmeabi {
			hasPrebuiltArmeabi := false
			for _, entry := range cfg.Native.JniLibs {
				if filepath.Base(filepath.Dir(filepath.ToSlash(entry))) == "armeabi" {
					hasPrebuiltArmeabi = true
				}
			}
			if !hasPrebuiltArmeabi {
				bc.lgr.Warn("target_abis includes armeabi, but the NDK cannot compile armeabi (ARMv5) — support was removed in NDK r17 — so no armeabi .so is compiled; ship it prebuilt via native.jni_libs, or drop armeabi from target_abis")
			}
		}
	}

	// Validate `native.jni_libs` up front, same as `assets:`: a
	// missing file, a non-.so file, an unknown ABI directory, or a
	// .so built for the wrong ABI must fail the build here with
	// the file named — not at MIT app-build time, where the same
	// mistake fails the whole app build with a generic error.
	// The cross-check against @UsesNativeLibraries runs later,
	// after the annotation processor has emitted the "native"
	// arrays (see the Processing phase below): the annotation is
	// only known once the sources compile.
	nativeLibs, err := ValidateNativeLibs(bc.fs.Cwd, cfg.Native)
	if err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}
	// A compiled .so and a prebuilt .so for the same (ABI, name)
	// would stage to the same files/<abi>/<name>.so — fail loudly
	// naming both, instead of letting one silently overwrite the
	// other in the build directory.
	if cl, pl, ok := findNativeLibCollision(compiledNative, nativeLibs); ok {
		bc.lgr.Err(fmt.Sprintf("native library %s (%s) is both compiled from cpp/ and listed in native.jni_libs (%s) — list it in one place only: remove it from jni_libs and let CMake build it, or set native.compile: false and ship the prebuilt file", cl.Name, cl.ABI, pl.Entry))
		bc.logFinalLine(false)
		return 1
	}
	nativeLibs = append(nativeLibs, compiledNative...)
	bc.validatedNative = nativeLibs

	// Resolve compile_sdk up front: a level that cannot be obtained
	// must fail the build here, loudly, instead of dying halfway
	// through compilation with a confusing javac error. (No task is
	// running here, so a failure must not call StopTask — it panics
	// with no active task.)
	compileSDK, androidJar, err := bc.lib.ResolveCompileSDK(cfg)
	if err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}
	bc.profile("validations", validationsT0)
	bc.lgr.Dbg(fmt.Sprintf("Compiling against Android API %d (%s)", compileSDK, androidJar))

	// The build will run (not fingerprint-skipped, and the cheap
	// up-front validations passed): spawn the daemon JVMs this
	// build needs (language first, no warmup compiles) so their
	// boots overlap the sync check / auto-sync and pre-compile
	// phases instead of starting after them — on a first build
	// the sync check alone is 0.2-0.8s of overlap the language
	// daemon boot used to miss (speed round 2026-12-16). Each
	// phase then serves through its daemon and leaves it warm —
	// see daemon_prefetch.go. A daemon whose jar the auto-sync
	// has not fetched yet simply does not spawn here; its phase
	// spawns it after the sync, as before. The javac daemon's
	// warmup start is arranged here too (see prefetchDaemons).
	bc.prefetchDaemons(cfg, pgBuild, r8Build)

	// Check if dependencies need sync
	syncCheckT0 := time.Now()
	needDevSync := bc.devDepsNeedSync(cfg)
	bc.profileNested("sync check dev deps", syncCheckT0)
	var extDeps []resolver.Artifact
	var needProjectSync bool
	extDepsT0 := time.Now()
	extDeps, err = bc.extensionDependencies(cfg, false, true, true)
	bc.profileNested("sync check extension deps", extDepsT0)
	if err != nil {
		bc.lgr.Warn(fmt.Sprintf("Could not list extension dependencies (%v); assuming a sync is needed.", err))
		needProjectSync = true
	} else {
		dc := NewDepsCommand(bc.fs, bc.lgr, bc.lib)
		needSyncT0 := time.Now()
		needProjectSync = dc.doProjectDepsNeedSync(cfg, extDeps)
		bc.profileNested("sync check project deps", needSyncT0)
	}

	if needDevSync || needProjectSync {
		// A scoped sync build cannot skip a side the build needs:
		// --dev-deps with project deps still missing (or
		// --project-deps with dev deps still missing) would compile
		// against an incomplete classpath. Re-syncing silently
		// would defeat the flag, so fail loudly and tell the user
		// to drop it or run a plain `aixfy sync` first — the same
		// shape as the --self/--del-* rejection on sync build
		// (P2-03). The sync step already scoped itself; this is
		// the build step honouring the same scope.
		if bc.syncOnlyDev && needProjectSync {
			bc.lgr.Err("`aixfy sync build --dev-deps` cannot build: the project dependencies still need syncing, and the build cannot compile without them — drop --dev-deps or run a plain `aixfy sync` first")
			bc.logFinalLine(false)
			return 1
		}
		if bc.syncOnlyProject && needDevSync {
			bc.lgr.Err("`aixfy sync build --project-deps` cannot build: the dev dependencies still need syncing, and the build cannot compile without them — drop --project-deps or run a plain `aixfy sync` first")
			bc.logFinalLine(false)
			return 1
		}
		dc := NewDepsCommand(bc.fs, bc.lgr, bc.lib)
		// The sync's stdlib-collapse warning and the build's are
		// the same fact (A3-L4): the sync warns from its
		// editor-lists collapse and refreshIDEFiles, then the
		// build warns again from the compile classpath and the
		// shrinker steps. Share the dedup set so one build warns
		// once in total, not once per phase.
		if bc.warnedMessages == nil {
			bc.warnedMessages = make(map[string]bool)
		}
		dc.warned = bc.warnedMessages
		// The build already ran checkLocalDeps on the rebuild
		// path above, so the sync must not warn
		// about the same unlisted files a second time. It also
		// runs under the build lock this command already holds
		// (B2-L1: LockHeld), so it must not take the lock again.
		// NoSources: the build never compiles against
		// -sources.jar (editor-only attachment) — fetching them
		// on a cold phone sync stalled a build on a slow guava
		// -sources.jar (Dwegh, 2026-12-10). `aixfy sync` still
		// fetches them by default, so editor attachment keeps
		// working; already-cached ones stay attached (the
		// os.Stat clearing in downloadArtifactsParallel keeps
		// on-disk ones).
		// DeferIDERefresh: the editor-file writers overlap
		// the compile below instead of sitting serially in
		// front of it — they do not feed the .aix. The sync
		// still resolves every list and extracts every AAR
		// before returning; the job is joined before
		// packaging (see ide_overlap.go).
		if code := dc.RunSyncWithOptions(bc.syncOnlyDev, bc.syncOnlyProject, false, useGradle, useMaven, SyncOptions{SkipLocalDepsCheck: true, LockHeld: true, NoSources: true, DeferIDERefresh: true}); code != 0 {
			bc.logFinalLine(false)
			return code
		}
		// The sync just rewrote the boxes, but the sync check
		// above already memoized the PRE-sync extension closure
		// (and a pre-sync resolution error would be memoized
		// too): without clearing, the merge and the desugar
		// classpath resolve the stale closure and a first build
		// ships without the deps the sync fetched. The compile
		// classpath / library jars caches are cleared with it —
		// today they only fill after the sync, but they describe
		// the same boxes and must never outlive a sync.
		bc.clearDepResolutionCaches()
		if dc.deferredIDE != nil {
			bc.ideJob = dc.deferredIDE()
			// Backstop join: the explicit join before
			// packaging is the normal path, but no return
			// between here and there may leave the job
			// writing editor files into a later build. A failure here only warns — the
			// build is already failing, or already
			// packaged past the explicit join.
			defer func() {
				if err := bc.joinIDERefresh(); err != nil {
					bc.lgr.Warn(fmt.Sprintf("IDE file refresh also failed: %v", err))
				}
			}()
		}
	}
	bc.profile("sync check", syncCheckT0)

	// java_version 21 needs an R8 that can read Java 21 class files.
	// This check runs AFTER the auto-sync above, not before it: on a
	// fresh/partial install R8 is not on disk yet, so the old
	// position failed the build here instead of letting the sync
	// fetch R8 first. It still fails fast, before the compile, with
	// the reason named — instead of compiling for a minute and then
	// dying in D8. (No task is running here, so a failure must not
	// call StopTask.)
	if err := bc.checkJavaVersionR8(cfg); err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}

	// Validate `shared_deps:` up front, same as `xmls:`/`app_assets:`:
	// an entry that cannot be resolved, or that duplicates another
	// shared entry, must fail the build here with the entry named.
	if err := bc.validateSharedDeps(cfg); err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}

	// Validate `override:` up front, same as `shared_deps:`: the
	// named provided library must exist and the replacement must
	// resolve — otherwise the build would silently compile and
	// merge the un-overridden library.
	if err := bc.lib.ValidateOverrides(cfg); err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}

	// Clear the staging dir (.AIXFY/build/raw/) before this build
	// stages anything into it: every file under it is regenerated
	// by this build (processor metadata + icon, staged assets /
	// res / native libs / xmls / app assets / AARs / shared jars,
	// merged jar, dex), but the copy steps below only ADD files —
	// nothing ever removed one. A removed asset, .so, res file,
	// xmls entry, app asset or shared jar therefore shipped in
	// every later .aix, and the post-build fingerprint (which
	// hashes the staging dir) then certified the stale file as up
	// to date. This runs AFTER the skip decision above, so a
	// skipped build keeps the staging that produced its .aix; a
	// build that runs always repacks from a clean staging dir. A
	// failure here fails the build loudly: proceeding with a
	// staging dir that cannot be cleaned would pack stale files
	// as if they were new.
	if err := bc.cleanStagingDir(); err != nil {
		bc.lgr.Err(err.Error())
		bc.logFinalLine(false)
		return 1
	}
	// Fail fast on source problems the compiler would only report as a
	// raw stack trace (bad block types, duplicate block names, APIs
	// above min_sdk). No task is running here, so a failure must not
	// call StopTask (it panics with no active task).
	if bc.runPreCompileChecks(cfg, fp, fpErr) {
		bc.logFinalLine(false)
		return 1
	}

	bc.lgr.StartTaskWhy("Compile", compileWhy(cfg))
	bc.lgr.Info(fmt.Sprintf("Android API %d", compileSDK))
	if err := bc.mergeManifests(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}

	if err := bc.compile(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	bc.lgr.StopTask(true)

	bc.lgr.StartTaskWhy("Blocks", "checking the blocks and info read from your code")
	componentsJson := filepath.Join(bc.fs.BuildRawDir(), "components.json")
	buildInfosJson := filepath.Join(bc.fs.BuildRawDir(), "files", "component_build_infos.json")
	if _, errC := os.Stat(componentsJson); os.IsNotExist(errC) {
		bc.lgr.Err(fmt.Sprintf("Unable to find components.json at %s", componentsJson))
		bc.lgr.Log(color.GreenString("→ ")+"Make sure you have annotated your extension with @DesignerComponent (or @Component)", "    ")
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}
	// The processor writes an empty components.json when no
	// class carries @DesignerComponent — fail here with the
	// real reason instead of after merge/dex at packaging.
	if data, errR := os.ReadFile(componentsJson); errR == nil {
		var comps []map[string]interface{}
		if json.Unmarshal(data, &comps) == nil && len(comps) == 0 {
			bc.lgr.Err("No components found — no class is annotated with @DesignerComponent")
			bc.lgr.Log(color.GreenString("→ ")+"Annotate your extension class with @DesignerComponent (or @Component), then build again", "    ")
			bc.lgr.StopTask(false)
			bc.logFinalLine(false)
			return 1
		}
	}
	if _, errB := os.Stat(buildInfosJson); os.IsNotExist(errB) {
		bc.lgr.Err(fmt.Sprintf("Unable to find component_build_infos.json at %s", buildInfosJson))
		bc.lgr.Log(color.GreenString("→ ")+"Make sure you have annotated your extension with @DesignerComponent (or @Component)", "    ")
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}

	// Apply the configured component order (aixfy.yml `components:`)
	// to components.json before anything reads it: the docs, the
	// block images and the .aix all take their order from this file.
	if err := applyComponentOrder(componentsJson, cfg.Components, bc.lgr.Warn); err != nil {
		bc.lgr.Err(fmt.Sprintf("Unable to apply component order to %s: %v", componentsJson, err))
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}

	// -a/--alphabetical orders each component's blocks A–Z within
	// their kind (methods, events, properties) in components.json,
	// before anything reads it — same file the docs, the block
	// images and the Designer all take their order from. Without
	// the flag nothing is reordered at all.
	if alphabetical {
		if err := applyAlphabeticalBlockOrder(componentsJson); err != nil {
			bc.lgr.Err(fmt.Sprintf("Unable to sort blocks alphabetically in %s: %v", componentsJson, err))
			bc.lgr.StopTask(false)
			bc.logFinalLine(false)
			return 1
		}
	}

	// Apply aixfy.yml `default_args:` to components.json before
	// anything reads it: the defaults are validated against the
	// real method signatures here, and the docs, the block images
	// and the .aix all take them from this file. A bad default
	// fails the build with the method and parameter named.
	if err := applyDefaultArgs(componentsJson, cfg.DefaultArgs); err != nil {
		bc.lgr.Err(err.Error())
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}

	// Merge `res/` XML files and `app_assets:` names into the
	// metadata JSONs before anything reads them: the XML contents
	// go into every component's "xmls" array in
	// component_build_infos.json (the only way MIT's build server
	// reads extension resources into the app's res/), and the app
	// asset names go into the "assets" arrays of both
	// components.json and component_build_infos.json (what makes
	// MIT's build server copy them into the APK). The annotation
	// processor already wrote the `xmls:` and `assets:` entries;
	// these merges only add the res/ and app_assets: ones, and a
	// project with neither leaves both files untouched.
	if err := bc.mergeResXmls(buildInfosJson); err != nil {
		bc.lgr.Err(err.Error())
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}
	if err := bc.mergeAppAssets(componentsJson, buildInfosJson); err != nil {
		bc.lgr.Err(err.Error())
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}

	// Parse metadata for analysis. A missing file was already reported
	// above; a read or parse failure here is a real error and must say
	// which file broke, not silently analyse zero components.
	var comps []pkgblocks.ComponentMetadata
	compData, err := os.ReadFile(componentsJson)
	if err != nil {
		bc.lgr.Err(fmt.Sprintf("Unable to read components.json at %s: %v", componentsJson, err))
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}
	if err := json.Unmarshal(compData, &comps); err != nil {
		bc.lgr.Err(fmt.Sprintf("Unable to parse components.json at %s: %v", componentsJson, err))
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}

	// A component class declared in the default package (its source
	// file has no "package" statement) comes out of the processor
	// with a type like ".DefaultPkg" — a leading dot, not a valid
	// fully-qualified name — and the build used to exit 0 anyway,
	// writing an .aix named "-v1.0.aix" that no Designer or build
	// server can resolve. Fail here, before anything is packaged,
	// with the component named and the fix stated.
	if err := validateComponentTypes(comps); err != nil {
		bc.lgr.Err(err.Error())
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}
	var buildInfos []utils.ComponentBuildInfo
	infoData, err := os.ReadFile(buildInfosJson)
	if err != nil {
		bc.lgr.Err(fmt.Sprintf("Unable to read component_build_infos.json at %s: %v", buildInfosJson, err))
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}
	if err := json.Unmarshal(infoData, &buildInfos); err != nil {
		bc.lgr.Err(fmt.Sprintf("Unable to parse component_build_infos.json at %s: %v", buildInfosJson, err))
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}

	// Cross-check the staged .so files against what the annotation
	// processor emitted: a staged .so no component declares, or a
	// declared (ABI, .so) with no staged file, fails the build
	// loudly here — before anything is packaged — instead of
	// failing later at MIT app-build time with a generic error.
	// Entries for ABIs outside target_abis are dropped from the
	// "native" arrays (with a loud warning), and the file is
	// re-read afterwards so the analyzer below sees the filtered
	// arrays. A project with no `native:` key skips this entirely.
	if cfg.Native != nil {
		warns, err := validateNativeBuildInfos(bc.validatedNative, buildInfos, cfg.NativeTargetABIs())
		if err != nil {
			bc.lgr.Err(err.Error())
			bc.lgr.StopTask(false)
			bc.logFinalLine(false)
			return 1
		}
		for _, w := range warns {
			bc.lgr.Warn(w)
		}
		if changed, err := filterNativeBuildInfos(buildInfosJson, cfg.NativeTargetABIs()); err != nil {
			bc.lgr.Err(err.Error())
			bc.lgr.StopTask(false)
			bc.logFinalLine(false)
			return 1
		} else if changed {
			infoData, err = os.ReadFile(buildInfosJson)
			if err != nil {
				bc.lgr.Err(fmt.Sprintf("Unable to read component_build_infos.json at %s: %v", buildInfosJson, err))
				bc.lgr.StopTask(false)
				bc.logFinalLine(false)
				return 1
			}
			if err := json.Unmarshal(infoData, &buildInfos); err != nil {
				bc.lgr.Err(fmt.Sprintf("Unable to parse component_build_infos.json at %s: %v", buildInfosJson, err))
				bc.lgr.StopTask(false)
				bc.logFinalLine(false)
				return 1
			}
		}
	}

	// Run static checks
	analyzerT0 := time.Now()
	diagnostics := analyzer.Analyze(bc.fs, cfg, comps, buildInfos)
	bc.profile("analyzer", analyzerT0)
	if bc.printDiagnostics(diagnostics) {
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}

	if err := bc.copyAssets(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	// Stage the files @UsesAssets names (see uses_annotations.go):
	// the config `assets:` list above cannot know them, and the
	// .aix must carry them at assets/<name> for MIT's build
	// server to copy them into the APK.
	if err := bc.copyAnnotationAssets(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	if err := bc.copyXmls(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	if err := bc.copyResFiles(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	if err := bc.copyAppAssets(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	if err := bc.copyNativeLibs(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	if err := bc.copyLicense(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}

	// A8-02: the component version this build bumped to (the
	// auto_version floor for the NEXT build, recorded in
	// last-build.json separately from the package version).
	// Empty when auto_version is off or nothing was bumped.
	// A8R2-01: the same, per component — the map is the floor
	// each component counts up from next build.
	componentVersion := ""
	var componentVersions map[string]string
	if cfg.AutoVersion {
		if newVersion, newVersions, err := bc.incrementComponentVersions(cfg.Version); err != nil {
			bc.catchAndStop(err)
			return 1
		} else {
			componentVersions = newVersions
			if newVersion != "" {
				// The output filename (versioned_aix) must use the
				// bumped version, not the pre-bump aixfy.yml version.
				cfg.Version = newVersion
				componentVersion = newVersion
			}
		}
	}

	// Docs + block images overlap the packaging pipeline below.
	// They read only components.json (final at this point: order,
	// defaults, res/app-assets merges all landed above) and write
	// only out/documentation.md + out/blocks/ in the project dir,
	// while the main goroutine packages sources, merges, strips,
	// shrinks and dexes through the staging tree — no shared
	// files, no shared build state (the job captures plain values
	// and never touches the logger, diagnostics or profile; see
	// startDocsBlocks). AdMob-scale projects render 1,100+ block
	// PNGs (~10s sandbox) that used to sit sequential in front of
	// a ~35s shrink+dex; overlapped, they hide behind it. The job
	// is joined before assemble() (which stamps the .aix size
	// into documentation.md), on every failure path in between
	// (failBuild below), and by a deferred backstop join, so it
	// can never outlive Run into a later build. A docs/
	// blocks failure therefore surfaces after the shrink instead
	// of before it — the build still fails before packaging, and
	// when both sides fail the packaging error is reported with
	// the docs error as a warning.
	docsJob := bc.startDocsBlocks(cfg)
	defer func() { _ = docsJob.join() }()
	failBuild := func(err error) int {
		if derr := docsJob.join(); derr != nil {
			bc.lgr.Warn(fmt.Sprintf("docs/block images also failed: %v", derr))
		}
		bc.catchAndStop(err)
		return 1
	}

	sourcesJarT0 := time.Now()
	sourcesJarPath, err := bc.packageSourcesJar()
	bc.profile("sources jar", sourcesJarT0)
	if err != nil {
		return failBuild(err)
	}
	bc.lgr.StopTask(true)

	if cfg.Deannonate {
		bc.lgr.StartTaskWhy("Strip annotations", "removing build-only annotations from the shipped code")
		if err := bc.deannotateSources(sourcesJarPath, cfg); err != nil {
			return failBuild(err)
		}
		bc.lgr.StopTask(true)
	}

	// The bundled desugarer rewrites lambdas and default interface
	// methods for old Android — but from API 24 those are native, so
	// min_sdk 24+ projects skip it entirely. D8 still desugars
	// anything it needs to at dex time: D8 desugaring is always on,
	// because any modern dependency (Kotlin, Java 8+ bytecode) needs
	// it below API 26, and it is a no-op at API 26+.
	if cfg.Desugar && cfg.MinSDK < 24 {
		// Content gate: the desugarer only rewrites lambdas
		// and interface default/static methods, so a sources
		// jar holding none of them skips the JVM spawn
		// entirely (see jarNeedsDesugar). D8 still desugars
		// at dex time if anything downstream needs it.
		if !jarNeedsDesugar(sourcesJarPath) {
			bc.lgr.Info("Desugar skipped — your code uses no lambdas or default methods for it to rewrite")
		} else {
			// The desugarer was written and tested for API 19 and up
			// (its own floor — see Desugar.kt main): below 19 it still
			// runs, but the output is untested there, so say so once
			// per build instead of passing min_sdk straight through
			// in silence.
			if cfg.MinSDK < 19 {
				bc.lgr.Warn(fmt.Sprintf("min_sdk %d is below 19, the lowest API level the bundled desugarer was written and tested for; builds below 19 are untested — raise min_sdk to 19 if the app misbehaves on old devices", cfg.MinSDK))
			}
			bc.lgr.StartTaskWhy("Desugar", "rewriting newer Java features so older Android versions run them")
			if err := bc.execDesugarer(sourcesJarPath, cfg); err != nil {
				return failBuild(err)
			}
			bc.lgr.StopTask(true)
		}
	} else if cfg.Desugar {
		bc.lgr.Info("Desugar skipped — min_sdk 24 and up runs lambdas and default methods natively")
	}

	// String obfuscation runs on the sources jar — the extension's
	// own classes only — after compile, deannotate and the desugarer
	// have all had their turn, and before the merge brings the
	// dependencies in (they are never touched).
	if cfg.ObfuscateStrings {
		bc.lgr.StartTaskWhy("Hide strings", "scrambling the text inside your code")
		if err := bc.obfuscateStrings(sourcesJarPath, cfg); err != nil {
			return failBuild(err)
		}
		bc.lgr.StopTask(true)
	}

	bc.lgr.StartTaskWhy("Merge", "combining your code and its libraries into one file")
	mergeT0 := time.Now()
	artJarPath, err := bc.mergeToAndroidRuntimeJar(sourcesJarPath, cfg, zipOptimize, shrinkersWillRun(cfg, pgBuild, r8Build, bc.keepKotlin))
	bc.profile("merge", mergeT0)
	if err != nil {
		return failBuild(err)
	}
	// --debug keeps the intermediate sources jar for inspection.
	// It lives under build/debug/ (outside the staging tree), so
	// keeping it can never leak into the .aix.
	if !bc.debugBuild {
		os.Remove(sourcesJarPath)
	} else {
		bc.lgr.Dbg("Debug build: keeping intermediate " + sourcesJarPath)
	}
	bc.lgr.StopTask(true)

	// Every class the manifest or the @Uses* annotations declare
	// must exist in the jars the .aix ships, named exactly as it
	// appears in the jar — a typo used to pass the build and
	// crash the app at runtime. Check here, right after the
	// merge and before relocation and R8/ProGuard rename
	// anything (see manifest_classes.go). A missing class fails
	// the build loudly with the closest real class names as
	// suggestions — unless it is declared only by a dependency
	// AAR's manifest, which warns loudly instead (see the
	// AAR phantom exemption in manifest_classes.go).
	manifestT0 := time.Now()
	if err := bc.validateManifestClasses(cfg, artJarPath); err != nil {
		return failBuild(err)
	}
	bc.profile("manifest classes", manifestT0)

	if len(cfg.Relocate) > 0 {
		bc.lgr.StartTaskWhy("Relocate", "renaming private libraries so they cannot clash with other extensions")
		if err := bc.relocateArtJar(artJarPath, cfg); err != nil {
			return failBuild(err)
		}
		bc.lgr.StopTask(true)
	}

	// --r8-dex was folded into r8Build above, so r8Dex is always
	// false here; the config fallback below is the only other source
	// of an R8 build.
	runR8, runProguard := resolveShrinkers(cfg, pgBuild, r8Build, bc.keepKotlin, bc.lgr.Info)

	// desugar_jdk_libs below API 26 cannot be honoured: D8 with
	// --desugared-lib rewrites java.time/stream references to j$.*
	// but bundles no j$ implementations, and the j$ classes cannot
	// be bundled into AndroidRuntime.jar (D8 refuses to merge j$.*
	// classes with program classes; MIT's build server provides
	// no desugared library and no L8 step). Say so loudly instead
	// of silently shipping a .aix that NoClassDefFoundErrors on
	// old devices — the extension still needs API 26+ for
	// java.time (API 24+ for streams/Optional/function) at runtime.
	// Verified live 2026-11-22 (Batch B2); see the DesugarJdkLibs
	// doc in pkg/config/config.go and the execD8 comment.
	if cfg.DesugarJdkLibs && cfg.MinSDK < 26 {
		bc.lgr.Warn("desugar_jdk_libs is on but the desugared library cannot be bundled into the .aix — java.time needs API 26+ (streams/Optional API 24+) at runtime on old devices; raise min_sdk, avoid those APIs, or use a repackaged backport")
	}

	// NEW-13: when Kotlin metadata is kept (keepKotlin — a Kotlin
	// project, --kt, or A-P2-1's auto-flip for Kotlin in the
	// dependencies), the merged jar carries a @Metadata annotation
	// on every Kotlin class, and each one costs its full d1/d2
	// strings in the constant pool (~700 KB in OneSignal — enough
	// to push the .aix over the 4 MB Designer limit). Worse, the
	// shrinkers keep extra code alive through the metadata (the
	// Kotlin runtime classes it references), so stripping it only
	// after shrinking recovers the strings but not the classes.
	// Drop the unneeded annotations from the merged jar BEFORE
	// either shrinker runs (see stripKotlinMetadata): @Serializable
	// classes keep theirs, and nothing is stripped at all when
	// kotlin-reflect is in the jar. Gated on keepKotlin so
	// pure-Java builds — whose merged jar the shrinkers already
	// reduce without any metadata — pay nothing for the pass.
	if (runR8 || runProguard) && bc.keepKotlin {
		bc.lgr.StartTaskWhy("Trim", "dropping Kotlin notes the shrinker does not need")
		if err := bc.stripKotlinMetadata(artJarPath); err != nil {
			return failBuild(err)
		}
		bc.lgr.StopTask(true)
	}

	if zipOptimize {
		if err := bc.stripOptimizeEntries(artJarPath); err != nil {
			return failBuild(err)
		}
	}

	if runR8 {
		beforeClasses, beforeErr := jarClassCount(artJarPath)
		var beforeSize int64
		if st, err := os.Stat(artJarPath); err == nil {
			beforeSize = st.Size()
		}
		bc.lgr.StartTaskWhy("Shrink", "removing unused code with R8 so the extension stays small")
		if err := bc.execR8(cfg, artJarPath); err != nil {
			return failBuild(err)
		}
		if beforeErr == nil {
			bc.logShrinkerSummary("R8", artJarPath, beforeClasses, beforeSize)
		} else {
			bc.flushHeldLogLine()
		}
		bc.lgr.StopTask(true)

		bc.lgr.StartTaskWhy("Dex", "converting the code to the format Android runs")
		if err := bc.execD8(cfg, artJarPath); err != nil {
			return failBuild(err)
		}
		bc.lgr.StopTask(true)
	} else if runProguard {
		beforeClasses, beforeErr := jarClassCount(artJarPath)
		var beforeSize int64
		if st, err := os.Stat(artJarPath); err == nil {
			beforeSize = st.Size()
		}
		bc.lgr.StartTaskWhy("Shrink", "removing unused code with ProGuard so the extension stays small")
		if err := bc.execProGuard(cfg, artJarPath); err != nil {
			return failBuild(err)
		}
		if beforeErr == nil {
			bc.logShrinkerSummary("ProGuard", artJarPath, beforeClasses, beforeSize)
		} else {
			bc.flushHeldLogLine()
		}
		bc.lgr.StopTask(true)

		bc.lgr.StartTaskWhy("Dex", "converting the code to the format Android runs")
		if err := bc.execD8(cfg, artJarPath); err != nil {
			return failBuild(err)
		}
		bc.lgr.StopTask(true)
	} else {
		bc.lgr.StartTaskWhy("Dex", "converting the code to the format Android runs")
		if err := bc.execD8(cfg, artJarPath); err != nil {
			return failBuild(err)
		}
		bc.lgr.StopTask(true)
	}

	// Snapshot the previous .aix's block surface BEFORE assemble()
	// overwrites that file with the new build: the version-bump
	// guard (see version_guard.go) compares the fresh
	// components.json against this snapshot after packaging. A
	// failed snapshot never fails the build — EXCEPT for an explicit
	// --against: the user asked for the comparison against that
	// file, so a file that cannot be read fails the build here,
	// before packaging, instead of warning and leaving the guard
	// silently skipped while the build reports success. An absent
	// default (no previous .aix at all) still only skips the guard.
	snapshotT0 := time.Now()
	prevComps, prevAixPath, prevErr := bc.snapshotPreviousComponents()
	bc.profile("version guard snapshot", snapshotT0)
	if prevErr != nil && bc.againstAix != "" {
		if derr := docsJob.join(); derr != nil {
			bc.lgr.Warn(fmt.Sprintf("docs/block images also failed: %v", derr))
		}
		bc.lgr.Err(fmt.Sprintf("version-bump guard failed: %v — fix the --against path and rebuild", prevErr))
		// A8R4-02: the only failure return in Run without the
		// banner — every other one calls logFinalLine(false).
		bc.logFinalLine(false)
		return 1
	}

	// Join the docs/blocks overlap before packaging: assemble()
	// stamps the built .aix size into out/documentation.md, so
	// the docs must be finished — and a docs/blocks failure must
	// fail the build here, before anything is packaged, exactly
	// as it did when generation ran sequential up front.
	if err := docsJob.join(); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	bc.profileDur("docs+blocks (parallel)", docsJob.took)
	if notice := bc.genDocsNotice(cfg, docsJob.took); notice != "" {
		bc.lgr.Info(notice)
	}

	// Join the overlapped IDE refresh before packaging, the
	// same point as docs/blocks: a writer failure fails the
	// build here, before anything is packaged, exactly as it
	// failed the sync when the refresh ran serially.
	if err := bc.joinIDERefresh(); err != nil {
		bc.catchAndStop(err)
		return 1
	}

	bc.lgr.StartTaskWhy("Package", "writing the .aix file you import into App Inventor")
	assembleT0 := time.Now()
	if err := bc.assemble(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	bc.profile("assemble", assembleT0)
	bc.lgr.StopTask(true)

	// Size control: print the native size breakdown (what each .so
	// cost before/after stripping, and the total against the 4 MB
	// limit), then WARN loudly when the finished .aix is over the
	// 4 MB Designer limit — for every build, native or not.
	// Oversize is NOT a failure: a developer may legitimately use
	// many libraries and end up at 5-6 MB, and the build must
	// still succeed and produce the .aix. The Designer refuses
	// extensions over 4 MB, so the warning tells the author to
	// shrink further (ProGuard/R8) if they want to import it;
	// the published file stays in place either way.
	if cfg.Native != nil {
		bc.logNativeSizeBreakdown()
	}
	if w := aixSizeWarning(bc.outputAix, bc.validatedNative, true); w != "" {
		bc.lgr.Warn(w)
	}

	// The three post-build warning checks — version-bump guard
	// (blocks changed since the previous .aix without a
	// @DesignerComponent version bump; version_guard.go),
	// empty-description warnings (description_warnings.go) and
	// the permission audit (Android API calls vs declared
	// @UsesPermissions; permission_audit.go) — are warning-only
	// and read only finished build outputs and sources, so they
	// run overlapped with the post-build fingerprint + record
	// write below instead of serially in front of it (158ms
	// sandbox on AdMob: components.json parsed twice, build
	// infos and every source re-read). They touch no shared
	// build state — the logger is mutex-guarded and records the
	// warnings for the recap under its lock — and the job is
	// joined before the final line, so no warning can print
	// after the banner or outlive Run.
	postChecksDone := make(chan time.Duration, 1)
	go func() {
		t0 := time.Now()
		bc.runVersionGuard(prevComps, prevAixPath, prevErr)
		bc.runDescriptionWarnings()
		bc.runPermissionAudit()
		postChecksDone <- time.Since(t0)
	}()

	// Record this build so the next one can be incremental and the
	// version-bump check can compare against it. Best-effort: a
	// failure here must never fail a successful build. The .aix size
	// and hash are recorded so the skip path can verify the file is
	// still the one this build produced (see VerifyLastBuildAix).
	//
	// The recorded fingerprint is recomputed AFTER the build, not
	// the pre-build fingerprint above: the fingerprint covers the
	// staging dir (.AIXFY/build/raw), and the build itself rewrites
	// it — a build whose inputs changed stages new files, so the
	// pre-build fingerprint describes the staging state BEFORE
	// this build, which the next build would never reproduce. It
	// would rebuild once more for nothing, every time. The
	// post-build fingerprint describes the state that produced
	// this .aix, which is exactly what the next build recomputes
	// when nothing changed — so the skip works. On a recompute
	// failure the pre-build fingerprint is recorded instead: a
	// stale fingerprint only costs a rebuild, never a bad skip.
	//
	// The record is written even when the fingerprint FAILED
	// (A8R8-02): the record carries more than the fingerprint —
	// the per-component auto_version floors and the .aix
	// size/hash — and gating the whole write on fpErr left the
	// floors stale, so the next auto_version build bumped from
	// the annotation base again and re-shipped the same version.
	// A failed fingerprint records as "" (ComputeFingerprint
	// returns "" on error), and an empty fingerprint can never
	// equal a computed one, so the skip stays disabled — the
	// next build simply rebuilds — while the floor advances.
	if bc.outputAix != "" {
		recordFp := fp
		postFpT0 := time.Now()
		postFp, postErr := buildstate.ComputeFingerprint(bc.fs, cfg, fpOpts)
		bc.profile("fingerprint (post-build)", postFpT0)
		if postErr == nil {
			recordFp = postFp
		} else {
			bc.lgr.Dbg(fmt.Sprintf("Could not recompute the build fingerprint after the build (%v); recording the pre-build fingerprint instead.", postErr))
		}
		// A8-02: record the component version separately from
		// the package version (see the field comment in
		// buildstate.LastBuild). A build that did not bump
		// carries the previous record's component version
		// forward, so turning auto_version off for one build
		// does not wipe the floor the next auto build counts
		// up from. A8R2-01: the per-component map is carried
		// forward the same way — but a map this build just
		// bumped wins over the previous record's, even when
		// the first component had nothing to bump (so its
		// version stayed empty).
		if componentVersion == "" {
			if st, err := buildstate.ReadLastBuild(bc.fs); err == nil && st != nil {
				componentVersion = st.ComponentVersion
				if len(componentVersions) == 0 {
					componentVersions = st.ComponentVersions
				}
			}
		}
		lastBuild := buildstate.LastBuild{
			Version:           cfg.Version,
			Fingerprint:       recordFp,
			AixFile:           bc.outputAix,
			ComponentVersion:  componentVersion,
			ComponentVersions: componentVersions,
		}
		if size, sha, err := buildstate.HashFile(bc.outputAix); err == nil {
			lastBuild.AixSize = size
			lastBuild.AixSHA256 = sha
		}
		_ = buildstate.WriteLastBuild(bc.fs, lastBuild)
	}

	bc.profileDur("post-build warnings (parallel)", <-postChecksDone)
	bc.logFinalLine(true)
	return 0
}

// printDiagnostics prints analyzer findings in the standard format and
// reports whether any of them is an ERROR (which fails the build).
// validateComponentTypes rejects a component whose "type" is not a
// valid fully-qualified Java class name: empty, unqualified ("Foo"),
// or with a leading/trailing dot (".DefaultPkg"). The leading-dot
// case is what the processor emits for a component class in the
// default package — its source file has no "package" statement — and
// the package must not be empty, so the error names the component and
// says to add a package declaration to its source file.
func validateComponentTypes(comps []pkgblocks.ComponentMetadata) error {
	for _, c := range comps {
		if !validComponentType(c.Type) {
			return fmt.Errorf("component %q has an invalid type %q: the component class must be in a named package (the package must not be empty) — add a package declaration, e.g. \"package com.example.myext;\", to the component's source file", c.Name, c.Type)
		}
	}
	return nil
}

// validComponentType reports whether t is a dotted class name whose
// every segment is a valid Java identifier (letters, digits, '_' and
// '$', not starting with a digit). At least one dot is required, so
// a bare class name and a leading-dot ".DefaultPkg" both fail. The
// letter check is Unicode-aware (A-P2-9): Java identifiers may hold
// non-ASCII letters (café, 日本語), and the old ASCII-only ranges
// rejected them — the same rule the analyzer's naming checks
// already use.
func validComponentType(t string) bool {
	if t == "" || !strings.Contains(t, ".") {
		return false
	}
	for _, seg := range strings.Split(t, ".") {
		if seg == "" {
			return false
		}
		for i, r := range seg {
			if r == '_' || r == '$' || unicode.IsLetter(r) {
				continue
			}
			if i > 0 && unicode.IsDigit(r) {
				continue
			}
			return false
		}
	}
	return true
}

// runPreCompileChecks runs the pre-compile source analyzer and
// reports whether a diagnostic fails the build. It runs even when
// the fingerprint could not be computed (A-P2-2): the fingerprint
// only feeds the analyzer's version-bump rule, which degrades
// gracefully to no diagnostic on an empty fingerprint — every other
// rule is fingerprint-independent. Gating the whole check on the
// fingerprint used to silently drop the entire safety net exactly
// when the inputs were already suspicious (an unreadable file in
// the source tree). The fingerprint failure is warned about once
// instead of hidden.
func (bc *BuildCommand) runPreCompileChecks(cfg *config.Config, fp string, fpErr error) bool {
	preCheckT0 := time.Now()
	defer bc.profile("pre-compile checks", preCheckT0)
	if fpErr != nil {
		bc.lgr.Warn(fmt.Sprintf("Could not compute the build fingerprint (%v); running the pre-compile source checks without it.", fpErr))
	}
	// Fast-style annotation arguments (@SimpleFunction("desc"),
	// @IsColor("white")) do not compile against MIT annotations.
	// Rewrite them in place with a warning, so a project
	// migrated by an older Aixfy builds instead of failing in
	// javac (LabelView, 2026-12-23).
	if notes, err := utils.RewriteFastStyleAnnotationsInTree(bc.fs.SrcDir()); err == nil {
		for _, n := range notes {
			bc.lgr.Warn(n + " (Fast annotation style, rewritten so the project builds)")
		}
	}
	// The author's own ProGuard rules fail fast here, before the
	// whole compile+merge runs: a typo in src/proguard-rules.pro
	// used to surface only as a raw shrinker error at the end of
	// the build, with no pointer at the author's file. A missing
	// file is normal; an unreadable one fails loudly later in
	// gatherProguardRules instead.
	if content, err := os.ReadFile(filepath.Join(bc.fs.SrcDir(), "proguard-rules.pro")); err == nil {
		// Known Fast-template typos are corrected automatically
		// (gatherProguardRules applies the same fix to the rules
		// the shrinker sees) — a migrated project must not stop
		// in Prepare over a typo its old tool shipped.
		fixed, notes := utils.FixProguardRuleTypos(string(content))
		for _, n := range notes {
			bc.lgr.Warn("src/proguard-rules.pro " + n + " (known Fast template typo, corrected for this build)")
		}
		if err := validateProguardRules(fixed, filepath.Join(bc.fs.SrcDir(), "proguard-rules.pro")); err != nil {
			bc.lgr.Err(err.Error())
			return true
		}
	}
	// The analyzer resolves OptionList enums from dependency jars,
	// and the jars it must see are the resolved compile classpath
	// — the same list javac gets. build.go used to hand that list
	// to the annotation processor only as the javac child-process
	// env (AIXFY_DEPENDENCY_CLASSPATH), which the analyzer — running
	// before compilation, in this process — never saw, so a dep-jar
	// enum was rejected as "cannot be a block" unless the user had
	// exported the variable in their shell. Compute the classpath
	// here and pass it in directly instead. On error the analyzer
	// falls back to deps/ plus the env var, and compile() fails
	// loudly with the real error right after. The warn callback
	// is bc.warnOnce, not a Dbg closure: the stdlib warnings (a
	// provided kotlin-stdlib being dropped, compiler/stdlib
	// version skew) must reach the console and the warnings
	// recap, and warnOnce dedups by message so the later
	// buildCompileClasspath call never prints them twice.
	depClasspath, cpErr := bc.compileClasspath(cfg)
	bc.profile("pre-compile classpath", preCheckT0)
	// Memoize for compile(): the boxes do not change between the
	// checks and the compile, so buildCompileClasspath reuses
	// this instead of resolving the same classpath a second time.
	bc.compileClasspathCache, bc.compileClasspathCacheErr, bc.compileClasspathCacheOK = depClasspath, cpErr, true
	// Start the javac daemon now, while the analyzer and the
	// manifest merge still have to run, instead of in compile()
	// after them: the classpath is already resolved and cached
	// here. The one case
	// where this list is not final is the on-demand stdlib
	// fetch in buildCompileClasspath — a Java project whose
	// classpath carries no stdlib yet — so only prefetch when
	// the list cannot change (Kotlin project, or a stdlib is
	// already on it); compile()'s prefetch covers the rest.
	if cpErr == nil && (cfg.Kotlin.Enabled || classpathHasKotlinStdlib(depClasspath)) &&
		!bc.compileCacheHitPredicted(cfg, depClasspath) {
		bc.prefetchJavacDaemon(depClasspath)
	}
	if cpErr != nil {
		bc.lgr.Dbg(fmt.Sprintf("Could not compute the dependency classpath for the source checks (%v); checking deps/ only.", cpErr))
		depClasspath = nil
	}
	analyzeT0 := time.Now()
	diags := analyzer.AnalyzeSources(bc.fs, cfg, fp, depClasspath)
	bc.profile("pre-compile analyze", analyzeT0)
	return bc.printDiagnostics(diags)
}

func (bc *BuildCommand) printDiagnostics(diagnostics []analyzer.Diagnostic) bool {
	hasErrors := false
	for i, diag := range diagnostics {
		if diag.Level == "ERROR" {
			hasErrors = true
		}

		// Configure level prefix with colors
		var prefix string
		if diag.Level == "ERROR" {
			prefix = "  " + color.RedString("✗") + " "
		} else {
			prefix = "  " + color.YellowString("⚠") + " "
		}

		// Format header message: [Rule Name] Message
		ruleStr := ""
		if diag.Rule != "" {
			ruleStr = color.New(color.Bold, color.FgCyan).Sprintf("[%s] ", diag.Rule)
		}
		bc.lgr.Log(ruleStr+diag.Message, prefix)

		// Print file location if available
		if diag.File != "" {
			label := color.New(color.FgHiBlack).Sprint("Location  ")
			fileStr := color.New(color.FgWhite).Sprint(diag.File)
			bc.lgr.Log(label+fileStr, "    ")
		}

		// Print helpful fix suggestions if available
		if diag.Suggestion != "" {
			label := color.New(color.FgHiBlack).Sprint("Fix       ")
			sugStr := color.GreenString(diag.Suggestion)
			bc.lgr.Log(label+sugStr, "    ")
		}

		// Print empty spacing line between multiple issues for clean styling
		if i < len(diagnostics)-1 {
			bc.lgr.Log("")
		}
	}
	return hasErrors
}

// joinIDERefresh joins the overlapped IDE refresh (when the
// auto-sync deferred one), replays its captured log lines in
// order — warnings through warnOnce, so a fact the build
// already warned about inline while the refresh ran still
// warns once in total — and returns its error. Idempotent:
// later calls return nil without replaying again.
func (bc *BuildCommand) joinIDERefresh() error {
	if bc.ideJob == nil || bc.ideReplayed {
		return nil
	}
	bc.ideReplayed = true
	res := bc.ideJob.join()
	bc.profileDur("ide refresh (parallel)", res.took)
	for _, line := range res.lines {
		if line.level == "info" {
			bc.lgr.Info(line.msg)
		} else {
			bc.warnOnce(line.msg)
		}
	}
	return res.err
}

func (bc *BuildCommand) catchAndStop(err error) {
	// The overlapped IDE refresh must not outlive the failed
	// build: join and
	// replay it here, where every compile/processing failure
	// already funnels. Its own failure only warns — the build
	// error being reported is the one that matters.
	if ierr := bc.joinIDERefresh(); ierr != nil {
		bc.lgr.Warn(fmt.Sprintf("IDE file refresh also failed: %v", ierr))
	}
	// The raw error used to be logged only at Dbg level, so a failing
	// build showed nothing useful without -v: the summary below only
	// covers parsed compiler errors, and a failure with no parsed
	// errors (missing manifest, missing JDK, a failed later step)
	// printed just a hint — or nothing at all. When there are no
	// parsed errors the raw error is the only explanation, so print
	// it at error level by default. The Dbg line stays: with -v the
	// raw error still shows as extra detail even when the parsed
	// summary already covers it.
	if err != nil && err.Error() != "" {
		bc.lgr.Dbg(err.Error())
	}
	// If the compiler reported errors, show a clean summary — file, line,
	// message and a hint on how to fix each one — instead of only pointing
	// at the raw log above.
	if bc.diag != nil && bc.diag.HasErrors() {
		errs := bc.diag.Errors()
		bc.lgr.Log("")
		bc.lgr.Log(color.RedString("✗") + " " + color.New(color.Bold).Sprint("What went wrong"))
		shown := errs
		if len(shown) > 5 {
			shown = shown[:5]
		}
		for _, d := range shown {
			bc.lgr.Log("  " + diagnostics.Format(d))
		}
		if len(errs) > 5 {
			bc.lgr.Log(fmt.Sprintf("  … and %d more %s — see the full log above.", len(errs)-5, pluralize(len(errs)-5, "error", "errors")))
		}
	} else if err != nil {
		// No parsed compiler errors: show the error itself, not just
		// a hint about it. A bare "exit status 1" from javac never
		// reaches here (the summary above covers it); this is for
		// failures whose only message is the error — a missing file,
		// a failed tool step, a bad path.
		bc.lgr.Err(err.Error())
		// No parsed compiler errors: try to explain the raw error itself
		// (e.g. a missing JDK).
		if hint := diagnostics.HintForError(err); hint != "" {
			bc.lgr.Log("")
			bc.lgr.Log("  " + color.GreenString("→") + " " + hint)
		}
	}
	bc.lgr.StopTask(false)
	bc.logFinalLine(false)
}

// logWarningsRecap prints every warning of the build in one place
// at the end — the compiler warnings the diagnostics collector
// gathered plus every tool warning the logger recorded — merged
// and deduped by exact text, capped at 5 shown with a count for
// the rest, mirroring the "What went wrong" block. A build with
// no warnings prints nothing. The two sources can overlap (a
// compiler warning also reaches the logger as a ParseAndLog line,
// but those lines are not recorded — see Logger.warned), so the
// dedup is a backstop, not the mechanism.
func (bc *BuildCommand) logWarningsRecap() {
	if bc.lgr == nil {
		return
	}
	var warns []string
	seen := make(map[string]bool)
	add := func(s string) {
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		warns = append(warns, s)
	}
	if bc.diag != nil {
		for _, d := range bc.diag.Warnings() {
			add(diagnostics.Format(d))
		}
	}
	for _, w := range bc.lgr.Warnings() {
		add(w)
	}
	if len(warns) == 0 {
		return
	}
	bc.lgr.Log("")
	bc.lgr.Log(color.YellowString("⚠") + " " + color.New(color.Bold).Sprint(
		fmt.Sprintf("%d %s", len(warns), pluralize(len(warns), "warning", "warnings"))))
	shown := warns
	if len(shown) > 5 {
		shown = shown[:5]
	}
	for _, w := range shown {
		// One short line each: the full warning already printed
		// inline, so the recap only needs to remind, not repeat
		// a multi-line block or a 500-character line whole.
		line, _, _ := strings.Cut(w, "\n")
		if r := []rune(line); len(r) > 140 {
			line = string(r[:139]) + "…"
		}
		bc.lgr.Log("  " + color.New(color.FgHiBlack).Sprint("·") + " " + line)
	}
	if len(warns) > 5 {
		bc.lgr.Log(fmt.Sprintf("    … and %d more — see the full log above.", len(warns)-5))
	}
}

// logFinalLine is the build's closing block: the warnings
// recap, then a rule, the verdict with the total time, and the
// aligned facts under it — where the .aix landed and which
// steps were slowest. Same shape on success and failure, so
// the eye always lands in the same place:
//
//	────────────────────────────────────────────────────────
//	✓ Build successful in 3.16s
//	  Output    out/com.example.test-v1.0.aix (22.8 KB)
//	  Slowest   r8 1.50s · kotlin 0.90s
//	────────────────────────────────────────────────────────
func (bc *BuildCommand) logFinalLine(success bool) {
	elapsed := time.Since(bc.stopwatch).Seconds()
	timeStr := fmt.Sprintf("%.2fs", elapsed)

	// Warnings at a glance: every warning of the build, in one
	// place at the end, so none of them is lost in the
	// scrollback — the compiler warnings the collector gathered
	// plus every tool warning the build printed inline (a dead
	// keep rule, a >4 MB .aix, a deprecated flag, ...). Folded
	// shrinker notes (duplicate classes, Kotlin-metadata
	// verification) are not warnings and live in the debug-only
	// shrinker summary instead, so they never appear here. A
	// failed build recaps its warnings too: they were lost in
	// the scrollback exactly when the author most needs them.
	bc.logWarningsRecap()

	bc.lgr.Log("")
	bc.lgr.Rule()
	if success {
		bc.lgr.Log(color.GreenString("✓") + " " +
			color.New(color.Bold).Sprint("Build successful") +
			color.New(color.FgHiBlack).Sprint(" in "+timeStr))

		sizeStr := ""
		if bc.outputAix != "" {
			if info, err := os.Stat(bc.outputAix); err == nil {
				bytes := info.Size()
				if bytes > 1024*1024 {
					sizeStr = fmt.Sprintf(" (%.2f MB)", float64(bytes)/(1024*1024))
				} else {
					sizeStr = fmt.Sprintf(" (%.1f KB)", float64(bytes)/1024)
				}
			}
		}
		relPath, _ := filepath.Rel(bc.fs.Cwd, bc.outputAix)
		if relPath == "" {
			relPath = "out/*.aix"
		}
		bc.lgr.Log("  " + color.New(color.FgHiBlack).Sprint("Output    ") +
			color.BlueString(relPath) + color.New(color.FgHiBlack).Sprint(sizeStr))

		// Where the time went: the slowest steps, so the author
		// sees at a glance what a build actually cost — the
		// profile lines stay debug-only, this one line is the
		// summary.
		if breakdown := bc.profileBreakdown(); breakdown != "" {
			bc.lgr.Log("  " + color.New(color.FgHiBlack).Sprint("Slowest   ") + breakdown)
		}
	} else {
		bc.lgr.Log(color.RedString("✗") + " " +
			color.New(color.Bold).Sprint("Build failed") +
			color.New(color.FgHiBlack).Sprint(" in "+timeStr))
		if bc.diag != nil && bc.diag.HasErrors() {
			bc.lgr.Log("  Fix the error above, then build again.")
		} else {
			bc.lgr.Log("  Check the error above, then build again.")
		}
	}
	bc.lgr.Rule()
}

// fingerprintToolchainVersions resolves the native/AIDL
// toolchain versions the fingerprint records (D-P2-3, R2-B5),
// discovering only what this project can actually use: the
// NDK/CMake/strip discovery (env probes, SDK directory
// listings, PATH lookups, version probes) runs only for a
// project with a `native:` key or a cpp/CMakeLists.txt, and
// the aidl build-tools lookup only when src/ holds an .aidl
// file. Every other build — the common case, including every
// fingerprint-skip repeat — used to pay all of it for versions
// that cannot change its .aix: no native config means no .so
// is compiled or stripped (copyNativeLibs returns early), and
// no .aidl file means the aidl tool never runs. For projects
// that do use them the discovered versions are exactly the
// ones the ungated discovery produced, so their fingerprints
// are unchanged; a non-native project's fingerprint changes
// once (the unused versions drop out) and then skips as
// before.
func (bc *BuildCommand) fingerprintToolchainVersions(cfg *config.Config) (ndkVersion, cmakeVersion, stripVersion, aidlVersion string) {
	_, cppErr := os.Stat(filepath.Join(bc.fs.Cwd, "cpp", "CMakeLists.txt"))
	if cfg.Native != nil || cppErr == nil {
		// On-device direct compile: the bundled toolchain's
		// identity stands in for the NDK/CMake/strip versions,
		// so a toolchain update rebuilds native code. No version
		// probes spawn (the renamed binaries need their closure
		// on LD_LIBRARY_PATH, and the identity already covers
		// their content).
		if tc, present, err := appNativeToolchain(); err == nil && present {
			ndkVersion = tc.fingerprintID()
			stripVersion = ndkVersion
			if hasAidlSources(bc.fs.SrcDir()) {
				aidlVersion = aidlToolVersion(bc.fs)
			}
			return ndkVersion, cmakeVersion, stripVersion, aidlVersion
		}
		ndkPath := ""
		if cfg.Native != nil {
			ndkPath = cfg.Native.NdkPath
		}
		ndkDir, version := findNDKWithPath(ndkPath)
		ndkVersion = version
		cmakeVersion = bc.cachedToolVersion(findCMake(ndkDir))
		stripVersion = bc.cachedToolVersion(findStripToolInNDK(ndkDir))
	}
	if hasAidlSources(bc.fs.SrcDir()) {
		aidlVersion = aidlToolVersion(bc.fs)
	}
	return ndkVersion, cmakeVersion, stripVersion, aidlVersion
}

// hasAidlSources reports whether src/ holds an .aidl file,
// using the same sourcewalk the compiler's source listing
// uses (symlinked dirs followed once) so the fingerprint gate
// can never disagree with compile() about whether aidl runs.
// A walk error reports true: discover conservatively, like
// the fingerprint's own source probes.
func hasAidlSources(srcDir string) bool {
	found := false
	err := sourcewalk.WalkSources(srcDir, func(logicalPath string) error {
		if strings.EqualFold(filepath.Ext(logicalPath), ".aidl") {
			found = true
			return errAidlFound
		}
		return nil
	})
	if err != nil && !errors.Is(err, errAidlFound) {
		return true
	}
	return found
}

var errAidlFound = errors.New("aidl source found")

// cachedToolVersion is the free cachedToolVersion through this
// build's shared fingerprint cache (see FingerprintMemo): the
// probe cache no longer loads+saves fingerprint-cache.json
// around itself. Outside Run (no memo) it falls back to the
// free function.
func (bc *BuildCommand) cachedToolVersion(path string) string {
	if path == "" {
		return ""
	}
	if bc.fpMemo == nil {
		return cachedToolVersion(bc.fs, path)
	}
	v, _ := bc.fpMemo.CachedProbe(bc.fs, "tool-version:"+path, path, func() (string, bool) {
		out := toolVersion(path)
		return out, out != ""
	})
	return v
}

// fileHashCache returns the hash view over this build's shared
// fingerprint cache for the R8/strip/trim cache keys: they
// used to each re-parse fingerprint-cache.json
// (LoadFileHashCache) although the fingerprint pass had just
// loaded and populated it. Outside Run (no memo — tests, other
// commands) it loads a private copy as before.
func (bc *BuildCommand) fileHashCache() *buildstate.FileHashCache {
	if bc.fpMemo == nil {
		return buildstate.LoadFileHashCache(bc.fs)
	}
	return bc.fpMemo.FileHashCache(bc.fs)
}

func (bc *BuildCommand) mergeManifests(cfg *config.Config) error {
	return mergeProjectManifestsResolved(bc.fs, cfg, func() ([]resolver.Artifact, error) {
		return bc.extensionDependencies(cfg, false, false, true)
	}, func(msg string) { bc.lgr.Dbg(msg) }, func(msg string) { bc.lgr.Warn(msg) })
}

// listSourceFiles collects the .java/.kt/.aidl/.xtend sources under
// srcDir, via the shared sourcewalk.WalkSources (pkg/sourcewalk) —
// the same walk the pre-compile analyzer uses, so the compiler and
// the analyzer can never disagree about which files exist or which
// path names them. See sourcewalk for the rules: symlinked dirs are
// followed once per resolved target, files are reported by logical
// path, symlinked files are deduped by resolved path with the real
// file preferred over a link (B8R10-01).
func listSourceFiles(srcDir string) (javaFiles, ktFiles, aidlFiles, xtendFiles []string, err error) {
	err = sourcewalk.WalkSources(srcDir, func(logicalPath string) error {
		// Case-insensitive: a Foo.JAVA / Foo.KT file must compile
		// (or fail loudly in javac) — never be silently skipped
		// on case-insensitive filesystems.
		switch strings.ToLower(filepath.Ext(logicalPath)) {
		case ".java":
			javaFiles = append(javaFiles, logicalPath)
		case ".kt":
			ktFiles = append(ktFiles, logicalPath)
		case ".aidl":
			aidlFiles = append(aidlFiles, logicalPath)
		case ".xtend":
			xtendFiles = append(xtendFiles, logicalPath)
		}
		return nil
	})
	return javaFiles, ktFiles, aidlFiles, xtendFiles, err
}

func (bc *BuildCommand) compile(cfg *config.Config) error {
	// Fresh collector for this build: every compiler line is parsed so a
	// failure can show a clean error summary (see catchAndStop).
	bc.diag = diagnostics.NewCollector()

	// The annotation processor writes components.json into the raw build
	// dir and creates it with a single-level mkdir, which fails when the
	// parent .aixfy/build does not exist yet (fresh project). Make sure the
	// whole build layout exists before compiling anything.
	if err := os.MkdirAll(bc.fs.BuildRawDir(), 0755); err != nil {
		return fmt.Errorf("failed to create build raw dir: %w", err)
	}

	// Stale .class files from a previous build (e.g. a deleted source
	// file) must not survive into the new build: clear the classes,
	// kapt and AIDL/Xtend-gen dirs first, then recreate them.
	for _, dir := range []string{bc.fs.BuildClassesDir(), bc.fs.BuildKaptDir(), bc.fs.BuildGenAidlDir(), bc.fs.BuildGenXtendDir()} {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("failed to clean build dir %s: %w", dir, err)
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("failed to create build dir %s: %w", dir, err)
		}
	}

	var javaFiles, ktFiles, aidlFiles, xtendFiles []string
	javaFiles, ktFiles, aidlFiles, xtendFiles, walkErr := listSourceFiles(bc.fs.SrcDir())
	if walkErr != nil {
		return fmt.Errorf("failed to list sources in %s: %w", bc.fs.SrcDir(), walkErr)
	}

	// R2-B4: keepKotlin must reflect the sources actually compiled,
	// not just the config. compile() compiles .kt files whenever
	// they exist — even with no `kotlin:` key in aixfy.yml — but
	// keepKotlin was set only from --kt / cfg.Kotlin.Enabled, so a
	// no-key project shipped with its own .kotlin_module dropped
	// from sources.jar and the merge, and its @Metadata stripped by
	// the shrinkers. The A-P2-1 flip below only inspects
	// dependency jars, never the project's own sources, so it could
	// not save the extension's own module either. Flip it here, so
	// every downstream gate (sources jar, merge, metadata strip,
	// R8/ProGuard rules) sees the .kt sources that are about to be
	// compiled.
	if len(ktFiles) > 0 {
		bc.keepKotlin = true
	}

	// A .xtend file without `xtend: true` fails here, loudly,
	// instead of being silently skipped (the compiler is only
	// fetched by `aixfy sync` when the flag is on, so compiling
	// without it would die confusingly later).
	if len(xtendFiles) > 0 && !cfg.Xtend {
		return fmt.Errorf("found %d .xtend file(s) in %s but `xtend: true` is not set in aixfy.yml — set it (and run `aixfy sync` once to fetch the Xtend compiler), or remove the .xtend files", len(xtendFiles), bc.fs.SrcDir())
	}

	fileCount := len(javaFiles) + len(ktFiles) + len(xtendFiles) + len(aidlFiles)
	if fileCount == 0 {
		return fmt.Errorf("no source files found in %s", bc.fs.SrcDir())
	}
	bc.lgr.Info(fmt.Sprintf("%d source %s", fileCount, pluralize(fileCount, "file", "files")))

	compileClasspath, err := bc.buildCompileClasspath(cfg)
	if err != nil {
		return err
	}

	// Compile-output content cache (M1, compile_cache.go): the
	// whole compile stage is a pure function of the sources,
	// the classpath in order, the compiler/processor jars, the
	// JDK and the flag/config slice — when a previous build
	// (this project before an edit-revert, another branch, a
	// fresh copy/clone) already compiled exactly these inputs,
	// restore its classes/stubs/generated sources/metadata
	// instead of re-running every compiler JVM. A key that
	// cannot be computed, and any cache failure, compile
	// uncached exactly as before. The check sits after the
	// classpath resolution (the key hashes it) and before the
	// javac-daemon prefetch, so a hit starts no daemon.
	srcs := compileCacheSources{java: javaFiles, kt: ktFiles, aidl: aidlFiles, xtend: xtendFiles}
	keyT0 := time.Now()
	var cacheKey string
	var cacheKeyErr error
	if bc.compileCacheKeyMemo != "" && slices.Equal(bc.compileCacheKeyMemoClasspath, compileClasspath) {
		cacheKey = bc.compileCacheKeyMemo
	} else {
		cacheKey, cacheKeyErr = bc.computeCompileCacheKey(cfg, compileClasspath, srcs, bc.keepKotlin)
	}
	bc.profile("compile cache key", keyT0)
	if cacheKeyErr != nil {
		bc.lgr.Dbg(fmt.Sprintf("Compile cache disabled for this build: %v", cacheKeyErr))
	} else if bc.tryCompileCacheHit(cacheKey) {
		bc.regenerateCompileArgsFiles(cfg, compileClasspath, srcs)
		return nil
	} else {
		// A failed restore may have written part of the
		// bundle into the dirs cleaned above: clean them
		// again so the real compile starts from the same
		// empty state it always did.
		for _, dir := range []string{bc.fs.BuildClassesDir(), bc.fs.BuildKaptDir(), bc.fs.BuildGenAidlDir(), bc.fs.BuildGenXtendDir()} {
			if err := os.RemoveAll(dir); err != nil {
				return fmt.Errorf("failed to clean build dir %s: %w", dir, err)
			}
			if err := os.MkdirAll(dir, 0755); err != nil {
				return fmt.Errorf("failed to create build dir %s: %w", dir, err)
			}
		}
		// The processor outputs a partial restore may have
		// staged must not survive either: a real compile
		// rewrites both metadata files, but the icon tree is
		// only ever added to.
		os.RemoveAll(filepath.Join(bc.fs.BuildRawDir(), "aiwebres"))
	}

	// Start the javac daemon in the background: it warms
	// overlapped with the Xtend/Kotlin compile below
	// instead of the first javac pass queueing behind its
	// warmup (see daemon_prefetch.go).
	bc.prefetchJavacDaemon(compileClasspath)

	// Capture the compiler log lines for the cache entry this
	// compile stores on success, so a later hit replays the
	// same warnings. Only on a cacheable build.
	var capturedLogLines []string
	if cacheKeyErr == nil {
		bc.compileLogCapture = &capturedLogLines
		defer func() { bc.compileLogCapture = nil }()
	}

	// AIDL first: the generated Java joins javaFiles below, so it
	// goes through both javac passes (pre-compile + processor)
	// exactly like a hand-written .java file. A missing `aidl`
	// tool or a bad .aidl file fails here, loudly, before any
	// compilation starts.
	if len(aidlFiles) > 0 {
		aidlT0 := time.Now()
		generated, err := bc.compileAidlFiles(aidlFiles)
		if err != nil {
			return err
		}
		bc.profile("aidl", aidlT0)
		bc.lgr.Info(fmt.Sprintf("AIDL generated %d %s in %s", len(generated), pluralize(len(generated), "file", "files"), time.Since(aidlT0).Round(time.Millisecond)))
		javaFiles = append(javaFiles, generated...)
	}

	// Xtend runs on the compile classpath (the batch compiler needs
	// android.jar, the runtime jars and the two Xtend runtime
	// libraries on its project classpath), and its generated Java
	// joins javaFiles for the javac passes below.
	if len(xtendFiles) > 0 {
		xtendT0 := time.Now()
		generated, err := bc.compileXtendFiles(cfg, xtendFiles, compileClasspath)
		if err != nil {
			return err
		}
		xtendLabel := "xtend"
		if bc.xtendDaemonServed {
			xtendLabel = "xtend (daemon)"
		}
		bc.profile(xtendLabel, xtendT0)
		bc.lgr.Info(fmt.Sprintf("Xtend compiled %d %s in %s", len(xtendFiles), pluralize(len(xtendFiles), "file", "files"), time.Since(xtendT0).Round(time.Millisecond)))
		javaFiles = append(javaFiles, generated...)
	}

	if len(ktFiles) > 0 {
		ktT0 := time.Now()
		if err := bc.compileKtFiles(cfg, compileClasspath, cfg.Kotlin.CompilerVersion, ktFiles); err != nil {
			return err
		}
		kotlinLabel := "kotlin"
		if bc.kotlinDaemonServed {
			kotlinLabel = "kotlin (daemon)"
		}
		bc.profile(kotlinLabel, ktT0)
		bc.lgr.Info(fmt.Sprintf("Kotlin compiled %d %s in %s", len(ktFiles), pluralize(len(ktFiles), "file", "files"), time.Since(ktT0).Round(time.Millisecond)))
	}

	// The Java pre-pass, then the annotation processor exactly
	// once over the Java sources plus the kapt stubs — see
	// runProcessorPass. It must run after both compiles, never
	// inside kapt and never as a second full javac pass over the
	// Java files alone. When no warm daemon may serve the passes
	// (desktop default), both run sequentially in one cold JVM
	// (javac_oneshot.go) — still two separate logical passes.
	if err := bc.compileJavaAndProcessor(cfg, compileClasspath, javaFiles); err != nil {
		return err
	}

	if cacheKeyErr == nil {
		bc.storeCompileCacheResult(cacheKey, capturedLogLines)
	}
	return nil
}

// checkJavaVersionR8 is the fail-fast gate for `java_version: 21`:
// the old bundled R8 3.3.75 rejected Java 21 class files ("Unsupported
// class file major version 65"), so a 21 build with that R8 could only
// die in D8 after a full compile. Probe the R8 the build would
// actually use (`R8 --version` prints "R8 3.3.75 (build …)" or
// "R8 9.5.33 (…)", the bundled version since the second-pass round) and refuse 21
// while the major version is below 8. Probing the real jar means the
// gate opens by itself the day the bundled R8 is upgraded — no version
// constant to update — and closes again if the jar is ever downgraded.
// Anything else (21 with a new R8, or 11/17) returns nil. A probe
// that cannot run at all only warns: D8 will still fail loudly
// below with its own error, so a broken probe must never block a
// build that might have worked.
func (bc *BuildCommand) checkJavaVersionR8(cfg *config.Config) error {
	if cfg.JavaRelease() != 21 {
		return nil
	}
	r8Jar, err := bc.lib.R8Jar()
	if err != nil {
		return err
	}
	// The probe is capped at a minute: R8 --version should answer
	// in seconds, and the ProcessRunner default (30 minutes) would
	// stall the build on a hung JVM.
	pr := &utils.ProcessRunner{Timeout: time.Minute}
	outStr, err := pr.RunOutput(bc.javaExe(), []string{"-cp", r8Jar, "com.android.tools.r8.R8", "--version"}, nil)
	if err != nil {
		bc.lgr.Warn(fmt.Sprintf("Could not check the bundled R8 version (%v); java_version: 21 needs R8 8.x or newer to dex — the build will fail at the D8 step if this R8 is too old.", err))
		return nil
	}
	ver := strings.TrimSpace(outStr)
	if !strings.HasPrefix(ver, "R8 ") {
		return nil
	}
	rest := strings.TrimPrefix(ver, "R8 ")
	majorStr, _, _ := strings.Cut(rest, ".")
	major, err := strconv.Atoi(majorStr)
	if err != nil {
		return nil
	}
	if major < 8 {
		return fmt.Errorf("java_version: 21 needs R8 8.x or newer to dex, but the bundled R8 is %s (it rejects Java 21 class files with \"Unsupported class file major version 65\"); use java_version: 17", strings.Fields(rest)[0])
	}
	return nil
}

// javaLangArgs returns the javac language-level flags for the
// project's java_version: the 1.8 default keeps the historical
// -source/-target pair (byte-identical output), while an opt-in
// 11/17/21 uses --release, which also pins the bootclasspath to
// that release (compiling against a newer JDK's APIs without
// --release would silently let the extension use APIs the device
// does not have).
func (bc *BuildCommand) javaLangArgs(cfg *config.Config) []string {
	if cfg.JavaRelease() == 8 {
		// Java 8 (the default): -source 1.8 -target 1.8 -Xlint:-options.
		// --release 8 was tried first and REVERTED: it compiles against
		// the Java 8 platform (ct.sym), which hides Java 9+ APIs such as
		// List.of and java.time — but extensions legitimately use those
		// (the DesugarTest fixture does) and rely on D8/R8 desugaring
		// them for older devices. With --release 8 that fixture fails
		// with "cannot find symbol". The old flags compile against the
		// host JDK's classes instead, which is what desugar needs.
		// -Xlint:-options silences all four [options] warnings the old
		// flags emit on every build (bootstrap class path not set;
		// source/target 8 obsolete; the -Xlint:-options hint itself).
		// No -bootclasspath is set: modern JDKs have no rt.jar to
		// point it at, and pointing it at android.jar would change
		// which APIs resolve. The produced classes are still Java 8
		// bytecode (major 52). (The logLine bootstrap-warning folding
		// below stays as a backstop for any javac that still gets
		// -source 8.)
		return []string{"-source", "1.8", "-target", "1.8", "-Xlint:-options"}
	}
	return []string{"--release", strconv.Itoa(cfg.JavaRelease())}
}

// fastJVMArgs are the JVM flags for short-lived compiler JVMs
// (D8, kotlinc, Xtend, desugarer, strip tool, deannotate,
// obfuscate-strings, relocator): -XX:TieredStopAtLevel=1 stops the
// JIT at C1. A compiler JVM never runs long enough for C2 to pay
// back, and the flag roughly halves a cold javac (measured on the
// sandbox: the pre-pass went 1.66s -> 0.80s). R8/ProGuard are
// long-lived but get the flag too: on a CPU-starved machine C2's
// compiler threads steal cores from the shrinker's own worker
// threads, and the capped JIT is ~2x faster (AdMob R8: ~65s ->
// ~32s, byte-identical output; D8: 22s -> 8s). See r8JavaArgs /
// proguardJavaArgs. The flag applies on Android too: the
// jvm-runner passes `-XX:` options through to the JVM as JNI
// options (is_jvm_option in aixfy-jvm-runner/jvm_runner.c), so a
// `java` invocation on the phone gets C1-only exactly like on
// desktop. Only the -J javac form is Android-blocked (see
// fastJavacArgs): in javac mode the runner translates the call
// into com.sun.tools.javac.Main, and a -J flag would reach Main
// as a javac argument.
//
// -XX:+UseSerialGC rides along (2026-12-13, item F): these JVMs
// are short-lived or serve short compiles on few cores, so G1's
// concurrent GC threads steal CPU exactly like C2's did, and G1
// keeps the heap it grew committed — the Kotlin daemon sat at
// 680-870 MB RSS after a few builds, 401 MB with SerialGC;
// javac/D8 daemons ~15% smaller. Measured sandbox A/B/A:
// cold Kotlin compile 20.0-22.0s -> 18.8s, cold AdMob R8 shrink
// 23.7-26.0s -> 22.4-22.9s (byte-identical output), Xtend/javac/
// D8 cold and warm phases unchanged within noise. No heap cap
// (-Xmx/-Xms) is set: Xms256m only raised RSS, and an Xmx cap
// risks OOM on a big project for no measured speed win — the
// daemon OOM path falls back cold, but a cold spawn has no such
// net. The flag is an -XX option, so the Android jvm-runner
// passes it through like the Tiered cap.
func fastJVMArgs() []string {
	return []string{"-XX:TieredStopAtLevel=1", "-XX:+UseSerialGC"}
}

// r8JavaArgs builds the `java` argv for the R8 shrinker run:
// the capped-JIT flags first, then the R8 main class with its
// args file. Extracted so TestShrinkerJavaArgs can pin the flag.
func r8JavaArgs(r8Jar, argsFile string) []string {
	return append(fastJVMArgs(),
		"-cp", r8Jar,
		"com.android.tools.r8.R8",
		argsFileRef(argsFile),
	)
}

// proguardJavaArgs builds the `java` argv for the ProGuard
// shrinker run, same shape as r8JavaArgs. Extracted so
// TestShrinkerJavaArgs can pin the flag.
func proguardJavaArgs(pgJars, libraryJars []string, artJarPath, optimizedJar, tempRulesFile, mappingPath string) []string {
	return append(fastJVMArgs(),
		"-cp", strings.Join(shortPaths(pgJars), getCpSeparator()),
		"proguard.ProGuard",
		"-injars", getShortPath(artJarPath),
		"-outjars", getShortPath(optimizedJar),
		"-libraryjars", strings.Join(shortPaths(libraryJars), getCpSeparator()),
		"-include", getShortPath(tempRulesFile),
		"-printmapping", getShortPath(mappingPath),
	)
}

// fastJavacArgs is fastJVMArgs in the -J form javac takes. Android
// stays excluded: the jvm-runner runs javac in-process as
// com.sun.tools.javac.Main, which would reject the -J form, so no
// flag is added there at all.
func fastJavacArgs() []string {
	return fastJavacArgsForGOOS(runtime.GOOS)
}

// fastJavacArgsForGOOS is fastJavacArgs for a named GOOS.
func fastJavacArgsForGOOS(goos string) []string {
	if goos == "android" {
		return nil
	}
	out := make([]string, 0, len(fastJVMArgs()))
	for _, a := range fastJVMArgs() {
		out = append(out, "-J"+a)
	}
	return out
}

// buildCompileClasspath returns the jars the extension compiles against:
// project dependencies in compile/provided scope, plus the Kotlin runtime
// when the project uses Kotlin. Shared with `aixfy test`, which compiles
// test sources against the same classpath.
func (bc *BuildCommand) buildCompileClasspath(cfg *config.Config) ([]string, error) {
	// Reuse the pre-compile checks' resolution when they already
	// computed it: the boxes are unchanged between the checks
	// and the compile (the sync ran before both), so resolving
	// the same ~106-jar classpath twice is pure waste. The
	// on-demand stdlib fetch below clears the cache before
	// recomputing, so a fetch still yields a fresh classpath.
	var cp []string
	var err error
	if bc.compileClasspathCacheOK {
		cp, err = bc.compileClasspathCache, bc.compileClasspathCacheErr
	} else {
		cp, err = bc.compileClasspath(cfg)
		bc.compileClasspathCache, bc.compileClasspathCacheErr, bc.compileClasspathCacheOK = cp, err, true
	}
	if err != nil {
		return nil, err
	}
	// Fresh-install Java builds (2026-12-09): the Java-only
	// branch in compileClasspathWithDeps appends the stdlib
	// only when KotlinRuntimeJars resolves it, and on a fresh
	// install no box holds it yet — the kotlinc distribution
	// is never shipped, and the merge-time on-demand fetch
	// (mergeKotlinRuntime) never runs for pure-Java projects.
	// So a fresh machine's Java builds warn "unknown enum
	// constant AnnotationRetention.RUNTIME /
	// AnnotationTarget.CLASS" on every build. Fetch the
	// stdlib into the shared build-libs box on demand here,
	// mirroring the merge-time fetch, and recompute the
	// classpath once so javac sees it. Populated installs
	// never reach the fetch (the classpath already carries
	// a stdlib), so the common case costs nothing. A failed
	// fetch (offline, unresolvable) keeps the old behaviour:
	// the warnings return, but the build must NOT fail.
	// (No Android exclusion here any more: the phone's javac
	// classpath takes the bundled stdlib like every other
	// platform — see the Java-only branch for why the old
	// eb22751 exclusion was lifted.)
	if !cfg.Kotlin.Enabled && !classpathHasKotlinStdlib(cp) {
		ktVer := cfg.Kotlin.CompilerVersion
		if ktVer == "" {
			ktVer = utils.DefaultKtVersion
		}
		if ferr := bc.fetchKotlinStdlib(ktVer, cfg); ferr == nil {
			// The fetch changed the box, so the cached
			// classpath is stale: clear it before recomputing
			// and store the fresh one.
			bc.compileClasspathCache, bc.compileClasspathCacheErr, bc.compileClasspathCacheOK = nil, nil, false
			if cp2, err2 := bc.compileClasspath(cfg); err2 == nil {
				cp = cp2
				bc.compileClasspathCache, bc.compileClasspathCacheErr, bc.compileClasspathCacheOK = cp2, nil, true
			}
		} else {
			bc.lgr.Dbg(fmt.Sprintf("On-demand Kotlin stdlib fetch failed: %v", ferr))
		}
	}
	return cp, nil
}

// minSdkOverrideEnv renders --minSdk for the processor env:
// empty when the flag was absent (explicitly unset, so a warm
// daemon never leaks another build's override).
func (bc *BuildCommand) minSdkOverrideEnv() string {
	if bc.minSdkOverride <= 0 {
		return ""
	}
	return fmt.Sprintf("%d", bc.minSdkOverride)
}

// processorEnv is the environment for a child process that runs the
// annotation processor: project root, version, and AIXFY_HOME, plus
// the resolved annotations.jar path (AIXFY_ANNOTATIONS_JAR) so the
// processor's helper classloader finds annotations.jar in a
// non-portable install too, where "$AIXFY_HOME/lib/..." does not
// exist. See AixfyHelper.kt and FileService.AnnotationsJarEnv.
func (bc *BuildCommand) processorEnv() []string {
	return services.AppendAnnotationsJarEnv([]string{
		"AIXFY_PROJECT_ROOT=" + bc.fs.Cwd,
		"AIXFY_VERSION=" + utils.PackageVersion,
		"AIXFY_BUILT_WITH=" + utils.BuiltWithString,
		"AIXFY_HOME=" + bc.fs.AIXFYHomeDir,
		// Build intermediates may be redirected to internal
		// scratch (project on Android shared storage — see
		// FileService.buildScratchDir); the processor must
		// write components.json where the build reads it, not
		// into <project>/.AIXFY/build/raw.
		"AIXFY_BUILD_RAW_DIR=" + bc.fs.BuildRawDir(),
		"AIXFY_BUILD_CLASSES_DIR=" + bc.fs.BuildClassesDir(),
		"AIXFY_MIN_SDK_OVERRIDE=" + bc.minSdkOverrideEnv(),
	}, bc.fs)
}

// prepareJavacPrePass writes the pre-pass args files
// (javac_pre.args + javac.args) and returns the args file and the
// spawn env. Shared by compileJavaFiles and the one-shot
// two-pass spawn (javac_oneshot.go), so both run the identical
// invocation.
func (bc *BuildCommand) prepareJavacPrePass(cfg *config.Config, classpath []string, files []string) (string, []string, error) {
	procClasspath, err := bc.lib.ProcessorJar()
	if err != nil {
		return "", nil, err
	}

	// Java 8 is the floor: -source 1.7 was removed in JDK 20 (JDK 21 minimum
	// is 8), so 1.7 fails on any current JDK. An opt-in java_version
	// switches both passes to --release (see javaLangArgs).
	langArgs := bc.javaLangArgs(cfg)

	env := []string{
		"AIXFY_PROJECT_ROOT=" + bc.fs.Cwd,
		"AIXFY_VERSION=" + utils.PackageVersion,
		"AIXFY_BUILT_WITH=" + utils.BuiltWithString,
		"AIXFY_HOME=" + bc.fs.AIXFYHomeDir,
		"AIXFY_BUILD_RAW_DIR=" + bc.fs.BuildRawDir(),
		"AIXFY_BUILD_CLASSES_DIR=" + bc.fs.BuildClassesDir(),
		"AIXFY_MIN_SDK_OVERRIDE=" + bc.minSdkOverrideEnv(),
		// The jars the extension compiles against, so the processor's
		// helper classloader can also load OptionList enums that come
		// from a dependency instead of the project's own sources.
		"AIXFY_DEPENDENCY_CLASSPATH=" + strings.Join(shortPaths(classpath), getCpSeparator()),
	}
	env = services.AppendAnnotationsJarEnv(env, bc.fs)

	// Pre-compile pass: compile classes without annotation processing so that custom OptionList enums
	// are available in the classloader for the annotation processor in the second pass.
	preArgsList := []string{}
	preArgsList = append(preArgsList, langArgs...)
	preArgsList = append(preArgsList,
		"-encoding", "UTF8",
		"-d", getShortPath(bc.fs.BuildClassesDir()),
		"-cp", strings.Join(shortPaths(append(classpath, procClasspath)), getCpSeparator()),
		"-proc:none",
		"-nowarn",
	)
	// --debug compiles with -g (all debug info: lines, variables,
	// source file), so the classes can actually be debugged.
	if bc.debugBuild {
		preArgsList = append(preArgsList, "-g")
	}
	preArgsList = append(preArgsList, shortPaths(files)...)

	preArgsFile := filepath.Join(bc.fs.BuildFilesDir(), "javac_pre.args")
	if err := writeArgsFile(preArgsFile, preArgsList); err != nil {
		return "", nil, err
	}
	// The pre-compile args are also the javac.args the classpath
	// check reads (see check_classpath.sh): its -cp — the compile
	// classpath plus the processor jar — is exactly what the old
	// second javac pass carried, so the editor include set still
	// matches it. The processor pass writes its own args file
	// (javac_proc.args): its -cp additionally carries the classes
	// dir, which is not an editor library.
	if err := writeArgsFile(bc.fs.JavacArgsFile(), preArgsList); err != nil {
		return "", nil, err
	}
	return preArgsFile, env, nil
}

func (bc *BuildCommand) compileJavaFiles(cfg *config.Config, classpath []string, files []string) error {
	javacT0 := time.Now()
	served := false
	defer func() {
		if !served {
			bc.profile("javac pre-pass", javacT0)
		}
	}()
	preArgsFile, env, err := bc.prepareJavacPrePass(cfg, classpath, files)
	if err != nil {
		return err
	}

	prPre := &utils.ProcessRunner{LogCallback: bc.logLine, SlowNote: "Compiling Java sources with javac"}
	// Warm javac daemon first: a running daemon compiles
	// in-process in ~100ms; when it is unavailable this falls
	// through to the cold spawn below, so a daemon failure never
	// breaks a build. A daemon compile failure (served=true)
	// returns here and is never retried cold. The daemon reads
	// the same pre-pass args file the cold spawn reads.
	if toolsJar, jerr := bc.lib.DaemonToolsJar(); jerr == nil {
		if javaMajor, merr := bc.getJavaMajorVersionE(); merr == nil {
			if s, serr := bc.tryJavacDaemonCompile(toolsJar, javaMajor, classpath, preArgsFile, "javac pre-pass"); s {
				served = true
				return serr
			}
		} else {
			bc.lgr.Dbg(fmt.Sprintf("javac daemon unavailable: cannot determine Java version (%v) — compiling cold", merr))
		}
	} else {
		bc.lgr.Dbg(fmt.Sprintf("javac daemon unavailable: %v — compiling cold", jerr))
	}
	// Token "processor": the processor jar is on this javac's
	// classpath (the -proc:none pre-pass never runs it, but the
	// same JVM shape carries it — one token per spawn, bound to
	// the jar on the classpath).
	return prPre.RunExecutableWithToken(bc.javacExe(), append(fastJavacArgs(), "@"+getShortPath(preArgsFile)), env, jarsecurity.JarIDProcessor)
}

// collectKaptStubs returns every .java stub kapt generated under
// <BuildKaptDir>/stubs, in lexical (walk) order — including
// error/NonExistentClass.java, which kapt writes alongside the real
// stubs and itself compiles. An absent stubs dir (a Java-only
// project, where kapt never ran) yields nil.
func (bc *BuildCommand) collectKaptStubs() ([]string, error) {
	stubsDir := filepath.Join(bc.fs.BuildKaptDir(), "stubs")
	if _, err := os.Stat(stubsDir); err != nil {
		return nil, nil
	}
	var stubs []string
	err := filepath.WalkDir(stubsDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(path), ".java") {
			stubs = append(stubs, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list kapt stubs in %s: %w", stubsDir, err)
	}
	return stubs, nil
}

// runProcessorPass runs the annotation processor exactly once, over
// the Java sources plus the kapt stubs, as a single `javac
// -proc:only` pass. This is the K05 fix (@Options with a
// project-defined Kotlin enum), and it also repairs a pre-existing
// mixed-language bug:
//
//   - K05: kapt runs inside the Kotlin compile, before kotlinc has
//     written any classes, so a processor run inside kapt can never
//     load a project-defined Kotlin enum (OptionListData must load
//     the enum class to call toUnderlyingValue()). Compiling Kotlin
//     first (plain kotlinc, no kapt processing — aptMode=stubs) and
//     then running the processor over the stubs, with the compiled
//     classes on the classpath, lets it load the enum. A Java file
//     referencing a Kotlin enum already worked the same way: the
//     Java processor pass ran after kotlinc's stage 2.
//   - Mixed Java+Kotlin components: the processor's
//     MetadataGenerator OVERWRITES components.json /
//     component_build_infos.json on every invocation, so the old
//     shape — a kapt run writing the Kotlin components, then a
//     second javac pass overwriting the files with the Java-only
//     components — silently dropped the Kotlin components from
//     mixed projects. One combined pass sees every component, in
//     one round, and writes both files once. A third processor run
//     would clobber again, so there must be exactly one.
//
// -cp is the compile classpath plus the classes dir: the Kotlin
// classes kotlinc just wrote (and the Java pre-compile's output)
// must resolve from stubs/Java sources that reference them. javac
// prefers the stub *sources* for a same-FQN type, so the classes
// dir only helps resolve Kotlin types referenced from Java/stubs.
// -d points at a scratch dir: nothing is written there under
// -proc:only.
//
// Residual FIXED 2026-11-27 (was bounded, NOT fixed by the 2026-11-23
// change): a getter-only Kotlin property whose @Options lives only
// on the return type now ships WITH a helper. kapt still drops the
// return-type @Options from the stub and kotlinc still emits no
// RuntimeVisibleTypeAnnotations for it in the class file, but kotlinc
// DOES record the annotation in the compiled class's kotlin.Metadata,
// and the processor recovers the enum from there with JetBrains'
// kotlinx-metadata-jvm 0.9.0 (readLenient + the return type's JVM
// extension annotations — helper/KotlinMetadata.kt, wired through
// HTp/Hlp.tryFrom with Elements). The workarounds in the old comment
// (a setter, or returning the enum type directly) still work, but are
// no longer needed.
// prepareProcessorPass writes the processor-pass args file
// (javac_proc.args) and returns it with the spawn env. An empty
// args file means there is nothing to process (no Java sources
// and no kapt stubs). Shared by runProcessorPass and the
// one-shot two-pass spawn (javac_oneshot.go).
func (bc *BuildCommand) prepareProcessorPass(cfg *config.Config, classpath []string, javaFiles []string) (string, []string, error) {
	procClasspath, err := bc.lib.ProcessorJar()
	if err != nil {
		return "", nil, err
	}
	stubs, err := bc.collectKaptStubs()
	if err != nil {
		return "", nil, err
	}
	files := append(append([]string(nil), javaFiles...), stubs...)
	if len(files) == 0 {
		return "", nil, nil
	}

	// -proc:only writes no classes; point -d at a scratch dir.
	procOnlyDir := filepath.Join(bc.fs.BuildFilesDir(), "proc-only")
	if err := os.MkdirAll(procOnlyDir, 0755); err != nil {
		return "", nil, fmt.Errorf("failed to create processor scratch dir: %w", err)
	}

	langArgs := bc.javaLangArgs(cfg)
	// The same env compileJavaFiles sets (processorEnv plus the
	// dependency classpath for the processor's helper classloader).
	env := append(bc.processorEnv(), "AIXFY_DEPENDENCY_CLASSPATH="+strings.Join(shortPaths(classpath), getCpSeparator()))

	compileCp := append(append([]string(nil), classpath...), bc.fs.BuildClassesDir())
	argsList := []string{}
	argsList = append(argsList, langArgs...)
	argsList = append(argsList,
		"-encoding", "UTF8",
		"-proc:only",
		"-d", getShortPath(procOnlyDir),
		"-cp", strings.Join(shortPaths(compileCp), getCpSeparator()),
		"-processorpath", getShortPath(procClasspath),
		// Name the processor explicitly: without -processor,
		// javac discovers processors by ServiceLoader-scanning
		// every jar on the processorpath AND the compile
		// classpath (~106 jars), opening each one and
		// SHA-verifying the signed ones' manifests — JFR on
		// the warm javac daemon (2026-12-14) showed that scan
		// (ServiceIterator -> JarFile.initializeVerifier ->
		// SignatureFileVerifier) as the single biggest cost
		// inside the processor pass. It also meant any
		// dependency jar carrying a Processor service would
		// run here, writing generated sources into the
		// proc-only scratch dir where nothing ever compiles
		// them — pure cost and failure surface, never a
		// feature. AixfyProcessor is the only processor this
		// pass exists to run.
		"-processor", "com.riaddeveloper.aixfy.annotationprocessor.AixfyProcessor",
	)
	argsList = append(argsList, shortPaths(files)...)

	argsFile := filepath.Join(bc.fs.BuildFilesDir(), "javac_proc.args")
	if err := writeArgsFile(argsFile, argsList); err != nil {
		return "", nil, err
	}
	return argsFile, env, nil
}

func (bc *BuildCommand) runProcessorPass(cfg *config.Config, classpath []string, javaFiles []string) error {
	procT0 := time.Now()
	served := false
	defer func() {
		if !served {
			bc.profile("javac processor pass", procT0)
		}
	}()
	argsFile, env, err := bc.prepareProcessorPass(cfg, classpath, javaFiles)
	if err != nil {
		return err
	}
	if argsFile == "" {
		return nil
	}

	pr := &utils.ProcessRunner{LogCallback: bc.logLine, SlowNote: "Running the annotation processor"}
	// Warm javac daemon first, same contract as the pre-pass:
	// the daemon reads the same processor args file the cold
	// spawn reads, plus the request's env sidecar (see
	// writeJavacEnvSidecar), so the in-daemon processor reads
	// the same AIXFY_* values a cold one would.
	if toolsJar, jerr := bc.lib.DaemonToolsJar(); jerr == nil {
		if javaMajor, merr := bc.getJavaMajorVersionE(); merr == nil {
			if s, serr := bc.tryJavacDaemonCompile(toolsJar, javaMajor, classpath, argsFile, "javac processor pass"); s {
				served = true
				return serr
			}
		} else {
			bc.lgr.Dbg(fmt.Sprintf("javac daemon unavailable: cannot determine Java version (%v) — running the processor cold", merr))
		}
	} else {
		bc.lgr.Dbg(fmt.Sprintf("javac daemon unavailable: %v — running the processor cold", jerr))
	}
	// Token "processor": this is the single javac -proc:only pass
	// that runs the annotation processor.
	return pr.RunExecutableWithToken(bc.javacExe(), append(fastJavacArgs(), "@"+getShortPath(argsFile)), env, jarsecurity.JarIDProcessor)
}

func (bc *BuildCommand) compileKtFiles(cfg *config.Config, classpath []string, ktVer string, files []string) error {
	// Try AixfyC first — our own Kotlin compiler driver.
	// If the AixfyC jar is present (compilers/kotlin-compiler/kotlin-compiler-<version>.jar), use it.
	// Otherwise fall back to the KaptCli path (used before AixfyC was built).
	aixfycCp, err := bc.lib.AixfycClasspath()
	if err == nil && len(aixfycCp) > 0 {
		return bc.compileKtFilesWithAixfyC(cfg, aixfycCp, classpath, ktVer, files)
	}
	if err != nil && !errors.Is(err, services.ErrAixfycAbsent) {
		// The driver is present but an engine jar is missing or
		// failed verification: a broken/tampered install. Fail
		// loudly before any JVM runs — never silently fall back
		// to the stock compiler (docs/jar-security.md).
		return err
	}
	// Fallback: KaptCli (pre-AixfyC path, no driver jar at all)
	return bc.compileKtFilesWithKaptCli(cfg, classpath, ktVer, files)
}

// tryKotlinDaemonCompile attempts one Kotlin compile through
// the daemon (see kotlin_daemon.go), under the
// serve-through-daemon policy (decideCompile): warm serves,
// live-but-not-warm serves as its first compile (or queues
// behind an in-flight warmup), and no daemon means this phase
// spawns one bounded and serves through it — so the first
// build of a session leaves every daemon warm instead of
// racing a post-build warmer on the second. Cold happens
// only when the daemon cannot serve, with the reason shown
// in the log (client.notice). It returns:
//
//	(false, nil): the daemon is disabled or could not serve
//	  — compile cold, exactly like before the daemon. A
//	  daemon that timed out warns loudly first so the user
//	  knows the daemon path did not serve this build — the
//	  build still completes cold.
//	(true, nil): the daemon compiled cleanly.
//	(true, err): the daemon answered and the compile failed —
//	  do NOT retry cold; the compiler's own errors were
//	  already streamed to the log.
func (bc *BuildCommand) tryKotlinDaemonCompile(aixfycCp []string, javaMajor int, argsFile string) (bool, error) {
	if !kotlinDaemonEnabled(bc.noDaemon) {
		return false, nil
	}
	client := newKotlinDaemonClient(bc.fs, bc.logLine, bc.lgr.Dbg, bc.lgr.Debug, bc.javaExe(), javaMajor, aixfycCp)
	client.notice = bc.lgr.Info
	served, err := client.compile(argsFile, bc.detachedDaemonStarter(daemonToolKotlin))
	if !served {
		if err != nil {
			// The daemon timed out (wedged — its handler
			// never answered) and was killed; the cold
			// compile below still runs, so this is a
			// warning, not a failure — but it must be loud:
			// before this fix the same stall showed only
			// the 15s "Still working" heartbeat, forever.
			bc.lgr.Warn(fmt.Sprintf("%v — falling back to a direct compile", err))
		}
		return false, nil
	}
	bc.kotlinDaemonServed = true
	return true, err
}

// compileKtFilesWithAixfyC invokes our custom AixfyC compiler driver.
// AixfyC uses the Kotlin compiler programmatic API with a clean interface we designed.
func (bc *BuildCommand) compileKtFilesWithAixfyC(cfg *config.Config, aixfycCp []string, classpath []string, ktVer string, files []string) error {
	procClasspath, err := bc.lib.ProcessorJar()
	if err != nil {
		return err
	}

	osSep := getCpSeparator()

	// Engine classpath: the signed AixfyC driver jar first, then
	// the unsigned JetBrains engine jars in merge order (the old
	// fat jar's contents, split — see AixfycClasspath).
	engineClasspath := append([]string(nil), aixfycCp...)

	toolsJarPath := ""
	if jh, err := bc.fs.JavaHomeDir(); err == nil {
		tj := filepath.Join(jh, "lib", "tools.jar")
		if _, err := os.Stat(tj); err == nil {
			toolsJarPath = tj
		}
	}
	if toolsJarPath != "" {
		engineClasspath = append(engineClasspath, toolsJarPath)
	}

	// AixfyC arguments — our own clean interface
	aixfycArgs := []string{
		"--out", getShortPath(bc.fs.BuildClassesDir()),
		"--cp", strings.Join(shortPaths(append(classpath, procClasspath)), osSep),
		"--kapt-cp", getShortPath(procClasspath),
		"--kapt-out", getShortPath(bc.fs.BuildKaptDir()),
		"--jvm-target", cfg.JvmTarget(),
		"--kotlin-ver", ktVer,
		"--src",
	}
	aixfycArgs = append(aixfycArgs, shortPaths(files)...)

	argsFile := bc.fs.KotlincArgsFile()
	if err := writeArgsFile(argsFile, aixfycArgs); err != nil {
		return err
	}

	javaArgs := fastJVMArgs()
	javaMajor, err := bc.getJavaMajorVersionE()
	if err != nil {
		return fmt.Errorf("could not determine Java version (needed for --add-opens): %w", err)
	}
	// Warm daemon first: a running daemon compiles in-process
	// in ~1-2s; when it is unavailable this falls through to
	// the cold spawn below, so a daemon failure never breaks a
	// build. A daemon compile failure (served=true) returns
	// here and is never retried cold.
	if served, err := bc.tryKotlinDaemonCompile(aixfycCp, javaMajor, argsFile); served {
		return err
	}
	javaArgs = append(javaArgs, kotlinCompilerAddOpensArgs(javaMajor)...)
	javaArgs = append(javaArgs,
		"-cp", strings.Join(shortPaths(engineClasspath), osSep),
		"com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt",
		"@"+getShortPath(argsFile),
	)

	// The cold compiler JVM gets the same pinned temp dir as the
	// daemon (see kotlinTempDir): without -Djava.io.tmpdir a
	// phone JVM falls back to the Termux JDK's compiled-in
	// /data/data/com.termux/files/usr/tmp, which this app cannot
	// write — the exact failure the Xtend fix (2143062) proved
	// for the Xtend compiler JVM. Resolved here, after the
	// daemon attempt, so a daemon-served build pays nothing.
	tmpDir, err := kotlinTempDir(bc.fs)
	if err != nil {
		return err
	}
	javaArgs = append([]string{"-Djava.io.tmpdir=" + getShortPath(tmpDir)}, javaArgs...)

	pr := &utils.ProcessRunner{LogCallback: bc.logLine, SlowNote: "Compiling Kotlin sources", Timeout: kotlinColdCompileTimeout}
	// Token "kotlin-driver": AixfyC validates it on startup. The
	// processor also runs inside this JVM (via kapt), so the two
	// own jars share one spawn and one token — the Java side must
	// resolve that (driver validates, processor trusts the
	// in-process validation); see docs/jar-security.md.
	if err := pr.RunExecutableWithToken(bc.javaExe(), javaArgs, bc.processorEnv(), jarsecurity.JarIDKotlinDriver); err != nil {
		if utils.IsTimeoutError(err) {
			return fmt.Errorf("Kotlin compile timed out after %s (direct compile, after the daemon path did not serve this build) — the Kotlin phase exceeded its budget; the daemon log is %s", kotlinColdCompileTimeout, kotlinDaemonLogPath(bc.fs))
		}
		return err
	}
	return nil
}

// compileKtFilesWithKaptCli is the fallback compilation path when
// AixfyC (aixfyc.jar) is absent. It drives the plain K2JVMCompiler
// CLI with the kapt3 compiler plugin — the same plugin options
// AixfyC passes programmatically (see KotlinCompiler.kt).
//
// The old implementation invoked KaptCli with -Kapt-mode=compile;
// Kotlin 2.x removed that mode ("KAPT compile mode is not
// supported in Kotlin 2.x"), so the fallback now goes through the
// compiler CLI instead. It also used to compile at the engine
// default language version with no kapt javacArguments, while
// AixfyC pins both from kotlin_version / --jvm-target — the same
// project then compiled differently depending on whether
// aixfyc.jar was present (P2-3). The fallback now applies the
// same pin logic (resolveKotlinLanguageVersion) and encodes the
// same javacArguments (encodeKaptJavacArgs) as AixfyC.
func (bc *BuildCommand) compileKtFilesWithKaptCli(cfg *config.Config, classpath []string, ktVer string, files []string) error {
	// Kapt compiler workaround
	kaptJars, err := bc.lib.KaptJars(ktVer)
	if err != nil || len(kaptJars) == 0 {
		return fmt.Errorf("kapt jar not resolved: %v", err)
	}
	kaptJar := kaptJars[0]

	toolsJarPath := ""
	jh, err := bc.fs.JavaHomeDir()
	if err == nil {
		tj := filepath.Join(jh, "lib", "tools.jar")
		if _, err := os.Stat(tj); err == nil {
			toolsJarPath = tj
		}
	}

	kotlincJars, err := bc.lib.KotlincJars(ktVer)
	if err != nil {
		return err
	}

	// Kotlin 2.4's compiler needs the daemon client and coroutines
	// on its own classpath (KotlinCoreEnvironment references
	// CoroutineScope at startup); the 1.9 embeddable bundled what
	// it needed, 2.4 splits it into separate artifacts. They arrive
	// through the resolver's transitive tree when present — and
	// KotlincJars already walks that tree — so nothing extra is
	// resolved here; a missing one fails loudly below with the
	// ClassNotFoundException naming it.
	javaClasspath := append([]string{}, kotlincJars...)
	javaClasspath = append(javaClasspath, kaptJars...)
	if toolsJarPath != "" {
		javaClasspath = append(javaClasspath, toolsJarPath)
	}

	procClasspath, err := bc.lib.ProcessorJar()
	if err != nil {
		return err
	}

	kaptOut := bc.fs.BuildKaptDir()
	kaptStubs := filepath.Join(kaptOut, "stubs")
	kaptSources := filepath.Join(kaptOut, "sources")
	kaptClasses := filepath.Join(kaptOut, "classes")
	for _, d := range []string{kaptStubs, kaptSources, kaptClasses} {
		if err := os.MkdirAll(d, 0755); err != nil {
			return err
		}
	}

	// Language/API version from the same pin logic AixfyC applies
	// (see resolveKotlinLanguageVersion): without this the
	// fallback always compiled at the engine default (2.4) even
	// for a project pinned to 2.0. A pin newer than the engine is
	// clamped with a warning, exactly as AixfyC does; a 1.x pin
	// fails loudly here (config validation normally catches it
	// first — this is the backstop for a direct call).
	langVer, clamped, err := resolveKotlinLanguageVersion(ktVer, services.KotlinEngineVersion)
	if err != nil {
		return err
	}
	if clamped {
		bc.lgr.Warn(fmt.Sprintf("Requested Kotlin %s is newer than the compiler engine (%s). Compiling with engine version instead.", ktVer, services.KotlinEngineVersion))
	}

	kotlincArgs := []string{
		"-cp", strings.Join(shortPaths(append(classpath, procClasspath)), getCpSeparator()),
		"-Xplugin=" + getShortPath(kaptJar),
		"-P", "plugin:org.jetbrains.kotlin.kapt3:sources=" + getShortPath(kaptSources),
		"-P", "plugin:org.jetbrains.kotlin.kapt3:classes=" + getShortPath(kaptClasses),
		"-P", "plugin:org.jetbrains.kotlin.kapt3:stubs=" + getShortPath(kaptStubs),
		"-P", "plugin:org.jetbrains.kotlin.kapt3:apclasspath=" + getShortPath(procClasspath),
		// Stubs only, not stubsAndApt: kapt generates the stubs and
		// does NOT run the annotation processor — the processor runs
		// afterwards, in the single deferred `javac -proc:only` pass
		// over the Java sources plus these stubs (see
		// runProcessorPass), so it can load project-defined Kotlin
		// enums for @Options (K05). Keep apclasspath: without it
		// the stubs-mode run exits 0 and writes nothing, silently.
		"-P", "plugin:org.jetbrains.kotlin.kapt3:aptMode=stubs",
		"-P", "plugin:org.jetbrains.kotlin.kapt3:correctErrorTypes=true",
		"-P", "plugin:org.jetbrains.kotlin.kapt3:stripMetadata=true",
		"-P", "plugin:org.jetbrains.kotlin.kapt3:useLightAnalysis=true",
		"-no-stdlib",
		"-d", getShortPath(bc.fs.BuildClassesDir()),
		"-jvm-target", cfg.JvmTarget(),
	}
	if langVer != "" {
		kotlincArgs = append(kotlincArgs, "-language-version", langVer, "-api-version", langVer)
	}
	// kapt's javacArguments (source/target level for the stub
	// compile) follow --jvm-target, exactly as AixfyC encodes
	// them — without them kapt warns about the source version
	// and stubs compile at the wrong level.
	javacTarget := strings.TrimPrefix(cfg.JvmTarget(), "1.")
	if javacTarget == "" {
		javacTarget = "8"
	}
	kotlincArgs = append(kotlincArgs, "-P", "plugin:org.jetbrains.kotlin.kapt3:javacArguments="+encodeKaptJavacArgs([][2]string{{"-source", javacTarget}, {"-target", javacTarget}}))
	kotlincArgs = append(kotlincArgs, shortPaths(files)...)

	argsFile := bc.fs.KotlincArgsFile()
	if err := writeArgsFile(argsFile, kotlincArgs); err != nil {
		return err
	}

	javaArgs := fastJVMArgs()
	javaMajor, err := bc.getJavaMajorVersionE()
	if err != nil {
		return fmt.Errorf("could not determine Java version (needed for --add-opens): %w", err)
	}
	// Same pinned temp dir + cold budget as the AixfyC path (see
	// compileKtFilesWithAixfyC): the fallback's K2JVMCompiler JVM
	// is a compiler JVM like any other, and its two stages share
	// this javaArgs (stage 2 reuses it with a different args
	// file), so the pin and the cap cover both stages.
	tmpDir, err := kotlinTempDir(bc.fs)
	if err != nil {
		return err
	}
	javaArgs = append([]string{"-Djava.io.tmpdir=" + getShortPath(tmpDir)}, javaArgs...)
	javaArgs = append(javaArgs, kotlinCompilerAddOpensArgs(javaMajor)...)
	javaArgs = append(javaArgs,
		"-cp", strings.Join(shortPaths(javaClasspath), getCpSeparator()),
		"org.jetbrains.kotlin.cli.jvm.K2JVMCompiler",
		"@"+getShortPath(argsFile),
	)

	// Stage 1: kapt in stubs-only mode — it generates the stubs and
	// does NOT run the annotation processor (see the aptMode note
	// above) — and, crucially, it does NOT write class files
	// either: in stubs mode kotlinc stops after stub generation, so
	// build/classes stays empty. The deferred processor pass needs
	// the compiled Kotlin classes (that is the whole K05 point), so
	// stage 2 below compiles the same sources plainly, without the
	// kapt plugin — exactly the two stages AixfyC runs
	// (KotlinCompiler.kt). A single kotlinc run cannot do both in
	// stubs mode.
	pr := &utils.ProcessRunner{LogCallback: bc.logLine, SlowNote: "Generating Kotlin stubs (kapt)", Timeout: kotlinColdCompileTimeout}
	// Token "processor": the processor runs inside this JVM via
	// kapt (the stock kotlinc engine itself validates no token).
	if err := pr.RunExecutableWithToken(bc.javaExe(), javaArgs, bc.processorEnv(), jarsecurity.JarIDProcessor); err != nil {
		if utils.IsTimeoutError(err) {
			return fmt.Errorf("Kotlin compile timed out after %s (kapt stubs stage of the direct compile) — the Kotlin phase exceeded its budget", kotlinColdCompileTimeout)
		}
		return err
	}

	// Stage 2: plain compile, no kapt plugin — writes the classes
	// to the same output dir. Same classpath, jvm-target and
	// language/api versions as stage 1; no -Xplugin, no -P options.
	compileArgs := []string{
		"-cp", strings.Join(shortPaths(append(classpath, procClasspath)), getCpSeparator()),
		"-no-stdlib",
		"-d", getShortPath(bc.fs.BuildClassesDir()),
		"-jvm-target", cfg.JvmTarget(),
	}
	if langVer != "" {
		compileArgs = append(compileArgs, "-language-version", langVer, "-api-version", langVer)
	}
	compileArgs = append(compileArgs, shortPaths(files)...)

	compileArgsFile := filepath.Join(bc.fs.BuildFilesDir(), "kotlinc2.args")
	if err := writeArgsFile(compileArgsFile, compileArgs); err != nil {
		return err
	}
	javaArgs2 := append(append([]string(nil), javaArgs[:len(javaArgs)-1]...), "@"+getShortPath(compileArgsFile))
	pr2 := &utils.ProcessRunner{LogCallback: bc.logLine, SlowNote: "Compiling Kotlin sources", Timeout: kotlinColdCompileTimeout}
	// Token "processor": same JVM shape as stage 1 (see above).
	if err := pr2.RunExecutableWithToken(bc.javaExe(), javaArgs2, bc.processorEnv(), jarsecurity.JarIDProcessor); err != nil {
		if utils.IsTimeoutError(err) {
			return fmt.Errorf("Kotlin compile timed out after %s (plain-compile stage of the direct compile) — the Kotlin phase exceeded its budget", kotlinColdCompileTimeout)
		}
		return err
	}
	return nil
}

// resolveKotlinLanguageVersion resolves the -language-version /
// -api-version for a Kotlin compile from the pinned kotlin_version,
// using the same pin logic AixfyC applies programmatically
// (KotlinCompiler.kt): an empty pin means "engine default" (no
// flag); a 2.x pin yields its "major.minor"; a pin newer than the
// bundled engine clamps to the engine version (clamped=true, the
// caller warns); a 1.x pin is an error — the Kotlin 2.4 compiler
// dropped language versions 1.x entirely, so it can never work
// and must fail loudly instead of silently compiling as 2.0.
func resolveKotlinLanguageVersion(ktVer, engineVer string) (langVer string, clamped bool, err error) {
	ktVer = strings.Trim(strings.TrimSpace(ktVer), `"'`)
	if ktVer == "" {
		return "", false, nil
	}
	major, minor, patch, ok := parseKotlinVersionFull(ktVer)
	if !ok {
		return "", false, fmt.Errorf("kotlin_version %q is not a version like \"2.4.21\"", ktVer)
	}
	if major < 2 {
		return "", false, fmt.Errorf("kotlin_version %q is no longer supported — the Kotlin 2.4 compiler dropped language versions 1.x; remove the pin or raise it to 2.0 or newer (the bundled default is %s)", ktVer, utils.DefaultKtVersion)
	}
	eMajor, eMinor, ePatch, eOk := parseKotlinVersionFull(engineVer)
	if eOk && (major > eMajor || (major == eMajor && minor > eMinor) || (major == eMajor && minor == eMinor && patch > ePatch)) {
		return fmt.Sprintf("%d.%d", eMajor, eMinor), true, nil
	}
	return fmt.Sprintf("%d.%d", major, minor), false, nil
}

// parseKotlinVersionFull splits a version like "2.4.21" (quotes
// and a trailing "-RC" style suffix tolerated) into
// major/minor/patch. ok is false when the first two parts are not
// numbers; a missing patch defaults to 0.
func parseKotlinVersionFull(ver string) (major, minor, patch int, ok bool) {
	ver = strings.Trim(strings.TrimSpace(ver), `"'`)
	if i := strings.IndexAny(ver, "-+"); i >= 0 {
		ver = ver[:i]
	}
	parts := strings.Split(ver, ".")
	if len(parts) < 2 {
		return 0, 0, 0, false
	}
	var err error
	if major, err = strconv.Atoi(parts[0]); err != nil {
		return 0, 0, 0, false
	}
	if minor, err = strconv.Atoi(parts[1]); err != nil {
		return 0, 0, 0, false
	}
	if len(parts) >= 3 {
		if patch, err = strconv.Atoi(parts[2]); err != nil {
			return 0, 0, 0, false
		}
	}
	return major, minor, patch, true
}

// encodeKaptJavacArgs encodes kapt's javacArguments plugin option
// the way AixfyC does (KotlinCompiler.kt encodeJavacOptions): a
// Java ObjectOutputStream payload — stream header, one block-data
// record holding an int count followed by UTF key/value pairs in
// the given order — Base64-encoded. The payload here is always
// tiny (two short pairs, ~28 bytes), far below the 255-byte
// single-record limit, so the encoding is one header + one
// block-data record, byte-identical to what the Kotlin code
// produces for the same pairs (verified against a JDK
// ObjectOutputStream run — see TestEncodeKaptJavacArgs).
func encodeKaptJavacArgs(pairs [][2]string) string {
	var body bytes.Buffer
	// int count, big-endian.
	body.WriteByte(byte(len(pairs) >> 24))
	body.WriteByte(byte(len(pairs) >> 16))
	body.WriteByte(byte(len(pairs) >> 8))
	body.WriteByte(byte(len(pairs)))
	for _, p := range pairs {
		writeJavaUTF(&body, p[0])
		writeJavaUTF(&body, p[1])
	}
	var out bytes.Buffer
	// STREAM_MAGIC + STREAM_VERSION.
	out.Write([]byte{0xAC, 0xED, 0x00, 0x05})
	// One block-data record holding the body. TC_BLOCKDATA carries
	// a 1-byte length, so a body past 255 bytes used to truncate
	// silently (byte(300) == 44) and the stream corrupted (A-P2-13).
	// Past 255 bytes, write TC_BLOCKDATALONG (0x7A) with an 8-byte
	// length instead — exactly what Java's ObjectOutputStream does
	// for a large block — so the payload stays a valid stream at
	// any size, and small payloads stay byte-identical to before.
	if body.Len() <= 255 {
		out.WriteByte(0x77)
		out.WriteByte(byte(body.Len()))
	} else {
		out.WriteByte(0x7A)
		n := body.Len()
		for shift := 56; shift >= 0; shift -= 8 {
			out.WriteByte(byte(n >> shift))
		}
	}
	out.Write(body.Bytes())
	return base64.StdEncoding.EncodeToString(out.Bytes())
}

// writeJavaUTF writes one string the way
// ObjectOutputStream.writeUTF does: a 2-byte big-endian length
// followed by the modified UTF-8 bytes. The option keys/values
// here are ASCII ("-source", "8", ...), where modified UTF-8 is
// plain UTF-8.
func writeJavaUTF(buf *bytes.Buffer, s string) {
	buf.WriteByte(byte(len(s) >> 8))
	buf.WriteByte(byte(len(s)))
	buf.WriteString(s)
}

// newBufferedZipWriter wraps f in a 1 MiB bufio.Writer under
// the zip.Writer: the merge/assemble writes thousands of small
// entries (headers, raw copies), and unbuffered each one is its
// own write syscall — on phone flash / FUSE that is the slow
// path. The zip bytes are identical either way; the caller
// must Flush the bufio.Writer after closing the zip.Writer and
// before closing f.
func newBufferedZipWriter(f *os.File) (*zip.Writer, *bufio.Writer) {
	bw := bufio.NewWriterSize(f, 1<<20)
	return zip.NewWriter(bw), bw
}

func (bc *BuildCommand) packageSourcesJar() (string, error) {
	// The intermediate jar lives under build/debug/, NOT under
	// raw/files/: assemble() zips the whole staging tree wholesale,
	// so a --debug build used to ship files/sources.jar (and the
	// desugarer's sources.dsgr.jar) inside the .aix — dead weight
	// the Designer never reads, and a stale copy of the extension's
	// own classes. Outside raw/ the --debug keep is safe.
	sourcesJarPath := filepath.Join(bc.fs.BuildDir(), "debug", "sources.jar")
	os.MkdirAll(filepath.Dir(sourcesJarPath), 0755)

	out, err := os.Create(sourcesJarPath)
	if err != nil {
		return "", err
	}
	defer out.Close()

	zw, bw := newBufferedZipWriter(out)
	defer func() {
		zw.Close()
		bw.Flush()
	}()

	classesDir := bc.fs.BuildClassesDir()
	err = filepath.WalkDir(classesDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			ext := filepath.Ext(path)
			rel, _ := filepath.Rel(classesDir, path)
			rel = strings.ReplaceAll(rel, "\\", "/")
			// Kotlin module metadata lives under META-INF/*.kotlin_module.
			// It is not a .class file, but a Kotlin project cannot work
			// without it (P2-19): pack it when keepKotlin is set. The
			// merge into AndroidRuntime.jar applies the same gate.
			isKotlinModule := bc.keepKotlin && strings.HasPrefix(rel, "META-INF/") && ext == ".kotlin_module"
			// R2-B1: check the jar-relative rel, not the absolute
			// path — a project living under a directory named
			// META-INF must not lose all its classes. A class
			// genuinely under META-INF/ in the classes dir is
			// still excluded, as before.
			isService := strings.HasPrefix(rel, "META-INF/services/")
			if (ext == ".class" && !strings.Contains(rel, "META-INF")) || isKotlinModule || isService {
				// Fixed timestamp (see utils.ReproducibleTime).
				hdr := &zip.FileHeader{
					Name:   rel,
					Method: zip.Deflate,
				}
				hdr.SetModTime(utils.ReproducibleTime())
				w, err := zw.CreateHeader(hdr)
				if err != nil {
					return err
				}

				f, err := os.Open(path)
				if err != nil {
					return err
				}

				// Close explicitly after the copy: a deferred Close
				// inside this WalkDir loop would hold every class
				// file open until the whole jar is packed.
				_, err = io.Copy(w, f)
				f.Close()
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	// Author ServiceLoader registrations live in
	// src/META-INF/services/; javac does not copy resources, so
	// pack them here or ServiceLoader finds nothing at runtime.
	servicesDir := filepath.Join(bc.fs.SrcDir(), "META-INF", "services")
	if entries, err := os.ReadDir(servicesDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			data, err := os.ReadFile(filepath.Join(servicesDir, entry.Name()))
			if err != nil {
				return "", err
			}
			hdr := &zip.FileHeader{
				Name:   "META-INF/services/" + entry.Name(),
				Method: zip.Deflate,
			}
			hdr.SetModTime(utils.ReproducibleTime())
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				return "", err
			}
			if _, err := w.Write(data); err != nil {
				return "", err
			}
		}
	}
	return sourcesJarPath, nil
}

// isKotlinStdlibProvided reports whether a provided-dependency
// coordinate is the Kotlin stdlib (or the JetBrains annotations that
// ship with it). These live in the provided set only as a compile
// classpath for the compilers — MIT does not ship them, so they must
// never be filtered out of the merged jar. Matches the full
// group:artifact prefix, so kotlin-stdlib-jdk7/-jdk8 variants are
// covered too; a runtime file named "annotations.jar" does
// not match (its coordinate is the bare file name).
func isKotlinStdlibProvided(coordinate string) bool {
	return strings.HasPrefix(coordinate, "org.jetbrains.kotlin:kotlin-stdlib") ||
		strings.HasPrefix(coordinate, "org.jetbrains:annotations")
}

// hasMergeableDep reports whether the resolved list carries at least
// one compile/runtime-scope artifact — the only scopes the merge
// loop ships. A list of provided-scope artifacts only (or an empty
// list) merges nothing.
func hasMergeableDep(deps []resolver.Artifact) bool {
	for _, art := range deps {
		if art.Scope == resolver.ScopeCompile || art.Scope == resolver.ScopeRuntime {
			return true
		}
	}
	return false
}

func (bc *BuildCommand) mergeToAndroidRuntimeJar(sourcesJarPath string, cfg *config.Config, zipOptimize bool, willShrink bool) (string, error) {
	artJarPath := filepath.Join(bc.fs.BuildRawDir(), "files", "AndroidRuntime.jar")
	os.MkdirAll(filepath.Dir(artJarPath), 0755)

	out, err := os.Create(artJarPath)
	if err != nil {
		return "", err
	}
	defer out.Close()

	// Use Deflate compression to ensure compatibility with Java/Kotlin classloaders
	// (Stored files written without size info can cause EXT descriptor reading failures in javac/kotlinc)
	compressMethod := zip.Deflate

	zw, bw := newBufferedZipWriter(out)
	defer func() {
		zw.Close()
		bw.Flush()
	}()

	// When a shrinker will run, the merged jar never ships: R8 /
	// ProGuard rewrite it whole (their output is what lands in
	// the .aix as files/AndroidRuntime.jar), so deflating the
	// merge's entries is pure CPU for bytes nobody ever reads
	// compressed — the microbenchmark on the Xtend closure (2728
	// classes, 7.9 MB) says Deflate costs ~240ms of a ~1s merge
	// in the sandbox, Store ~12ms, SHA-256 ~12ms. Store the
	// entries instead (measured: merge 1s → ~0.75s sandbox, and
	// the phone's 6.1s merge sheds its Deflate share the same
	// way). Without a shrinker the merged jar ships verbatim in
	// the .aix, so its compression stays Deflate — and --optimize
	// still buys BestCompression there — and the no-shrinker pins
	// stay byte-identical. Stored entries carry their CRC + sizes
	// in the header (see mergeJarEntries and step 1 below), never
	// a data descriptor: the old Deflate comment above is about
	// descriptor-less readers, and a stored entry with sizes
	// up front reads everywhere.
	if willShrink {
		compressMethod = zip.Store
	} else if zipOptimize {
		// --optimize: use the slowest (best) Deflate compression instead of the
		// default level, so AndroidRuntime.jar comes out as small as possible.
		zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
			return flate.NewWriter(w, flate.BestCompression)
		})
	}

	// 1. Copy classes from sources.jar
	zr, err := zip.OpenReader(sourcesJarPath)
	if err != nil {
		return "", fmt.Errorf("failed to open sources jar: %w", err)
	}
	defer zr.Close()

	addedPaths := make(map[string]bool)
	bc.serviceProviders = nil
	bc.serviceSeen = nil
	// addedClassOrigins records, for every class — and every
	// .kotlin_module entry — merged from a dependency jar, which
	// jar shipped the copy that won and the SHA-256 of those
	// bytes. A later jar shipping the same entry with different
	// bytes is a real hazard (the wrong implementation ships from
	// a green build), so mergeJarEntries warns loudly naming both
	// jars instead of dropping the duplicate silently. Classes
	// from the extension's own sources jar (step 1 above) have no
	// origin here: the author's own code always wins over a
	// dependency copy, and that is not a two-dependency
	// collision. A .kotlin_module from the sources jar IS
	// recorded (A4-L3): a same-named module is a different module
	// that happens to share the default name "main", not a copy
	// of the author's code, so a dependency's differing module
	// dropped in favour of the author's must warn too — the
	// dropped module's top-level declarations would otherwise
	// vanish from the module a Kotlin compiler or IDE reads,
	// with no word. (A7-L4: not from kotlin-reflect — no
	// reflect version in the shipped stack opens a
	// .kotlin_module file; reflect reads @Metadata directly.)
	addedClassOrigins := make(map[string]mergedClassOrigin)

	for _, file := range zr.File {
		if file.FileInfo().IsDir() {
			continue
		}
		// META-INF/services entries merge across jars (see
		// shrink_safety.go): dropping them broke ServiceLoader
		// even without shrinking.
		if strings.HasPrefix(file.Name, "META-INF/services/") {
			rc, err := file.Open()
			if err != nil {
				return "", err
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return "", err
			}
			bc.collectServiceEntry(file.Name, data)
			continue
		}
		if strings.HasPrefix(file.Name, "META-INF") {
			if !bc.keepKotlin || !strings.Contains(strings.ToLower(file.Name), "kotlin") {
				continue
			}
		}
		// .kotlin_module metadata is not a .class file, but a Kotlin
		// project needs it in the runtime jar (P2-19); the META-INF
		// gate above already requires a "kotlin" name for META-INF
		// entries, so this only admits real module metadata.
		isKotlinModule := bc.keepKotlin && strings.HasSuffix(strings.ToLower(file.Name), ".kotlin_module")
		if !strings.HasSuffix(file.Name, ".class") && !isKotlinModule {
			continue
		}

		addedPaths[file.Name] = true
		hdr := &zip.FileHeader{
			Name:   file.Name,
			Method: compressMethod,
		}
		// Fixed timestamp, not file.Modified: upstream tools stamp
		// entries with the current time (deannotate/desugar rewrite
		// jars in place), which would make every build different.
		hdr.SetModTime(utils.ReproducibleTime())
		rc, err := file.Open()
		if err != nil {
			return "", err
		}
		// A stored entry needs its CRC + sizes in the local header:
		// without them the writer appends a data descriptor, and
		// descriptor-less readers (javac/kotlinc on stored entries)
		// mishandle it. The classes here are the extension's own
		// (small), so read each one fully first — the same shape
		// mergeJarEntries already uses for dependency classes.
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return "", err
		}
		if compressMethod == zip.Store {
			setStoredHeaderSizes(hdr, data)
		}
		// A stored entry must go through CreateRaw, not
		// CreateHeader: Go's writer always appends a data
		// descriptor behind CreateHeader, and Java's
		// ZipInputStream refuses STORED entries with a descriptor
		// ("only DEFLATED entries can have EXT descriptor") —
		// proven live by KtBasic, whose stripKotlinMetadata step
		// runs StripDebug (ZipInputStream) over the merged jar
		// before R8. CreateRaw writes the header as-is (CRC +
		// sizes from setStoredHeaderSizes above), no descriptor.
		var w io.Writer
		if compressMethod == zip.Store {
			w, err = zw.CreateRaw(hdr)
		} else {
			w, err = zw.CreateHeader(hdr)
		}
		if err != nil {
			return "", err
		}
		if isKotlinModule {
			// A4-L3: record the extension's own module as the
			// first-wins origin (see the addedClassOrigins
			// comment above).
			addedClassOrigins[file.Name] = mergedClassOrigin{jar: sourcesJarPath, crc: crc32.ChecksumIEEE(data), size: uint64(len(data))}
		}
		if _, err := w.Write(data); err != nil {
			return "", err
		}
	}

	// 2. Merge dependencies
	deps, err := bc.extensionDependencies(cfg, false, false, true)
	if err != nil {
		return "", err
	}

	// A build must never silently ship an .aix with no dependencies
	// when the config declares remote ones: a resolver/dedup
	// failure that returns an empty list used to sail through this
	// merge (no jars, no AARs, "libraries": []) and exit 0 with a
	// 4 KB .aix (J12 AarRes, Phase 4). Declared-but-unresolved is
	// a loud failure, not an empty build. Local files (.jar/.aar
	// under deps/) count as resolved; only remote coordinates can
	// vanish this way.
	if !hasMergeableDep(deps) {
		for _, dep := range append(append([]string(nil), cfg.Dependencies...), cfg.SharedDeps...) {
			if !services.HasExtFold(dep, ".jar") && !services.HasExtFold(dep, ".aar") {
				return "", fmt.Errorf("no dependencies resolved for %q, but aixfy.yml declares remote dependencies (%v) — run `aixfy sync --force` and check the sync log; refusing to ship an .aix with its dependencies silently dropped", dep, cfg.Dependencies)
			}
		}
	}

	// Shared dependencies (config `shared_deps:`) ship whole and are
	// never merged into AndroidRuntime.jar: resolve them here so the
	// loop below can skip them, and fail loudly when an entry cannot
	// be resolved or duplicates another shared entry.
	shared, err := resolveSharedDeps(cfg, deps)
	if err != nil {
		return "", err
	}

	var requiredJars []string
	// resourceOnlyAars / asIsAars collect the shipped AARs for
	// the one-line summary after the loop: logging each of the
	// 18 AdMob AARs was 36 near-identical lines per build. The
	// full list stays visible at debug level.
	var resourceOnlyAars, asIsAars []string
	// refOnlyJars holds the classes jars of dependencies that ship
	// whole and never merge — shared dependencies and resource AARs
	// shipped as-is (A3-M1). Their classes are invisible to the
	// merge, so the Kotlin checks below would never see them; these
	// jars are scanned read-only for kotlin/* references, never
	// merged.
	var refOnlyJars []string
	refOnlySeen := make(map[string]bool)
	addRefOnly := func(art resolver.Artifact) {
		cJar, err := art.ClassesJar()
		if err != nil {
			// A pom-packaged artifact has no classes by design
			// (same rule ClasspathJars uses, NEW-20) — a
			// Kotlin-multiplatform root whose real classes
			// ship in its -jvm variant. Warning about it
			// every build is noise the author cannot act on;
			// only a real resolution failure warns.
			if art.Packaging == "pom" {
				bc.lgr.Dbg(fmt.Sprintf("Skipping pom-packaged dependency %s in the Kotlin stdlib check (no classes by design)", art.Coordinate))
				return
			}
			bc.lgr.Warn(fmt.Sprintf("Skipping dependency %s in the Kotlin stdlib check: cannot resolve its classes jar: %v", art.Coordinate, err))
			return
		}
		if cJar != "" && !refOnlySeen[cJar] {
			refOnlySeen[cJar] = true
			refOnlyJars = append(refOnlyJars, cJar)
		}
	}
	for _, art := range deps {
		if art.Scope == resolver.ScopeCompile || art.Scope == resolver.ScopeRuntime {
			// A shared dependency ships whole — AAR under aars/,
			// plain JAR under files/ — and never merges, even
			// with optimize_aars on. Its classes stay out of
			// AndroidRuntime.jar, so R8/ProGuard never shrink
			// them and the app build sees them exactly once.
			if _, isShared := shared[art.Coordinate]; isShared {
				if err := bc.shipSharedDep(art); err != nil {
					return "", err
				}
				addRefOnly(art)
				continue
			}
			// AARs that carry resources ship whole (see aar.go): their
			// classes stay out of AndroidRuntime.jar, or the app build
			// would see them twice — once from the AAR, once from the jar.
			// With optimize_aars the opposite holds: the classes join
			// AndroidRuntime.jar and the staged AAR ships resource-only
			// (stageShippedAars strips classes.jar), so each class is
			// still carried exactly once — App Inventor already handles
			// such "optimized AARs" (its own bundled libraries ship
			// without classes.jar; GenerateClasses skips a null one).
			if art.Packaging == "aar" {
				if dir := bc.extractedAarDir(art); dir != "" && aarHasResources(dir) {
					if err := bc.recordShippedDepKey(art); err != nil {
						return "", err
					}
					bc.shippedAars = append(bc.shippedAars, art.ArtifactFile)
					bc.shippedAarArts = append(bc.shippedAarArts, art)
					if cfg.OptimizeAars {
						resourceOnlyAars = append(resourceOnlyAars, filepath.Base(art.ArtifactFile))
					} else {
						asIsAars = append(asIsAars, filepath.Base(art.ArtifactFile))
						addRefOnly(art)
						continue
					}
				}
			}
			cJar, err := art.ClassesJar()
			if err != nil {
				// FIMP-1: a ClassesJar() failure used to skip
				// the artifact silently — the .aix shipped
				// without its classes. Warn loudly naming the
				// coordinate, like the D-P2-18 classpath
				// callers fail loudly on the same error. The
				// one exception is pom packaging: a pom has no
				// classes by design (same rule ClasspathJars
				// uses, NEW-20), so it skips silently at debug
				// level instead of warning every build.
				if art.Packaging == "pom" {
					bc.lgr.Dbg(fmt.Sprintf("Skipping pom-packaged dependency %s in the merge into AndroidRuntime.jar (no classes by design)", art.Coordinate))
				} else {
					bc.lgr.Warn(fmt.Sprintf("Skipping dependency %s in the merge into AndroidRuntime.jar: cannot resolve its classes jar: %v", art.Coordinate, err))
				}
			} else if cJar != "" {
				requiredJars = append(requiredJars, cJar)
			}
		}
	}

	// One summary line per shipped-AAR kind instead of one line
	// per AAR (AdMob: 18 AARs, 18 lines, every build). The full
	// lists stay at debug level.
	if len(resourceOnlyAars) > 0 {
		bc.lgr.Info(fmt.Sprintf("Shipping %d resource-only AAR(s) (classes merged into AndroidRuntime.jar)", len(resourceOnlyAars)))
		bc.lgr.Dbg("Resource-only AARs: " + strings.Join(resourceOnlyAars, ", "))
	}
	if len(asIsAars) > 0 {
		bc.lgr.Info(fmt.Sprintf("Shipping %d AAR(s) with resources as-is", len(asIsAars)))
		bc.lgr.Dbg("AARs shipped as-is: " + strings.Join(asIsAars, ", "))
	}

	// Record the ship-whole jars on the command (A4-L2): the
	// kotlin-reflect hatch in the strip tool and in
	// gatherProguardRules reads them from here, and the merge
	// below reads the same list for the stdlib gate.
	bc.refOnlyJars = refOnlyJars

	// A5-L3: the flip must answer the same "does this build contain
	// Kotlin" question with the same jar set the gate and the
	// fallback below use — allDepJars (merged plus shipped-whole),
	// not requiredJars alone — and it must also fire on a jar that
	// merely references kotlin/*: such a jar makes the fallback
	// merge real Kotlin stdlib classes, which deserve the same
	// .kotlin_module treatment as Kotlin-compiled deps. The list
	// is built here, before the flip, so the flip, the fallback
	// and the gate below all read the one list.
	allDepJars := make([]string, 0, len(requiredJars)+len(refOnlyJars))
	allDepJars = append(allDepJars, requiredJars...)
	allDepJars = append(allDepJars, refOnlyJars...)

	// A-P2-1: keepKotlin was only set for Kotlin projects (--kt or
	// Kotlin.Enabled), so a Java project whose dependencies contain
	// Kotlin code had its @Metadata/.kotlin_module stripped by
	// R8/ProGuard. Detect Kotlin in the jars actually being merged
	// and keep it: any Kotlin code that needs its metadata at
	// runtime (reflection, ::class, data/sealed-class machinery,
	// kotlinx.serialization) breaks silently without it. The flip
	// lands before the merge loop below, so the .kotlin_module
	// entries survive the merge and the R8 snapshot + ProGuard
	// rules (both after the merge) see it too. The sources jar was
	// already packed with the old value, but a Java project's own
	// classes never carry Kotlin metadata, and a Kotlin project
	// already had keepKotlin set — nothing is lost there.
	mergeScanT0 := time.Now()
	kotlinInDeps := !bc.keepKotlin && bc.kotlinInDeps(allDepJars)
	bc.profileNested("merge kotlin scan", mergeScanT0)
	if kotlinInDeps {
		bc.keepKotlin = true
		bc.lgr.Info("Kotlin code found in dependencies — keeping Kotlin metadata (@Metadata, .kotlin_module) through R8/ProGuard")
	}

	mergeEntriesT0 := time.Now()
	if len(requiredJars) > 0 {
		bc.lgr.Info("Merging dependencies into a single JAR...")

		providedClasses := make(map[string]bool)
		if cfg.FilterMitClasses {
			// FP1-1: the filter uses ONLY what MIT's runtime
			// actually ships (MitProvidedDependencies), never
			// the project's own provided_dependencies /
			// compile_time entries. Those are only the author's
			// assertion that something is provided; feeding them
			// into the filter stripped the classes of a library
			// the merge had just decided to ship (compile-
			// reachable but also listed as provided), so the
			// scope promotion alone could never put them in the
			// .aix. A class MIT genuinely provides is still
			// filtered — it is in the AI2 jars themselves.
			provDeps, err := bc.mitProvidedDependencies(cfg)
			if err != nil {
				// FIMP-2: a failed lookup used to disable the
				// filter_mit_classes filter silently — providedClasses
				// stayed empty and every MIT class merged into
				// AndroidRuntime.jar, which the app build then
				// rejects as duplicate classes. The same failure
				// in providedLibraryJars (shrinker/D8 path) fails
				// loudly; do the same here.
				return "", fmt.Errorf("failed to resolve the MIT-provided dependencies for the filter_mit_classes filter: %w", err)
			}
			for _, art := range provDeps {
				// The Kotlin stdlib (and the JetBrains
				// annotations that ship with it) sit in the
				// provided set only so the compilers can
				// resolve against them — MIT's runtime does
				// NOT provide them: nb207 contains no kotlin
				// anywhere (no stdlib in AndroidRuntime.jar,
				// the build server, or the Companion). A
				// Kotlin-using extension must bundle the
				// stdlib itself, or it crashes at runtime
				// with NoClassDefFoundError. Never filter
				// these classes out of the merged jar: after
				// the Kotlin 2.4.21 sync populated the
				// provided box, OneSignal's merged jar lost
				// its 900 stdlib classes and the .aix shrank
				// 105 KB — a silent runtime break, not a
				// saving.
				if isKotlinStdlibProvided(art.Coordinate) {
					continue
				}
				artJar := art.ArtifactFile
				if artJar == "" {
					artJar, _ = art.ClassesJar()
				}
				if artJar != "" {
					if r, err := zip.OpenReader(artJar); err == nil {
						for _, f := range r.File {
							if !f.FileInfo().IsDir() && strings.HasSuffix(f.Name, ".class") {
								providedClasses[f.Name] = true
							}
						}
						r.Close()
					}
				}
			}
		}

		for _, jarPath := range requiredJars {
			depZr, err := zip.OpenReader(jarPath)
			if err != nil {
				// A missing classes.jar inside an otherwise valid
				// AAR is legitimate, not corruption: some AARs
				// ship no code at all (androidx.sqlite:sqlite:
				// 2.7.0 carries only AndroidManifest.xml +
				// META-INF/ + LICENSE — SHA-256 verified against
				// Maven Central). ClassesJar() computes the path
				// without checking it exists, so for a code-less
				// AAR the file simply is not there — there is
				// nothing to merge, and skipping is correct.
				// The parent dir must exist (the AAR was
				// extracted); anything else missing is a real
				// problem and still fails loudly below. A jar
				// that EXISTS but cannot be opened is genuinely
				// corrupt and still fails loudly (C6) — the
				// distinction is exists-but-unreadable vs absent.
				if os.IsNotExist(err) && filepath.Base(jarPath) == "classes.jar" {
					if info, statErr := os.Stat(filepath.Dir(jarPath)); statErr == nil && info.IsDir() {
						bc.lgr.Info(fmt.Sprintf("Skipping %s: the AAR carries no classes.jar (code-less AAR), nothing to merge", jarPath))
						continue
					}
				}
				// Fail loudly, like every sibling error in this
				// function and like mergeJarEntries below: a jar
				// the merge cannot read must never be skipped
				// silently, or the build ships an .aix missing
				// that jar's classes. In the normal flow this is
				// hard to reach — a corrupt compile-scope jar is
				// rejected by javac/kotlinc first (C4) — but a
				// runtime-scope jar is never on the compile
				// classpath (compileClasspath takes compile/
				// provided scope only) while this loop merges
				// runtime scope too, so a corrupt runtime
				// transitive (or a jar corrupted after compile)
				// used to vanish here with only a warning.
				return "", fmt.Errorf("failed to read dependency JAR %s for the merge into AndroidRuntime.jar (the .aix would ship without its classes): %w", jarPath, err)
			}
			if err := bc.mergeJarEntries(zw, depZr, jarPath, addedPaths, addedClassOrigins, cfg, providedClasses, compressMethod, willShrink); err != nil {
				depZr.Close()
				return "", err
			}
			depZr.Close()
		}
	}

	if len(requiredJars) > 0 {
		bc.profileNested("merge entries", mergeEntriesT0)
	}

	// 3. Kotlin stdlib fallback + gate (F1). A Kotlin project whose
	// aixfy.yml still declares the stdlib under `compile_time:` — the
	// old template shape — never merges it through step 2 above
	// (compile_time is provided scope), so mergeKotlinRuntime bundles
	// KotlinRuntimeJars(CompilerVersion) when no stdlib classes have
	// merged yet. Projects that already ship the stdlib through
	// `dependencies:` (or a Kotlin-written compile dependency) skip
	// this entirely: merging a second copy could only mix two stdlib
	// versions in one jar.
	// FP2-2: the fallback also runs for a Java project whose merged
	// dependencies reference kotlin/*: a Kotlin-written library
	// whose POM scopes the stdlib as `provided` never merges it
	// through step 2, and without the fallback the extension would
	// ship with the library's classes but no stdlib and crash with
	// NoClassDefFoundError on first use.
	// A3-M1: the Kotlin checks must also see the dependencies that
	// ship whole (refOnlyJars) — a Kotlin-written resource AAR or
	// shared jar references kotlin/* from classes that never merge,
	// and both checks below used to see only requiredJars, so a
	// Java project using such an AAR built exit 0 and crashed with
	// NoClassDefFoundError on first use. allDepJars is built above
	// (before the A-P2-1 flip) so the flip, the fallback and the
	// gate all read the one list.
	// S14: the scan's answer only matters when !keepKotlin —
	// mergeKotlinRuntime proceeds regardless when keepKotlin is
	// set — so a Kotlin project pays no scan here at all. A
	// non-Kotlin project reuses the scan the keepKotlin flip
	// already ran (kotlinRefScan memo), so this is a memo hit.
	depsRefKotlin := false
	if !bc.keepKotlin {
		_, _, depsRefKotlin = bc.kotlinRefScan(allDepJars)
	}
	if err := bc.mergeKotlinRuntime(cfg, depsRefKotlin, zw, addedPaths, addedClassOrigins, compressMethod, willShrink); err != nil {
		return "", err
	}
	// Whatever the shape, the build must never again ship a green
	// .aix that crashes on first use: if any extension class
	// symbolically references kotlin/* but the merged jar carries no
	// kotlin/* classes, fail loudly instead of shipping it. The
	// gate names the configured Kotlin version (A4-L1): the old
	// literal "<version>" placeholder told the user nothing the
	// fallback warning just above it did not already know.
	ktVer := cfg.Kotlin.CompilerVersion
	if ktVer == "" {
		ktVer = utils.DefaultKtVersion
	}
	if err := checkKotlinStdlibGate(sourcesJarPath, allDepJars, addedPaths, ktVer, bc.kotlinRefScan); err != nil {
		return "", err
	}

	// Merged META-INF/services entries go in last, sorted.
	if err := bc.writeServiceEntries(zw, compressMethod); err != nil {
		return "", fmt.Errorf("failed to write merged META-INF/services entries: %w", err)
	}

	return artJarPath, nil
}

// mergedClassOrigin records which dependency jar first supplied a
// merged class (or Kotlin module / builtins file) and the (CRC32,
// uncompressed size) signature of the copy that shipped. A later
// jar shipping the same entry with a different signature is a real
// hazard — the wrong implementation ships from a green build — so
// mergeJarEntries warns loudly naming both jars. The signature
// used to be the SHA-256 of the class bytes, which forced every
// merged class to be inflated and hashed (S13). (CRC32, size)
// identifies identical bytes with overwhelming probability — the
// same signal the classpath dedup already accepts (classSig) — and
// both values ride in the central directory, so the duplicate
// check needs no decompression at all, in either compression path.
// See mergeToAndroidRuntimeJar, step 2.
type mergedClassOrigin struct {
	jar  string
	crc  uint32
	size uint64
}

// mergeJarEntries copies the mergeable entries of one dependency jar
// into the runtime jar: .class files plus Kotlin module metadata
// (META-INF entries only when they mention kotlin — the same rule as
// the step-1 loop above). Entries already present in addedPaths are
// skipped, so the same class merged twice — a stdlib that arrives
// both as a `dependencies:` entry and through the Kotlin-runtime
// fallback — lands exactly once. When providedClasses is non-nil
// (filter_mit_classes), classes MIT already ships are skipped; a nil
// map disables the filter — the stdlib fallback passes nil, because
// MIT ships no kotlin and the stdlib must never be filtered out
// (89840d9).
//
// A skipped class — or .kotlin_module entry — whose bytes differ
// from the copy that already shipped is warned about loudly,
// naming the entry and both jars: the winner is merge order, so a
// reordered dependency list or a version bump that changes
// resolution order silently swaps which implementation ships, and
// the losing copy may be the newer one. A differing module is
// warned about for the same reason even though first-wins stays
// (two module files cannot be merged): the dropped module's
// top-level declarations vanish from the module a Kotlin
// compiler or IDE reads. Identical
// bytes stay silent — the shipped entry is byte-identical either
// way, so there is nothing to lose and nothing to decide.
func (bc *BuildCommand) mergeJarEntries(zw *zip.Writer, depZr *zip.ReadCloser, jarPath string, addedPaths map[string]bool, addedClassOrigins map[string]mergedClassOrigin, cfg *config.Config, providedClasses map[string]bool, compressMethod uint16, willShrink bool) error {
	for _, file := range depZr.File {
		if file.FileInfo().IsDir() {
			continue
		}
		// META-INF/services entries merge across jars (see
		// shrink_safety.go): dropping them broke ServiceLoader
		// even without shrinking.
		if strings.HasPrefix(file.Name, "META-INF/services/") {
			rc, err := file.Open()
			if err != nil {
				return err
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return err
			}
			bc.collectServiceEntry(file.Name, data)
			continue
		}
		if strings.HasPrefix(file.Name, "META-INF") {
			if !bc.keepKotlin || !strings.Contains(strings.ToLower(file.Name), "kotlin") {
				continue
			}
		}
		// .kotlin_module metadata is not a .class file, but a
		// Kotlin project needs it in the runtime jar (P2-19);
		// the META-INF gate above already requires a "kotlin"
		// name for META-INF entries, so this only admits real
		// module metadata.
		isKotlinModule := bc.keepKotlin && strings.HasSuffix(strings.ToLower(file.Name), ".kotlin_module")
		// A6-M1: the same for *.kotlin_builtins — the stdlib's
		// built-in descriptors (kotlin/kotlin.kotlin_builtins
		// plus the per-package ones). kotlin-reflect resolves
		// its built-in classes (kotlin.Any, kotlin.Unit, ...)
		// from these files alone: kotlin.Any has no class file
		// anywhere (it maps to java.lang.Object), so dropping
		// them made every reflective call throw
		// "Built-in class kotlin.Any is not found" in the
		// shipped .aix, even with no shrinker. They live
		// outside META-INF (kotlin/*.kotlin_builtins), so the
		// gate above does not apply to them; the keepKotlin
		// gate here is the whole admission rule.
		isKotlinBuiltins := bc.keepKotlin && strings.HasSuffix(strings.ToLower(file.Name), ".kotlin_builtins")
		if !strings.HasSuffix(file.Name, ".class") && !isKotlinModule && !isKotlinBuiltins {
			continue
		}

		if addedPaths[file.Name] {
			// An entry already shipped by an earlier jar: if this
			// jar's copy differs, the build is about to ship one
			// copy while silently discarding another — say so,
			// naming the entry and both jars, like the whole-jar
			// filter in deduplicateClasspathJars does. No origin
			// is recorded for the extension's own classes (step
			// 1), so a dependency copy of an author's own class
			// stays silent: the author's code wins, and that is
			// not a two-dependency collision. Identical bytes
			// stay silent too (see the function comment). A4-L3:
			// the same rule covers .kotlin_module entries — the
			// old code compared bytes only for .class, so a
			// same-named module with different bytes (every
			// tool-built Kotlin module is named "main") was
			// dropped silently, and a Kotlin compiler or IDE
			// reading the jar then found none of the dropped
			// module's top-level declarations through the
			// module. First-wins stays (two module files
			// cannot be merged); the author hears about it
			// instead. The extension's own module IS recorded
			// in step 1, so a dependency's differing module
			// dropped in its favour warns too.
			if first, ok := addedClassOrigins[file.Name]; ok {
				// S13: compare the (CRC32, size) signature from
				// the central directory — no decompression. A
				// different signature means different bytes (see
				// mergedClassOrigin for why this signal is
				// enough); an equal one stays silent.
				if file.CRC32 != first.crc || file.UncompressedSize64 != first.size {
					if strings.HasSuffix(file.Name, ".class") {
						bc.lgr.Warn(fmt.Sprintf("Duplicate class %s shipped by both %s and %s with different content — keeping the copy from %s and dropping the one from %s; if the dropped copy is the newer implementation, the extension may fail at runtime (NoSuchMethodError/NoSuchFieldError)", file.Name, filepath.Base(first.jar), filepath.Base(jarPath), filepath.Base(first.jar), filepath.Base(jarPath)))
					} else if strings.HasSuffix(strings.ToLower(file.Name), ".kotlin_builtins") {
						bc.lgr.Warn(fmt.Sprintf("Duplicate Kotlin builtins file %s shipped by both %s and %s with different content — keeping the copy from %s and dropping the one from %s; the dropped copy's built-in descriptors will not be visible to kotlin-reflect at runtime", file.Name, filepath.Base(first.jar), filepath.Base(jarPath), filepath.Base(first.jar), filepath.Base(jarPath)))
					} else {
						bc.lgr.Warn(fmt.Sprintf("Duplicate Kotlin module %s shipped by both %s and %s with different content — keeping the copy from %s and dropping the one from %s; the dropped module's top-level declarations will not be found through the module by a Kotlin compiler or IDE reading this jar (the classes themselves still ship and stay callable as plain classes)", file.Name, filepath.Base(first.jar), filepath.Base(jarPath), filepath.Base(first.jar), filepath.Base(jarPath)))
					}
				}
			}
			continue
		}
		if cfg.FilterMitClasses && providedClasses[file.Name] {
			bc.lgr.Dbg(fmt.Sprintf("Filtering out class already provided by AI2: %s", file.Name))
			continue
		}
		// S13 raw-copy path: when the merged jar is stored
		// (compressMethod == zip.Store, i.e. a shrinker will run
		// and rewrite it whole), the entry's compression never
		// ships — so copy its compressed bytes verbatim
		// (OpenRaw → CreateRaw) instead of inflating, hashing
		// and re-storing them. The merge's measured cost was
		// dominated by that per-class inflation (XtendTest: 2,728
		// dep classes, guava alone 2,018). Only Deflate/Store
		// entries copy raw: an exotic method or an encrypted
		// entry falls through to the inflate path below, which
		// fails loudly on it exactly as before (a raw copy would
		// smuggle bytes R8's ZipInputStream cannot read past the
		// merge). The MethodHandle filter below never applies on
		// this path — it requires !willShrink, and Store implies
		// willShrink — so no class on this path ever needs its
		// bytes. The output entry keeps the source's method: a
		// deflated copy stays deflated in the merged jar (an
		// intermediate the shrinker rewrites whole), which is
		// why the merged jar's bytes change shape here while the
		// shipped .aix pins stay byte-identical.
		if compressMethod == zip.Store && (file.Method == zip.Store || file.Method == zip.Deflate) && file.Flags&0x1 == 0 {
			if err := bc.mergeJarEntryRaw(zw, file, jarPath, addedPaths, addedClassOrigins, strings.HasSuffix(file.Name, ".class") || isKotlinModule || isKotlinBuiltins); err != nil {
				return err
			}
			continue
		}
		rc, err := file.Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return err
		}
		// D8 refuses MethodHandle.invoke/invokeExact below
		// Android O (API 26), so one dependency class that
		// calls either breaks the whole build even when
		// nothing ever calls that class — Guava's hashing
		// internals are the real case (two classes in the
		// whole guava-jre tree, which Xtend's runtime libs
		// pull in). Below API 26 those classes cannot run
		// on the target device anyway, so drop them from
		// the merged jar instead of failing the build —
		// and say so, naming each one. Only dependency
		// jars are filtered: the extension's own classes
		// merge in step 1 above, so user code calling
		// MethodHandle.invoke still fails loudly at D8,
		// as it should. At min-api 26+ D8 accepts them,
		// so no filtering runs at all.
		//
		// The filter runs only when NO shrinker will run:
		// R8/ProGuard remove unreachable classes themselves
		// and D8 only ever sees shrunk output, so with a
		// shrinker the drop is redundant — the two Guava
		// classes are unreachable in an empty Xtend project
		// and the shrinker drops them silently, which is
		// why the merge warned about them on every Xtend
		// build for a drop nothing needed. Without a
		// shrinker D8 reads the merged jar directly, so the
		// drop stays load-bearing there and still warns.
		// (If a kept class ever does reach them with a
		// shrinker on, the shrinker keeps them and D8 fails
		// the build loudly naming the class — honest: that
		// code genuinely cannot run below API 26.)
		if !willShrink && cfg.MinSDK < 26 && strings.HasSuffix(file.Name, ".class") && classUsesMethodHandleInvoke(data) {
			bc.lgr.Warn(fmt.Sprintf("Dropping %s from %s: it calls MethodHandle.invoke/invokeExact, which needs Android O (API 26); this project targets API %d", file.Name, filepath.Base(jarPath), cfg.MinSDK))
			continue
		}
		addedPaths[file.Name] = true
		// Record the winning copy so a later jar shipping the
		// same entry with different bytes can be reported (see
		// the skip above). .kotlin_module entries are tracked too
		// (A4-L3): a module duplicate is metadata, not an
		// implementation, but first-wins there is NOT harmless —
		// the dropped module's top-level declarations vanish
		// from the module a Kotlin compiler or IDE reads — so
		// the same warning applies. A
		// class dropped by the MethodHandle filter just above
		// never reaches this line, so it is never recorded as
		// shipped — a later jar's copy of it merges as the first
		// winner instead of warning against a copy that is not
		// in the jar.
		if strings.HasSuffix(file.Name, ".class") || isKotlinModule || isKotlinBuiltins {
			addedClassOrigins[file.Name] = mergedClassOrigin{jar: jarPath, crc: crc32.ChecksumIEEE(data), size: uint64(len(data))}
		}

		hdr := &zip.FileHeader{
			Name:   file.Name,
			Method: compressMethod,
		}
		// Fixed timestamp, not file.Modified (see above).
		hdr.SetModTime(utils.ReproducibleTime())
		if compressMethod == zip.Store {
			setStoredHeaderSizes(hdr, data)
		}
		// CreateRaw for stored entries (see step 1 above): Go's
		// writer appends a data descriptor behind CreateHeader,
		// and Java's ZipInputStream refuses STORED entries with
		// one — StripDebug reads this jar before R8 on Kotlin
		// builds (proven live, KtBasic).
		var w io.Writer
		if compressMethod == zip.Store {
			w, err = zw.CreateRaw(hdr)
		} else {
			w, err = zw.CreateHeader(hdr)
		}
		if err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
	}
	return nil
}

// mergeJarEntryRaw copies one first-wins dependency entry into the
// merged jar without inflating it (S13): the compressed bytes go
// verbatim from the source jar to the output jar (OpenRaw →
// CreateRaw, the same pattern restoreKotlinModuleEntries uses),
// with the CRC + sizes taken from the source's central directory.
// The output entry keeps the source's method and carries no data
// descriptor (a fresh header: flags stay clear, so no reader ever
// looks for one). recordOrigin mirrors the inflate path: only
// .class / .kotlin_module / .kotlin_builtins entries get an
// origin, so a later duplicate of any other admitted entry stays
// silent — but the extension gate admits only those three kinds,
// so in practice every entry here is recorded.
func (bc *BuildCommand) mergeJarEntryRaw(zw *zip.Writer, file *zip.File, jarPath string, addedPaths map[string]bool, addedClassOrigins map[string]mergedClassOrigin, recordOrigin bool) error {
	rc, err := file.OpenRaw()
	if err != nil {
		return err
	}
	// No Close: OpenRaw returns an io.Reader, not a ReadCloser
	// (the underlying reader closes with the archive).
	hdr := &zip.FileHeader{
		Name:               file.Name,
		Method:             file.Method,
		CRC32:              file.CRC32,
		CompressedSize64:   file.CompressedSize64,
		UncompressedSize64: file.UncompressedSize64,
	}
	// Fixed timestamp, not file.Modified (see mergeJarEntries).
	hdr.SetModTime(utils.ReproducibleTime())
	w, err := zw.CreateRaw(hdr)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, rc); err != nil {
		return err
	}
	addedPaths[file.Name] = true
	if recordOrigin {
		addedClassOrigins[file.Name] = mergedClassOrigin{jar: jarPath, crc: file.CRC32, size: file.UncompressedSize64}
	}
	return nil
}

// setStoredHeaderSizes puts a stored entry's CRC + sizes into its
// local header, so CreateRaw can write the header as-is with no
// data descriptor after the data. (CreateHeader always appends one,
// and Java's ZipInputStream refuses STORED entries with a
// descriptor — "only DEFLATED entries can have EXT descriptor" —
// so stored entries must go through CreateRaw with these fields
// set; deflated entries are unaffected, the writer computes their
// CRC + sizes through the compressor.)
func setStoredHeaderSizes(hdr *zip.FileHeader, data []byte) {
	hdr.CRC32 = crc32.ChecksumIEEE(data)
	hdr.CompressedSize64 = uint64(len(data))
	hdr.UncompressedSize64 = uint64(len(data))
}

// mergeKotlinRuntime bundles the Kotlin runtime libraries into the
// runtime jar for a Kotlin project that has not already merged the
// stdlib through its dependencies. The old template declared the
// stdlib under `compile_time:`, which is provided scope and never
// merges — those projects shipped with zero kotlin classes and
// crashed with NoClassDefFoundError on first use. The fallback
// resolves KotlinRuntimeJars(CompilerVersion) — the same jars the
// compile classpath uses — and merges them with the same rules as
// any dependency jar (no MIT filter: MIT ships no kotlin). It runs
// only when no stdlib class has merged yet, so a project that
// declares the stdlib under `dependencies:` (the fixed template
// shape) or pulls it in through a Kotlin-written compile dependency
// is untouched, and two stdlib versions can never mix in one jar.
// FP2-2: depsRefKotlin extends the fallback to a Java project whose
// merged dependencies reference kotlin/* — a Kotlin-written library
// whose POM scopes the stdlib as `provided` never merges it, so
// without the fallback the library's classes would ship with no
// stdlib behind them. The version is the configured compiler
// version (or the default when the project sets none).
func (bc *BuildCommand) mergeKotlinRuntime(cfg *config.Config, depsRefKotlin bool, zw *zip.Writer, addedPaths map[string]bool, addedClassOrigins map[string]mergedClassOrigin, compressMethod uint16, willShrink bool) error {
	// A8R4-01: key the fallback on keepKotlin, not on the config
	// flag. compile() flips keepKotlin for real .kt sources even
	// with no `kotlin:` key (R2-B4), so a no-key Kotlin project
	// whose stdlib sits under `compile_time:` reaches this
	// fallback exactly like the keyed shape — gating on
	// cfg.Kotlin.Enabled left it to fail at the stdlib gate
	// below instead.
	if !bc.keepKotlin && !depsRefKotlin {
		return nil
	}
	if addedPaths["kotlin/jvm/internal/Intrinsics.class"] {
		return nil
	}
	ktVer := cfg.Kotlin.CompilerVersion
	if ktVer == "" {
		ktVer = utils.DefaultKtVersion
	}
	jars, err := bc.lib.KotlinRuntimeJars(ktVer)
	if err != nil {
		// A4-L1: this fallback exists for exactly the case where
		// no box holds the stdlib — a Java project whose merged
		// dependency references kotlin/* while the stdlib is in
		// no box (local jar with no POM; remote dep with
		// provided/compileOnly stdlib). KotlinRuntimeJars has
		// no live resolution path for that project: the stock
		// kotlinc distribution is never downloaded, the
		// build-libs box never receives the stdlib, and the
		// sync only fetches it for Kotlin projects. So resolve
		// it on demand here, into the build-libs box like the
		// other dev coordinates, and retry once. A failed fetch
		// (offline, unresolvable) keeps the old behaviour: warn
		// and let the gate below fail loudly instead of
		// shipping an extension that crashes on first use.
		if ferr := bc.fetchKotlinStdlib(ktVer, cfg); ferr == nil {
			jars, err = bc.lib.KotlinRuntimeJars(ktVer)
		} else {
			bc.lgr.Dbg(fmt.Sprintf("On-demand Kotlin stdlib fetch failed: %v", ferr))
		}
	}
	if err != nil {
		// Warn, don't fail: the gate below decides. A Kotlin
		// project whose code never references kotlin/* (no Kotlin
		// sources at all) builds fine without the stdlib; a
		// project that needs it fails loudly there instead.
		bc.lgr.Warn(fmt.Sprintf("Could not resolve the Kotlin runtime libraries for version %s: %v — the Kotlin stdlib will not be bundled", ktVer, err))
		return nil
	}
	merged := false
	for _, jarPath := range jars {
		depZr, err := zip.OpenReader(jarPath)
		if err != nil {
			bc.lgr.Warn(fmt.Sprintf("Failed to read Kotlin runtime JAR: %s", jarPath))
			continue
		}
		if err := bc.mergeJarEntries(zw, depZr, jarPath, addedPaths, addedClassOrigins, cfg, nil, compressMethod, willShrink); err != nil {
			depZr.Close()
			return err
		}
		depZr.Close()
		merged = true
	}
	if merged {
		bc.lgr.Info(fmt.Sprintf("Kotlin standard library %s bundled in — App Inventor does not provide it", ktVer))
	}
	return nil
}

// fetchKotlinStdlib resolves org.jetbrains.kotlin:kotlin-stdlib:<ktVer>
// into the build-libs box on demand, through the built-in Maven
// engine (the same syncArtifacts path the sync uses for the other
// dev coordinates). The resolved closure lands in the shared box,
// so a later build — or a later project on the same machine —
// finds it through KotlinRuntimeJars without fetching again. The
// fetch is scoped to the stdlib coordinate only: no provided or
// project state changes, and last_sync.json is untouched (the
// stdlib is a build-time fallback, not a declared dependency).
func (bc *BuildCommand) fetchKotlinStdlib(ktVer string, cfg *config.Config) error {
	if bc.lib == nil || bc.lib.BuildLibsBox == nil {
		return fmt.Errorf("build-libs cache is unavailable")
	}
	var repos []string
	if cfg != nil {
		repos = cfg.Repositories
	}
	coord := "org.jetbrains.kotlin:kotlin-stdlib:" + ktVer
	dc := NewDepsCommand(bc.fs, bc.lgr, bc.lib)
	res := resolver.NewArtifactResolver(repos)
	wireResolverWarn(res, bc.lgr)
	defer res.CloseHttpConn()
	bc.lgr.Info("Resolving " + coord + " (Kotlin stdlib fallback)")
	coords := map[resolver.Scope][]string{resolver.ScopeCompile: {coord}}
	if _, err := dc.syncArtifacts(res, bc.lib.BuildLibsBox, coords, nil, true, false); err != nil {
		return err
	}
	// The fetch changed a box, so the memoized extension
	// closure is stale: clear it before anything re-resolves
	// (same hook as the compile-classpath cache in
	// buildCompileClasspath).
	bc.clearDepResolutionCaches()
	return nil
}

// checkKotlinStdlibGate fails the build loudly when any extension
// class symbolically references the Kotlin standard library but the
// merged jar carries no kotlin/* classes at all. The reference check
// reads the constant pool (CONSTANT_Class entries only): a kotlin
// name that appears merely as a Utf8 string — a suspend-lambda debug
// signature, a string literal — is not a reference and does not
// trip the gate. The gate runs after the merge, so it covers every
// shape that can lose the stdlib (old compile_time template,
// missing runtime jars, a filter regression), on every shrink path:
// R8 and ProGuard run after the merge and can only shrink what is
// there, never restore what is missing.
//
// refScan is the memoized Kotlin-reference scan (bc.kotlinRefScan,
// S14) — the merge already scanned these jars for the keepKotlin
// flip and the stdlib fallback, so the gate reuses that answer
// instead of walking every class a third time. A nil refScan scans
// directly (the tests use nil).
func checkKotlinStdlibGate(sourcesJarPath string, depJarPaths []string, addedPaths map[string]bool, ktVer string, refScan func([]string) (string, string, bool)) error {
	for name := range addedPaths {
		if strings.HasPrefix(name, "kotlin/") && strings.HasSuffix(name, ".class") {
			return nil
		}
	}
	zr, err := zip.OpenReader(sourcesJarPath)
	if err != nil {
		return fmt.Errorf("failed to re-open the compiled extension jar for the Kotlin stdlib check: %w", err)
	}
	defer zr.Close()
	for _, file := range zr.File {
		if file.FileInfo().IsDir() || !strings.HasSuffix(file.Name, ".class") {
			continue
		}
		rc, err := file.Open()
		if err != nil {
			continue
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil || !classRefsKotlin(data) {
			continue
		}
		return fmt.Errorf("extension class %s references the Kotlin standard library (kotlin/*) but no kotlin/* classes were merged into AndroidRuntime.jar — MIT's App Inventor runtime does not provide the stdlib, so the extension would crash with NoClassDefFoundError on first use; declare 'org.jetbrains.kotlin:kotlin-stdlib:%s' under dependencies: in aixfy.yml so it is bundled", file.Name, ktVer)
	}
	// FP2-2: the gate used to inspect only the extension's own
	// classes, so a Java project depending on a Kotlin-written
	// library (whose POM scopes the stdlib as `provided`, hence
	// never merged) passed the gate and shipped an extension that
	// crashed on first use. A merged dependency class referencing
	// kotlin/* trips the gate the same way — naming the class and
	// the jar it came from — unless the stdlib fallback above
	// already bundled it (in which case the addedPaths check at
	// the top returned nil). The scan is the memoized one when
	// the caller passes it (S14), so this is not a third walk.
	scan := mergedJarsRefKotlin
	if refScan != nil {
		scan = refScan
	}
	if refClass, refJar, found := scan(depJarPaths); found {
		return fmt.Errorf("dependency class %s (in %s) references the Kotlin standard library (kotlin/*) but no kotlin/* classes were merged into AndroidRuntime.jar — MIT's App Inventor runtime does not provide the stdlib, so the extension would crash with NoClassDefFoundError on first use; declare 'org.jetbrains.kotlin:kotlin-stdlib:%s' under dependencies: in aixfy.yml so it is bundled", refClass, kotlinRefJarLabel(refJar), ktVer)
	}
	return nil
}

// kotlinRefJarLabel names a jar in the gate error: an AAR's
// classes.jar is just "classes.jar" everywhere, so name its parent
// directory (the AAR's extracted stem, e.g.
// appcompat-1.7.0/classes.jar) instead — that names the shipped
// AAR (A3-M1), where the bare file name would say nothing. Any
// other jar keeps its file name.
func kotlinRefJarLabel(jarPath string) string {
	if filepath.Base(jarPath) == "classes.jar" {
		return filepath.Base(filepath.Dir(jarPath)) + "/classes.jar"
	}
	return filepath.Base(jarPath)
}

func (bc *BuildCommand) execDesugarer(sourcesJarPath string, cfg *config.Config) error {
	defer bc.profile("desugar", time.Now())
	// Sibling of the sources jar (build/debug/), never under
	// raw/files/: see packageSourcesJar — a --debug build used to
	// ship this file inside the .aix.
	outputJar := filepath.Join(filepath.Dir(sourcesJarPath), "sources.dsgr.jar")
	if err := bc.runDesugarer(sourcesJarPath, outputJar, cfg); err != nil {
		return err
	}
	// Install the desugared jar atomically (see replaceJarAtomic): a
	// failed copy must never ship a corrupt sources jar as success.
	if err := replaceJarAtomic(outputJar, sourcesJarPath); err != nil {
		return fmt.Errorf("failed to install desugared jar: %w", err)
	}
	// --debug keeps the desugarer's own output for inspection.
	if !bc.debugBuild {
		if err := os.Remove(outputJar); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to remove temporary desugar output %s: %w", outputJar, err)
		}
	}
	return nil
}

// runDesugarer runs the bundled desugarer (aixfy-desugar-core) on one
// jar: inputJar -> outputJar. Shared by execDesugarer (extension
// sources) and AAR repackaging (a repacked AAR's relocated
// classes.jar never enters the merged jar, so D8 never sees it —
// Rush desugars repacked AAR classes explicitly for the same reason).
// desugarBootclasspath resolves the bootclasspath entry for the
// desugarer JVM: the JDK's own runtime first (jmods on JDK 9+,
// rt.jar on a JDK 8 layout), falling back to the bundled
// tools/rt.jar when the JDK carries neither.
//
// R2-J3: the bundled rt.jar lands on the desugarer JVM's
// bootclasspath, so it is hash-checked against the signed tools
// manifest before use — like the ASM jar at the neighbouring site.
// A tampered rt.jar is a hard error, not a silent bootclasspath.
func (bc *BuildCommand) desugarBootclasspath() (string, error) {
	jh, _ := bc.fs.JavaHomeDir()
	bootclasspath := filepath.Join(jh, "jmods", "java.base.jmod")
	if _, err := os.Stat(filepath.Join(jh, "jre", "lib", "rt.jar")); err == nil {
		bootclasspath = filepath.Join(jh, "jre", "lib", "rt.jar")
	} else if _, err := os.Stat(filepath.Join(jh, "lib", "rt.jar")); err == nil {
		bootclasspath = filepath.Join(jh, "lib", "rt.jar")
	} else if path, err := bc.fs.ResolveFilePath("tools", "rt.jar"); err == nil {
		if err := verifyOwnJarFile(bc.fs, bc.lgr, path); err != nil {
			return "", err
		}
		bootclasspath = path
	}
	return bootclasspath, nil
}

func (bc *BuildCommand) runDesugarer(inputJar, outputJar string, cfg *config.Config) error {
	bootclasspath, err := bc.desugarBootclasspath()
	if err != nil {
		return err
	}

	provided, err := bc.providedDependencies(cfg)
	if err != nil {
		return fmt.Errorf("failed to list provided dependencies for the desugar classpath: %w", err)
	}
	extDeps, err := bc.extensionDependencies(cfg, false, true, true)
	if err != nil {
		return fmt.Errorf("failed to list extension dependencies for the desugar classpath: %w", err)
	}
	allDeps := append(provided, extDeps...)

	var classpathJars []string
	seen := make(map[string]bool)
	idx := make(map[string]*resolver.Artifact)
	for i := range allDeps {
		idx[allDeps[i].Coordinate] = &allDeps[i]
	}

	for _, art := range allDeps {
		jars, err := art.ClasspathJars(idx)
		if err != nil {
			// A partial desugar classpath would silently drop
			// classes the desugarer needs (D-P2-18): fail loudly.
			return err
		}
		for _, jar := range jars {
			if !seen[jar] && jar != "" {
				seen[jar] = true
				classpathJars = append(classpathJars, jar)
			}
		}
	}
	classpathJars = bc.deduplicateClasspathJars(classpathJars)

	desugarerArgs := []string{
		"--desugar_try_with_resources_if_needed",
		"--copy_bridges_from_classpath",
		"--bootclasspath_entry", getShortPath(bootclasspath),
		"--input", getShortPath(inputJar),
		"--output", getShortPath(outputJar),
	}
	for _, dep := range classpathJars {
		desugarerArgs = append(desugarerArgs, "--classpath_entry", getShortPath(dep))
	}
	desugarerArgs = append(desugarerArgs, "--min_sdk_version", fmt.Sprintf("%d", cfg.MinSDK))

	argsFile := filepath.Join(bc.fs.BuildFilesDir(), "desugar.args")
	if err := writeArgsFile(argsFile, desugarerArgs); err != nil {
		return err
	}

	tempDumpDir, err := os.MkdirTemp(bc.fs.BuildFilesDir(), "dump")
	if err != nil {
		return fmt.Errorf("failed to create desugar dump dir: %w", err)
	}
	defer os.RemoveAll(tempDumpDir)

	desugarJar, err := bc.lib.DesugarJar()
	if err != nil {
		return err
	}

	args := fastJVMArgs()
	javaMajor, err := bc.getJavaMajorVersionE()
	if err != nil {
		return fmt.Errorf("could not determine Java version (needed for --add-opens): %w", err)
	}
	if javaMajor >= 9 {
		args = append(args, "--add-opens", "java.base/java.lang.invoke=ALL-UNNAMED")
	}
	args = append(args,
		"-Djdk.internal.lambda.dumpProxyClasses="+tempDumpDir,
		"-cp", desugarJar,
		"com.riaddeveloper.aixfy.desugarcore.DesugarKt",
		argsFileRef(argsFile),
	)

	pr := &utils.ProcessRunner{LogCallback: bc.logLine, SlowNote: "Desugaring bytecode"}
	// Token "desugar": the desugar jar's main runs in this JVM.
	return pr.RunExecutableWithToken(bc.javaExe(), args, nil, jarsecurity.JarIDDesugar)
}

// jars for a shrinker (ProGuard, R8, or D8 --lib): the same list all
// three used to build inline, now shared so the stdlib collapse
// below applies to all of them at once. The Kotlin stdlib is
// collapsed to the version the extension actually ships (F6): when
// the resolved closure carries stdlib 1.9.25 (a Kotlin-written
// dependency's transitive) and the provided box carries 2.4.21, the
// 2.4.21 copy is dropped from the library jars, with a warning —
// the shrinker must resolve references against the shipped version,
// not a newer one the .aix will never contain. When the closure
// ships no stdlib, or the versions agree, the list is unchanged.
func (bc *BuildCommand) providedLibraryJars(cfg *config.Config, what string) ([]string, error) {
	// Memoized for one Run: R8, D8 and ProGuard each ask for the
	// same list after compile, and re-resolving the provided +
	// extension closures plus re-expanding the library jars is
	// pure waste — the boxes do not change between the calls.
	// The `what` name only feeds the error text; the list is
	// identical for every caller, and a failing first call aborts
	// the build, so a cached error never misnames a later step.
	if bc.libraryJarsCacheOK {
		return bc.libraryJarsCache, bc.libraryJarsCacheErr
	}
	provided, err := bc.providedDependencies(cfg)
	if err != nil {
		bc.libraryJarsCache, bc.libraryJarsCacheErr, bc.libraryJarsCacheOK = nil, fmt.Errorf("failed to list provided dependencies for the %s library classpath: %w", what, err), true
		return nil, bc.libraryJarsCacheErr
	}
	if closure, err := bc.extensionDependencies(cfg, false, false, true); err == nil {
		provided = dropSupersededProvidedStdlib(closure, provided, bc.warnOnce)
	}
	jars, err := bc.expandLibraryJars(provided, what)
	bc.libraryJarsCache, bc.libraryJarsCacheErr, bc.libraryJarsCacheOK = jars, err, true
	return jars, err
}

// mitLibraryJars returns the -libraryjar paths MIT's app build will
// actually have at runtime: the runtime/ jars, the cached AI2
// provided jars, and android.jar — deliberately NOT the project's
// own provided_dependencies / compile_time entries (see
// MitProvidedDependencies). The ProGuard split-strip trusts only
// these jars for its condition (b) (A-R2): a class whose only
// library copy lives in a user provided jar would vanish from the
// shipped .aix if stripped, so it must never be stripped.
func (bc *BuildCommand) mitLibraryJars(cfg *config.Config, what string) ([]string, error) {
	provided, err := bc.mitProvidedDependencies(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to list MIT-provided dependencies for the %s library classpath: %w", what, err)
	}
	return bc.expandLibraryJars(provided, what)
}

// expandLibraryJars flattens artifacts to their classpath jars,
// deduplicated, in order. A partial list would shrink against a
// classpath missing classes (D-P2-18): fail loudly.
func (bc *BuildCommand) expandLibraryJars(provided []resolver.Artifact, what string) ([]string, error) {
	var libraryJars []string
	seen := make(map[string]bool)
	idx := make(map[string]*resolver.Artifact)
	for i := range provided {
		idx[provided[i].Coordinate] = &provided[i]
	}
	for _, art := range provided {
		jars, err := art.ClasspathJars(idx)
		if err != nil {
			// A partial library-jars list would shrink against a
			// classpath missing classes (D-P2-18): fail loudly.
			return nil, fmt.Errorf("failed to resolve library jars for %s: %w", what, err)
		}
		for _, jar := range jars {
			if !seen[jar] && jar != "" {
				seen[jar] = true
				libraryJars = append(libraryJars, jar)
			}
		}
	}
	return libraryJars, nil
}

func (bc *BuildCommand) execProGuard(cfg *config.Config, artJarPath string) error {
	bc.inShrinker = true
	defer func() { bc.inShrinker = false }()
	optimizedJar := filepath.Join(filepath.Dir(artJarPath), "AndroidRuntime.optimized.jar")

	pgJars, err := bc.lib.PgJars()
	if err != nil {
		return err
	}

	androidJar, err := bc.lib.AndroidJarForConfig(cfg)
	if err != nil {
		return err
	}
	libraryJars, err := bc.libraryJarsTrio(cfg, "ProGuard", androidJar)
	if err != nil {
		return err
	}
	libraryJars = append([]string{androidJar}, libraryJars...)

	// ProGuard refuses to run when a library class extends or
	// implements a program class. FP1-1's scope promotion can
	// newly merge such a class into the program jar (a class MIT's
	// runtime already ships, e.g. the support-v4 AIDL interfaces
	// in NearbyShare) — strip exactly those classes first; the
	// library copy serves at runtime. See proguard_split.go.
	// Only MIT's runtime jars / android.jar count as the source
	// of a stripped class (A-R2): intersect the final
	// -libraryjars with the MIT-provided list, so a class whose
	// only library copy is a user provided_dependencies /
	// compile_time jar is never stripped — ProGuard then fails
	// loudly instead of shipping a .aix with the class missing.
	mitJars, err := bc.mitLibraryJars(cfg, "ProGuard")
	if err != nil {
		return err
	}
	mitSet := make(map[string]bool, len(mitJars))
	for _, j := range mitJars {
		mitSet[j] = true
	}
	var trustedJars []string
	for _, j := range libraryJars {
		if mitSet[j] {
			trustedJars = append(trustedJars, j)
		}
	}
	if err := bc.stripProguardSplitClasses(artJarPath, libraryJars, trustedJars); err != nil {
		return err
	}

	rules, err := bc.gatherProguardRules(cfg, artJarPath, libraryJars)
	if err != nil {
		return err
	}
	bc.captureShrinkState(artJarPath, rules)
	// Same classpath trim R8 gets (T8): ProGuard indexes every
	// -libraryjar it is handed, and the unreachable MIT runtime
	// jars are pure load time. android.jar stays first and
	// unpruned, exactly as on the R8 path.
	libraryJars = append([]string{androidJar},
		bc.trimR8Classpath(artJarPath, androidJar, libraryJars[1:], rules)...)
	// Keep ProGuard from ever naming an obfuscated class `R` (see
	// proguard_dictionary.go): a class renamed to `R` in a package
	// that has resources collides with the real resource `R` class
	// `aixfy apk` generates for that package, and D8 then fails
	// with "defined multiple times". The dictionary is ProGuard-only
	// — R8's generated names never contain an uppercase `R`, so the
	// shared rule set (and the --r8 pin) is left untouched.
	dictPath, err := writeProguardClassDictionary(bc.fs.BuildFilesDir())
	if err != nil {
		return err
	}
	defer os.Remove(dictPath)
	rules = append(rules, "-classobfuscationdictionary "+getShortPath(dictPath))
	// The effective rules file is KEPT, not deleted: it is the
	// only record of exactly what the shrinker was told — the
	// author's own rules plus every default and generated keep.
	// It lives under .AIXFY/build/files/ and is overwritten on
	// the next build; it never enters the .aix.
	tempRulesFile := filepath.Join(bc.fs.BuildFilesDir(), "proguard-rules.pro")
	if err := os.WriteFile(tempRulesFile, []byte(strings.Join(rules, "\n")), 0644); err != nil {
		return err
	}
	bc.lgr.Info(fmt.Sprintf("Keep rules: %s (%d rules)", displayPath(bc.fs.Cwd, tempRulesFile), countShrinkerRules(rules)))

	// The mapping ProGuard writes (-printmapping) is the only way
	// to read a crash report from this build afterwards: it maps
	// every obfuscated name back to its original. It is written
	// to the build files dir here and published next to the .aix
	// by assemble() (see publishShrinkMapping) — never into the
	// .aix itself, which would cost Designer bytes for a file MIT
	// never reads.
	mappingPath := filepath.Join(bc.fs.BuildFilesDir(), "mapping.txt")
	// fastJVMArgs: same reason as R8 (see r8JavaArgs) — the
	// capped JIT keeps ProGuard's own threads from fighting C2
	// compiler threads for cores on a CPU-starved machine.
	// Pinned by TestShrinkerJavaArgs.
	args := proguardJavaArgs(pgJars, libraryJars, artJarPath, optimizedJar, tempRulesFile, mappingPath)

	// A5-L1: snapshot the .kotlin_module files before ProGuard
	// runs, exactly like execR8 does — ProGuard rewrites every
	// module it cannot parse down to its 20-byte header, so
	// without the snapshot the shipped jar's modules are gutted.
	// The snapshot is taken after the split-strip above, so the
	// pre-shrink class list describes exactly what ProGuard sees.
	snapT0 := time.Now()
	snap, err := bc.snapshotKotlinBeforeShrink(artJarPath)
	bc.profileNested("r8 snapshot", snapT0)
	if err != nil {
		return err
	}

	// ProGuard output cache (proguard_cache.go): unchanged
	// shrink inputs reuse the exact jar + mapping the last full
	// run produced, like the R8 cache. A hit replays the Kotlin
	// metadata-loss warning against the installed jar and the
	// snapshot above, so it warns exactly like a full run.
	pgCacheKey := ""
	if key, kerr := bc.computeProguardCacheKey(artJarPath, rules, dictPath, pgJars, libraryJars, bc.r8CacheJDKString()); kerr != nil {
		bc.lgr.Dbg(fmt.Sprintf("ProGuard cache disabled for this build (%v) — running ProGuard", kerr))
	} else {
		pgCacheKey = key
		if bc.tryProguardCacheHit(pgCacheKey, artJarPath, mappingPath) {
			bc.warnIfShrinkerLostKotlinMetadata(artJarPath, snap, "ProGuard")
			return nil
		}
	}

	var pgLines []string
	pr := &utils.ProcessRunner{LogCallback: func(line string) {
		pgLines = append(pgLines, line)
		bc.logLine(line)
	}, SlowNote: "Shrinking bytecode with ProGuard"}
	pgT0 := time.Now()
	if err := pr.RunExecutable(bc.javaExe(), args, nil); err != nil {
		// ProGuard 7.10.0's optimizer can crash with an NPE
		// (SimpleEnumUseSimplifier) when a program class was
		// stripped because a library jar carries the same class
		// — a Gson dependency against MIT's bundled gson-2.1 is
		// the proven case. Shrinking/obfuscating without the
		// optimizer still produces a correct, smaller .aix, so
		// retry once with -dontoptimize instead of failing the
		// whole build on a shrinker bug.
		if !proguardOptimizerCrash(pgLines) {
			return err
		}
		bc.lgr.Warn("ProGuard's optimizer crashed on this project — retrying with -dontoptimize (shrinking and obfuscation still run)")
		pgLines = nil
		if err := pr.RunExecutable(bc.javaExe(), append(args, "-dontoptimize"), nil); err != nil {
			return err
		}
	}
	bc.profile("proguard run", pgT0)

	// A shrunk build without its mapping is a broken promise:
	// the .aix would ship obfuscated with nothing to retrace it
	// with. ProGuard with -printmapping always writes the file,
	// so a missing one means the shrinker misbehaved — fail
	// loudly instead of publishing an untraceable build.
	if _, err := os.Stat(mappingPath); err != nil {
		return fmt.Errorf("ProGuard ran but wrote no mapping file at %s (%v) — the shrunk build cannot be retraced without it", mappingPath, err)
	}
	bc.shrinkMapping = mappingPath

	// Install the optimized jar atomically (see replaceJarAtomic): a
	// failed copy must never ship a corrupt/unshrunk jar as success.
	if err := replaceJarAtomic(optimizedJar, artJarPath); err != nil {
		return fmt.Errorf("failed to install ProGuard output: %w", err)
	}
	if err := os.Remove(optimizedJar); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove temporary ProGuard output %s: %w", optimizedJar, err)
	}
	// A5-L1: re-add the snapshotted .kotlin_module files ProGuard
	// gutted (A5-L2 staleness drop included when reflect ships),
	// and the A5-M1 backstop warning if the metadata is gone
	// although some went in.
	if err := bc.restoreKotlinModulesAfterShrink(artJarPath, snap, "ProGuard"); err != nil {
		return err
	}
	bc.warnIfShrinkerLostKotlinMetadata(artJarPath, snap, "ProGuard")
	if err := bc.finishShrinkSafety(artJarPath); err != nil {
		return err
	}
	if pgCacheKey != "" {
		bc.storeProguardCacheResult(pgCacheKey, artJarPath, mappingPath)
	}
	return nil
}

// stripOptimizeEntries is the -o size pass over the merged
// jar, before shrinking/dexing: JPMS module-info descriptors
// (meaningless on Android, leaked in from dependency jars) and
// — only when kotlin-reflect does not ship — the Kotlin
// .kotlin_builtins/.kotlin_module metadata files, which
// nothing in the shipped stack reads at runtime (reflect is
// their only reader; @Metadata annotations are already
// stripped on the same gate). On a fresh Kotlin project those
// files are ~16 KB of the ~23 KB .aix. Without -o nothing is
// stripped, so every existing output stays byte-identical.
func (bc *BuildCommand) stripOptimizeEntries(artJarPath string) error {
	reflectPresent := bc.kotlinReflectPresent(artJarPath)
	zr, err := zip.OpenReader(artJarPath)
	if err != nil {
		return err
	}
	strip := make(map[string]bool)
	var stripBytes int64
	for _, f := range zr.File {
		name := f.Name
		lower := strings.ToLower(name)
		base := lower
		if i := strings.LastIndex(lower, "/"); i >= 0 {
			base = lower[i+1:]
		}
		if base == "module-info.class" ||
			(!reflectPresent && (strings.HasSuffix(lower, ".kotlin_builtins") || strings.HasSuffix(lower, ".kotlin_module"))) {
			strip[name] = true
			stripBytes += int64(f.CompressedSize64)
		}
	}
	zr.Close()
	if len(strip) == 0 {
		return nil
	}
	if err := stripClassesFromJar(artJarPath, strip); err != nil {
		return err
	}
	bc.lgr.Info(fmt.Sprintf("Optimize: dropped %d entr%s nothing reads at runtime (%.1f KB in the merged jar)", len(strip), map[bool]string{true: "y", false: "ies"}[len(strip) == 1], float64(stripBytes)/1024))
	return nil
}

// proguardOptimizerCrash reports whether ProGuard died inside
// its optimizer (the SimpleEnumUseSimplifier NPE), the one
// failure execProGuard retries with -dontoptimize.
func proguardOptimizerCrash(lines []string) bool {
	for _, line := range lines {
		if strings.Contains(line, "NullPointerException") && strings.Contains(line, "proguard.optimize") {
			return true
		}
	}
	return false
}

func (bc *BuildCommand) execD8(cfg *config.Config, artJarPath string) error {
	r8Jar, err := bc.lib.R8Jar()
	if err != nil {
		return err
	}

	androidJar, err := bc.lib.AndroidJarForConfig(cfg)
	if err != nil {
		return err
	}

	args := append(fastJVMArgs(),
		"-cp", r8Jar,
		"com.android.tools.r8.D8",
		"--min-api", fmt.Sprintf("%d", cfg.MinSDK),
		"--lib", getShortPath(androidJar),
	)

	// --lib takes jars, not raw .aar files: resolve the provided
	// dependencies to their classpath jars, exactly like R8/ProGuard
	// do (same dedup, same android.jar overlap filter). A raw .aar
	// passed as --lib made D8 resolve the wrong classes — or fail.
	dedupT0 := time.Now()
	libraryJars, err := bc.libraryJarsTrio(cfg, "D8", androidJar)
	if err != nil {
		return err
	}
	bc.profile("dex dedup scan", dedupT0)
	// When R8 shrank this build, its classpath trim already
	// computed the library jars reachable from the merged
	// program (plus the rules' names); the shrunk jar D8
	// dexes is a subset of that program, so D8 needs no
	// library jar outside the trimmed set. Handing D8 the
	// full ~78-jar closure made it index dozens of jars
	// nothing references — measured on AdMob (78 -> 22 lib
	// jars) cold D8 7.1-10.3s -> 6.6-7.0s sandbox, dex
	// byte-identical. The dex cache key covers the lib list,
	// so this misses once and can never serve a stale hit.
	// No R8 this build (ProGuard / no shrink): full list,
	// exactly as before.
	if bc.r8TrimmedLibraryJars != nil {
		keep := make(map[string]bool, len(bc.r8TrimmedLibraryJars))
		for _, lib := range bc.r8TrimmedLibraryJars {
			keep[lib] = true
		}
		trimmed := libraryJars[:0]
		for _, lib := range libraryJars {
			if keep[lib] {
				trimmed = append(trimmed, lib)
			}
		}
		if len(trimmed) < len(libraryJars) {
			bc.lgr.Dbg(fmt.Sprintf("D8 --lib: passing %d of %d library jars (the R8 classpath trim's reachable set; the shrunk program references nothing in the rest)", len(trimmed), len(libraryJars)))
		}
		libraryJars = trimmed
	}
	for _, lib := range libraryJars {
		args = append(args, "--lib", getShortPath(lib))
	}

	// desugar_jdk_libs: deliberately NOT passed to D8. D8 with
	// --desugared-lib rewrites program references (java.time,
	// java.util.stream, ...) to j$.* but bundles NO j$
	// implementations into the dex — the dex then references
	// classes that exist nowhere, so the extension crashes with
	// NoClassDefFoundError in the Companion on every device
	// (verified live 2026-11-22: a desugar fixture's classes.dex
	// called Lj$/time/LocalDate; with zero j$ class definitions).
	// And the j$ classes cannot be bundled into AndroidRuntime.jar
	// instead: D8 refuses to merge a dex containing j$.* classes
	// with ordinary program classes ("Merging DEX file containing
	// classes with prefix 'j$.' with other classes ... is not
	// allowed" — verified live on the same fixture, and by design:
	// j$ classes belong in a separate dex produced by L8, which
	// the .aix format has no slot for and MIT's build server never
	// runs). MIT's server dexes AndroidRuntime.jar with no
	// --desugared-lib at all (zero hits for "desugar"/"j$" in
	// appinventor-sources buildserver/), so the jar must keep its
	// real java.time references: they work on API 26+ (API 24+
	// for streams) and fail below, exactly like the server-built
	// APK. Passing --desugared-lib here would only make the
	// Companion dex worse than the server dex. See the
	// DesugarJdkLibs doc in pkg/config/config.go.

	args = append(args, "--release")
	// D8 desugaring is always on. Passing --no-desugaring breaks any
	// input with lambdas or method references below API 26, and every
	// modern dependency ships those (play-services-ads failed dexing
	// with "Invoke-customs are only supported starting with Android O").
	// The `desugar` setting only controls the bundled ASM desugarer
	// on sources, never D8.
	//
	// classes.jar is NOT a duplicate of AndroidRuntime.jar, and it
	// must stay in the .aix even though the build server never reads
	// it: it is the DEX the MIT AI2 Companion loads for live testing.
	// The server builds APKs from files/AndroidRuntime.jar only
	// (GenerateClasses / RunD8 / RunMultidex all read
	// <extCompDir>/files/AndroidRuntime.jar; the only classes.jar the
	// buildserver knows is the one inside an .aar). But the Companion
	// loads <extCompDir>/classes.jar as dex — ReplForm.loadComponents
	// throws "Extension does not exist" without it, and AssetFetcher
	// special-cases .../external_comps/.../classes.jar (renaming it to
	// <extension>.jar on Android 14+). Removing it would save ~19% of
	// a small .aix and break Companion testing of every extension.
	// Verified 2026-11-19 against appinventor-sources; do not remove
	// without a live Companion test proving otherwise.
	outputPath := filepath.Join(bc.fs.BuildRawDir(), "classes.jar")
	args = append(args,
		"--output", getShortPath(outputPath),
		getShortPath(artJarPath),
	)

	// The args file is written before the cache check, so the
	// record of the exact dex invocation exists on a hit too.
	d8ArgsFile, argsErr := bc.writeD8ArgsFile(cfg, androidJar, libraryJars, artJarPath)
	toolsJar, toolsErr := bc.lib.DaemonToolsJar()

	// Dex output cache (see dex_cache.go): checked before the
	// daemon and the cold spawn alike, so a hit needs no
	// daemon and daemon/cold builds share entries. The key
	// covers everything that can change the dex bytes; a key
	// that cannot be computed disables the cache for this
	// build (D8 runs as before) — never a build failure. D8's
	// log lines are captured on a miss and replayed on a hit,
	// so warnings print exactly like a real run.
	cacheKey := ""
	if key, kerr := bc.computeDexCacheKey(artJarPath, cfg.MinSDK, r8Jar, androidJar, libraryJars, toolsJar, bc.r8CacheJDKString()); kerr != nil {
		bc.lgr.Dbg(fmt.Sprintf("Dex cache disabled for this build (%v) — running D8", kerr))
	} else {
		cacheKey = key
		hitT0 := time.Now()
		if bc.tryDexCacheHit(cacheKey, outputPath) {
			bc.profile("dex d8 run", hitT0)
			return nil
		}
	}
	var dexLines []string
	captureLine := func(line string) {
		dexLines = append(dexLines, line)
		bc.logLine(line)
	}

	// Warm D8 daemon first: a running daemon dexes in-process
	// in ~100ms; when it is unavailable this falls through to
	// the cold spawn below, so a daemon failure never breaks a
	// build. A daemon dex failure (served=true) returns here and
	// is never retried cold. The daemon reads the same D8
	// arguments from an args file (d8.args, kept next to
	// r8.args as the record of the exact dex invocation); the
	// cold spawn keeps its inline argv, unchanged.
	if argsErr == nil {
		if toolsErr == nil {
			if javaMajor, merr := bc.getJavaMajorVersionE(); merr == nil {
				if served, serr := bc.tryD8DaemonCompile(toolsJar, r8Jar, javaMajor, d8ArgsFile, captureLine); served {
					if serr == nil && cacheKey != "" {
						bc.storeDexCacheResult(cacheKey, outputPath, dexLines)
					}
					return serr
				}
			} else {
				bc.lgr.Dbg(fmt.Sprintf("D8 daemon unavailable: cannot determine Java version (%v) — dexing cold", merr))
			}
		} else {
			bc.lgr.Dbg(fmt.Sprintf("D8 daemon unavailable: %v — dexing cold", toolsErr))
		}
	} else {
		bc.lgr.Dbg(fmt.Sprintf("D8 daemon unavailable: cannot write the dex args file (%v) — dexing cold", argsErr))
	}

	pr := &utils.ProcessRunner{LogCallback: captureLine, SlowNote: "Generating DEX bytecode with D8"}
	d8T0 := time.Now()
	err = pr.RunExecutable(bc.javaExe(), args, nil)
	bc.profile("dex d8 run", d8T0)
	if err == nil && cacheKey != "" {
		bc.storeDexCacheResult(cacheKey, outputPath, dexLines)
	}
	return err
}

// writeD8ArgsFile writes the D8 invocation for the warm daemon:
// the exact D8 arguments execD8 passes on the cold command
// line, minus the JVM flags, -cp and main class (the daemon JVM
// already runs D8). One arg per line, same format as the javac
// args files; the daemon parses it with ArgsFile. The file is
// kept under .AIXFY/build/files/ next to r8.args, as the record
// of the exact dex invocation. The cold path does not read it —
// its argv is unchanged.
func (bc *BuildCommand) writeD8ArgsFile(cfg *config.Config, androidJar string, libraryJars []string, artJarPath string) (string, error) {
	args := []string{
		"--min-api", fmt.Sprintf("%d", cfg.MinSDK),
		"--lib", getShortPath(androidJar),
	}
	for _, lib := range libraryJars {
		args = append(args, "--lib", getShortPath(lib))
	}
	args = append(args,
		"--release",
		"--output", getShortPath(filepath.Join(bc.fs.BuildRawDir(), "classes.jar")),
		getShortPath(artJarPath),
	)
	argsFile := filepath.Join(bc.fs.BuildFilesDir(), "d8.args")
	if err := writeArgsFile(argsFile, args); err != nil {
		return "", err
	}
	return argsFile, nil
}

func (bc *BuildCommand) execR8(cfg *config.Config, artJarPath string) error {
	bc.inShrinker = true
	defer func() { bc.inShrinker = false }()
	// Snapshot the Kotlin module metadata before R8 runs: R8 drops
	// .kotlin_module resources from its output, and its pg-compat
	// parser rejects -keepresourcefiles, so no rule can keep them
	// (NDK audit P1-1). The snapshot is re-added to the shrunk jar
	// below. The modules are tiny (a few hundred bytes each). The
	// same snapshot carries the pre-shrink class list and
	// @Metadata count, so the post-shrink restore can drop modules
	// the shrinker made stale (A5-L2) and verify the metadata
	// survived (A5-M1).
	snap, err := bc.snapshotKotlinBeforeShrink(artJarPath)
	if err != nil {
		return err
	}

	r8Jar, err := bc.lib.R8Jar()
	if err != nil {
		return err
	}

	androidJar, err := bc.lib.AndroidJarForConfig(cfg)
	if err != nil {
		return err
	}

	trioT0 := time.Now()
	libraryJars, err := bc.libraryJarsTrio(cfg, "R8", androidJar)
	bc.profileNested("r8 library trio", trioT0)
	if err != nil {
		return err
	}

	rulesT0 := time.Now()
	rules, err := bc.gatherProguardRules(cfg, artJarPath, libraryJars)
	bc.profileNested("r8 gather rules", rulesT0)
	if err != nil {
		return err
	}
	bc.captureShrinkState(artJarPath, rules)

	// T8: drop the --classpath jars nothing in the merged jar can
	// reach (see r8_classpath_trim.go). R8 indexes every jar it is
	// given, and the full MIT runtime closure is most of a
	// cache-miss run; the reachable subset gives it the same
	// hierarchy picture for every type the program touches. The
	// trimmed list is what r8.args records and what the T1 cache
	// key below covers, so a trim change misses once and can never
	// serve a stale hit. Any doubt inside the trim returns the
	// full list unchanged.
	libraryJars = bc.trimR8Classpath(artJarPath, androidJar, libraryJars, rules)
	bc.r8TrimmedLibraryJars = libraryJars

	// Write rules to a temporary rules file
	tempRulesFile := filepath.Join(bc.fs.BuildFilesDir(), "r8-rules.pro")
	rulesBytes := []byte(strings.Join(rules, "\n"))
	if err := os.WriteFile(tempRulesFile, rulesBytes, 0644); err != nil {
		return err
	}
	// The effective rules file is KEPT, not deleted: it is the
	// only record of exactly what the shrinker was told — the
	// author's own rules plus every default and generated keep.
	// It lives under .AIXFY/build/files/ and is overwritten on
	// the next build; it never enters the .aix.
	bc.lgr.Info(fmt.Sprintf("Keep rules: %s (%d rules)", displayPath(bc.fs.Cwd, tempRulesFile), countShrinkerRules(rules)))

	// R8 shrinks the merged jar the same way ProGuard does: it writes a
	// JAR of shrunk classes (a .jar --output means class files, not DEX),
	// which replaces the merged jar in place. The DEX (classes.jar) is
	// produced afterwards by D8, exactly like the ProGuard path. Writing
	// only the DEX here used to leave the unshrunk 14 MB jar in the .aix,
	// defeating the whole point of shrinking.
	shrunkJar := filepath.Join(filepath.Dir(artJarPath), "AndroidRuntime.r8.jar")

	// The mapping R8 writes (--pg-map-output) is the only way to
	// read a crash report from this build afterwards: it maps
	// every obfuscated name back to its original. It is written
	// to the build files dir here and published next to the .aix
	// by assemble() (see publishShrinkMapping) — never into the
	// .aix itself, which would cost Designer bytes for a file MIT
	// never reads.
	mappingPath := filepath.Join(bc.fs.BuildFilesDir(), "mapping.txt")

	// Construct args
	r8Args := []string{
		// --classfile is essential: without it R8 writes DEX (a jar
		// containing classes.dex), and the App Inventor build server
		// needs .class files in AndroidRuntime.jar for its compile
		// classpath. With --classfile the output jar holds the shrunk
		// classes, and D8 dexes them afterwards.
		"--classfile",
		"--lib", getShortPath(androidJar),
		"--release",
	}
	// R8 desugaring is always on, for the same reason as D8 above:
	// --no-desugaring breaks modern dependencies below API 26.
	for _, cp := range libraryJars {
		r8Args = append(r8Args, "--classpath", getShortPath(cp))
	}
	r8Args = append(r8Args,
		"--output", getShortPath(shrunkJar),
		"--pg-map-output", getShortPath(mappingPath),
		"--pg-compat",
		"--pg-conf", getShortPath(tempRulesFile),
		getShortPath(artJarPath),
	)

	argsFile := filepath.Join(bc.fs.BuildFilesDir(), "r8.args")
	if err := writeArgsFile(argsFile, r8Args); err != nil {
		return err
	}
	// Kept next to the rules file: the exact R8 invocation, so a
	// shrinker failure can be reproduced by hand.

	// T1: R8 output cache (see r8_cache.go). The key covers
	// everything that can change the shrunk bytes; a hit installs
	// the cached shrunk jar + mapping and skips the R8 run, the
	// Kotlin-module restore and the debug strip entirely. A key
	// that cannot be computed disables the cache for this build
	// (R8 runs as before) — never a build failure. A hit replays
	// the Kotlin metadata-loss warning against the installed jar
	// and the pre-shrink snapshot above, so it warns exactly like
	// a full run would.
	cacheKey := ""
	r8KeyT0 := time.Now()
	r8Key, r8KeyErr := bc.computeR8CacheKey(artJarPath, rulesBytes, r8Jar, androidJar, libraryJars, bc.r8CacheJDKString())
	bc.profileNested("r8 cache key", r8KeyT0)
	if key, err := r8Key, r8KeyErr; err != nil {
		bc.lgr.Dbg(fmt.Sprintf("R8 cache disabled for this build (%v) — running R8", err))
	} else {
		cacheKey = key
		hitT0 := time.Now()
		if bc.tryR8CacheHit(cacheKey, artJarPath, mappingPath) {
			bc.profile("r8 run", hitT0)
			bc.warnIfShrinkerLostKotlinMetadata(artJarPath, snap, "R8")
			return nil
		}
	}

	// Warm R8 daemon first (T7): a running daemon shrinks
	// in-process with R8's code already loaded and JIT-compiled
	// (~3s sandbox faster on a cache-miss shrink, measured —
	// see r8_daemon.go); when it is unavailable this falls
	// through to the cold spawn below, so a daemon failure
	// never breaks a build. A daemon shrink failure
	// (served=true) returns here and is never retried cold.
	// The daemon reads the same r8.args file the cold spawn
	// passes as @file.
	if toolsJar, jerr := bc.lib.DaemonToolsJar(); jerr == nil {
		if javaMajor, merr := bc.getJavaMajorVersionE(); merr == nil {
			if served, serr := bc.tryR8DaemonCompile(toolsJar, r8Jar, javaMajor, argsFile); served {
				if serr != nil {
					return serr
				}
				return bc.finishR8Shrink(artJarPath, shrunkJar, mappingPath, snap, cacheKey)
			}
		} else {
			bc.lgr.Dbg(fmt.Sprintf("R8 daemon unavailable: cannot determine Java version (%v) — shrinking cold", merr))
		}
	} else {
		bc.lgr.Dbg(fmt.Sprintf("R8 daemon unavailable: %v — shrinking cold", jerr))
	}

	args := r8JavaArgs(r8Jar, argsFile)

	// fastJVMArgs (-XX:TieredStopAtLevel=1) caps the JIT at C1:
	// on a CPU-starved machine the C2 compiler threads steal
	// cores from R8's own worker threads and the run takes ~2x
	// longer (D8 proved it live: 22s default-tiered vs 8s capped
	// on the AdMob shrunk jar, byte-identical output; AdMob R8
	// itself: ~65s -> ~32s). R8 is a long run, but its threads
	// are the work — C2's wins never repay the contention here,
	// same as D8. Pinned by TestShrinkerJavaArgs.
	pr := &utils.ProcessRunner{LogCallback: bc.logLine, SlowNote: "Shrinking bytecode with R8"}
	r8T0 := time.Now()
	if err := pr.RunExecutable(bc.javaExe(), args, nil); err != nil {
		return err
	}
	bc.profile("r8 run", r8T0)
	return bc.finishR8Shrink(artJarPath, shrunkJar, mappingPath, snap, cacheKey)
}

// finishR8Shrink is everything after a successful R8 run,
// shared by the cold spawn and the warm daemon (T7): mapping
// check, install, Kotlin-module restore, debug strip, metadata
// warning, and the T1 output-cache store.
func (bc *BuildCommand) finishR8Shrink(artJarPath, shrunkJar, mappingPath string, snap *kotlinShrinkSnapshot, cacheKey string) error {
	// A shrunk build without its mapping is a broken promise:
	// the .aix would ship obfuscated with nothing to retrace it
	// with. R8 with --pg-map-output always writes the file, so a
	// missing one means the shrinker misbehaved — fail loudly
	// instead of publishing an untraceable build.
	if _, err := os.Stat(mappingPath); err != nil {
		return fmt.Errorf("R8 ran but wrote no mapping file at %s (%v) — the shrunk build cannot be retraced without it", mappingPath, err)
	}
	bc.shrinkMapping = mappingPath

	// Install the shrunk jar atomically (temp file + rename, so a
	// failed copy never ships a corrupt/unshrunk jar as success),
	// but do NOT normalize it: R8's output is already reproducible
	// — it preserves the merged jar's pinned 1980-01-01 timestamps,
	// and two identical baseline builds are byte-identical (PropTest
	// --r8 twice, AdMob twice, same sha256). Normalizing would only
	// strip R8's data descriptors/extra fields, which costs ~7 KB in
	// the final .aix for zero reproducibility gain. ProGuard is the
	// opposite case and keeps the normalize path (see execProGuard):
	// its output demonstrably stamps wall-clock entry times (S-1).
	if err := copyFile(shrunkJar, artJarPath); err != nil {
		return fmt.Errorf("failed to install R8 output: %w", err)
	}
	if err := os.Remove(shrunkJar); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove temporary R8 output %s: %w", shrunkJar, err)
	}
	// Re-add the .kotlin_module resources R8 dropped (see the
	// snapshot above). Only for Kotlin projects; Java builds never
	// enter this branch, so their shrunk jar stays byte-identical.
	// With kotlin-reflect present the restore also drops modules
	// whose classes R8 renamed or removed (A5-L2).
	if err := bc.restoreKotlinModulesAfterShrink(artJarPath, snap, "R8"); err != nil {
		return err
	}
	// Strip SourceFile / SourceDebugExtension / LineNumberTable /
	// LocalVariableTable debug attributes from the shrunk classes.
	// R8 cannot do this itself:
	// `-keepattributes !SourceFile,!LineNumberTable` parses but is
	// a no-op (R8's pg-compat parser accepts `!` and
	// ProguardKeepAttributes.update() only lets `!` block a later
	// wildcard), and an explicit -keepattributes allowlist that
	// omits them still leaves LineNumberTable in both --classfile
	// and DEX output, in both --pg-compat and full mode — R8
	// keeps line numbers for retracing through its debug-info
	// pipeline, and InternalOptions never consults
	// keepAttributes.lineNumberTable at all (verified live against
	// the bundled R8 9.5.33, 2026-11-26; see
	// ~/workspace/aixfy-cli-go-analysis/r8-strip/). The ASM
	// SKIP_DEBUG pass is therefore the mechanism: it drops exactly
	// those five attributes and nothing else — annotations,
	// Signature, InnerClasses and StackMapTable pass through when
	// present. (On real R8 output they mostly are not present:
	// the R8 rules keep only RuntimeVisibleAnnotations, so shipped
	// classes carry no Signature/InnerClasses/Exceptions for the
	// strip to preserve. The guarantee is that the strip does not
	// remove them, proved on synthetic input by the unit test —
	// not that R8 emits them.)
	// Measured on AdMob's shrunk jar: 1,568,904 B -> 1,230,983 B
	// (-337,921 B). Tradeoff, deliberate: stack traces from the
	// shipped extension lose file names and line numbers (class
	// and method still report) — the same tradeoff the ProGuard
	// path already ships, since ProGuard strips these attributes
	// by default. The names are recoverable, though: the shrink
	// mapping is saved next to the .aix (see publishShrinkMapping),
	// so `aixfy retrace` maps the obfuscated names back to the
	// originals. The same pass also drops unneeded
	// kotlin.Metadata annotations (NEW-13, see strip_debug.go) —
	// on this path only as a backstop: the pre-shrink strip in
	// Run already removed them before R8 ran, so only
	// @Serializable classes still carry any.
	if err := bc.stripDebugAttributes(artJarPath); err != nil {
		return fmt.Errorf("failed to strip debug attributes from R8 output: %w", err)
	}
	// A5-M1 backstop: the strip above keeps @Metadata when
	// kotlin-reflect is present, so a jar that went in with
	// metadata and comes out with none lost it in R8 itself —
	// say so loudly instead of shipping the green build the
	// pre-shrink strip log just promised.
	bc.warnIfShrinkerLostKotlinMetadata(artJarPath, snap, "R8")
	if err := bc.finishShrinkSafety(artJarPath); err != nil {
		return err
	}
	// T1: persist the finished output (final jar bytes + mapping)
	// under the cache key for the next unchanged rebuild.
	// Best-effort: a store failure only costs the next build a
	// re-run of R8.
	if cacheKey != "" {
		bc.storeR8CacheResult(cacheKey, artJarPath, mappingPath)
	}
	return nil
}

// readKotlinModuleEntries snapshots the .kotlin_module resources out
// of a jar (entry name -> bytes).
func readKotlinModuleEntries(jarPath string) (map[string][]byte, error) {
	return readKotlinResourceEntries(jarPath, ".kotlin_module")
}

// readKotlinBuiltinsEntries snapshots the *.kotlin_builtins
// resources out of a jar (entry name -> bytes). A6-M1: the merge
// admits them, but both shrinkers drop non-class resources they
// are not told about (R8) or rewrite what they cannot parse
// (ProGuard), so without this snapshot the merge fix would be
// undone one step later, exactly the way A5-L1 was.
func readKotlinBuiltinsEntries(jarPath string) (map[string][]byte, error) {
	return readKotlinResourceEntries(jarPath, ".kotlin_builtins")
}

// readKotlinResourceEntries snapshots the resources in a jar whose
// names end with the given suffix (entry name -> bytes).
func readKotlinResourceEntries(jarPath string, suffix string) (map[string][]byte, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	entries := make(map[string][]byte)
	for _, file := range zr.File {
		if file.FileInfo().IsDir() {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(file.Name), suffix) {
			continue
		}
		rc, err := file.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		entries[file.Name] = data
	}
	return entries, nil
}

// mergedJarsContainKotlin reports whether any of the jars about to be
// merged into AndroidRuntime.jar carries Kotlin code: a
// META-INF/*.kotlin_module entry, or the kotlin.Metadata class itself
// (A-P2-1). A Java project whose dependencies include Kotlin code —
// a Kotlin-written library, or kotlin-stdlib arriving transitively —
// needs the Kotlin metadata keeps even though the project itself has
// no Kotlin sources. Only entry names are read (no decompression),
// and a jar that cannot be opened is skipped: the merge loop fails
// loudly on it moments later, so this never hides a corrupt jar.
func mergedJarsContainKotlin(jarPaths []string) bool {
	for _, jarPath := range jarPaths {
		zr, err := zip.OpenReader(jarPath)
		if err != nil {
			continue
		}
		found := false
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			if strings.HasSuffix(strings.ToLower(f.Name), ".kotlin_module") || f.Name == "kotlin/Metadata.class" {
				found = true
				break
			}
		}
		zr.Close()
		if found {
			return true
		}
	}
	return false
}

// extDepsKey is the memo key for one ExtensionDependencies
// resolution (S15): the three include flags. The config is
// fixed for one Run, so it needs no part in the key.
type extDepsKey struct {
	includeAi2ProvidedDeps     bool
	includeProjectProvidedDeps bool
	includeLocal               bool
}

// extDepsResult is one memoized ExtensionDependencies answer (S15).
type extDepsResult struct {
	deps []resolver.Artifact
	err  error
}

// clearDepResolutionCaches drops every per-build cache that
// describes the dependency boxes: the extension-closure memo,
// the compile classpath and the library jars. Anything that
// rewrites a box mid-build — the build's own auto-sync in Run,
// the on-demand Kotlin stdlib fetch — must call it before the
// next resolution, or later steps serve the pre-change closure
// (a cached pre-sync error included). Also called at the top
// of Run so a reused BuildCommand starts clean.
func (bc *BuildCommand) clearDepResolutionCaches() {
	bc.extDepsMemo = nil
	bc.providedMemo = nil
	bc.mitProvidedMemo = nil
	bc.libraryTrioMemo = nil
	bc.compileClasspathCache, bc.compileClasspathCacheErr, bc.compileClasspathCacheOK = nil, nil, false
	bc.libraryJarsCache, bc.libraryJarsCacheErr, bc.libraryJarsCacheOK = nil, nil, false
}

// extensionDependencies is LibService.ExtensionDependencies
// memoized per build (S15): the sync check, the merge, the
// desugar classpath, the library jars and the ProGuard rules
// each re-resolved the same closure from the boxes, and the
// boxes do not change between those calls — except across
// the auto-sync and the on-demand stdlib fetch, which clear
// the memo via clearDepResolutionCaches before anything
// re-resolves. Callers get a
// fresh shallow copy of the memoized list, so a caller
// appending to its list can never corrupt the memo. An error
// is cached too: the inputs are identical, so a recompute
// would fail the same way.
func (bc *BuildCommand) extensionDependencies(cfg *config.Config, includeAi2ProvidedDeps, includeProjectProvidedDeps, includeLocal bool) ([]resolver.Artifact, error) {
	key := extDepsKey{includeAi2ProvidedDeps: includeAi2ProvidedDeps, includeProjectProvidedDeps: includeProjectProvidedDeps, includeLocal: includeLocal}
	if bc.extDepsMemo == nil {
		bc.extDepsMemo = make(map[extDepsKey]extDepsResult)
	}
	if r, ok := bc.extDepsMemo[key]; ok {
		return append([]resolver.Artifact(nil), r.deps...), r.err
	}
	deps, err := bc.lib.ExtensionDependencies(cfg, includeAi2ProvidedDeps, includeProjectProvidedDeps, includeLocal)
	bc.extDepsMemo[key] = extDepsResult{deps: deps, err: err}
	return append([]resolver.Artifact(nil), deps...), err
}

// providedDependencies is LibService.ProvidedDependencies
// memoized per build (see providedMemo). Callers get a fresh
// shallow copy, like extensionDependencies.
func (bc *BuildCommand) providedDependencies(cfg *config.Config) ([]resolver.Artifact, error) {
	if bc.providedMemo == nil {
		deps, err := bc.lib.ProvidedDependencies(cfg)
		bc.providedMemo = &extDepsResult{deps: deps, err: err}
	}
	return append([]resolver.Artifact(nil), bc.providedMemo.deps...), bc.providedMemo.err
}

// mitProvidedDependencies is LibService.MitProvidedDependencies
// memoized per build (see mitProvidedMemo).
func (bc *BuildCommand) mitProvidedDependencies(cfg *config.Config) ([]resolver.Artifact, error) {
	if bc.mitProvidedMemo == nil {
		deps, err := bc.lib.MitProvidedDependencies(cfg)
		bc.mitProvidedMemo = &extDepsResult{deps: deps, err: err}
	}
	return append([]resolver.Artifact(nil), bc.mitProvidedMemo.deps...), bc.mitProvidedMemo.err
}

// compileClasspath is the free compileClasspath routed through
// the extDepsMemo: the (true,true,true) IDE/build set and the
// (false,false,true) closure the stdlib collapse needs both
// resolve once per build instead of on every classpath ask
// (pre-compile checks, compile, the stdlib-fetch recompute,
// the javac daemon env).
func (bc *BuildCommand) compileClasspath(cfg *config.Config) ([]string, error) {
	deps, err := bc.extensionDependencies(cfg, true, true, true)
	if err != nil {
		return nil, err
	}
	closure, closureErr := bc.extensionDependencies(cfg, false, false, true)
	return compileClasspathWithDepsAndClosure(bc.lib, cfg, deps, closure, closureErr, bc.warnOnce, true)
}

// libraryTrioResult is one memoized dedupe/filter/trim answer.
type libraryTrioResult struct {
	jars []string
	err  error
}

// libraryJarsTrio runs the dedupe -> android.jar-filter ->
// overlap-trim trio over the provided library jars, memoized
// per build on the input list + android.jar: R8, ProGuard and
// D8 all ask for the identical list, and the trio (plus the
// trimmed-jar writes) used to run once per asker. The trimmed
// jars land at deterministic paths with deterministic bytes,
// so the second asker reuses the first asker's files. Callers
// get a copy: ProGuard appends android.jar to its list.
func (bc *BuildCommand) libraryJarsTrio(cfg *config.Config, what, androidJar string) ([]string, error) {
	trioT0 := time.Now()
	libraryJars, err := bc.providedLibraryJars(cfg, what)
	bc.profileNested("trio provided jars", trioT0)
	if err != nil {
		return nil, err
	}
	key := androidJar + "\x00" + strings.Join(libraryJars, "\x00")
	if bc.libraryTrioMemo == nil {
		bc.libraryTrioMemo = make(map[string]libraryTrioResult)
	}
	if r, ok := bc.libraryTrioMemo[key]; ok {
		return append([]string(nil), r.jars...), r.err
	}
	// Cross-build result cache (result_cache.go): the trio is a
	// pure function of the ordered library jars + android.jar,
	// so an unchanged input list replays the stored answer —
	// no 6.7 MB jarscan-cache parse, no three set-operation
	// passes over ~26,500 class names. Trimmed jars live in
	// this project's build dir, so they are stored by name +
	// size and a hit requires each to still exist at that
	// size (a cleaned build dir recomputes and rewrites them).
	var rc *resultCache
	rcKey := ""
	if k, ok := jarListIdentityKey(append([]string{androidJar}, libraryJars...)); ok {
		rcKey = k
		rc = resultCacheFor(bc.fs.SharedCacheDir(), "library-trio-results.json")
		if hit, ok := rc.get(rcKey); ok {
			if jars, ok := bc.trioResultRestore(hit); ok {
				bc.libraryTrioMemo[key] = libraryTrioResult{jars: jars}
				return append([]string(nil), jars...), nil
			}
		}
	}
	trioT0 = time.Now()
	jars := bc.deduplicateClasspathJars(libraryJars)
	bc.profileNested("trio dedup", trioT0)
	trioT0 = time.Now()
	jars = bc.filterJarsAgainstLibJar(jars, androidJar)
	bc.profileNested("trio android filter", trioT0)
	trioT0 = time.Now()
	jars, err = bc.trimOverlappingClasspathJars(jars, bc.fs.BuildFilesDir())
	bc.profileNested("trio overlap trim", trioT0)
	bc.libraryTrioMemo[key] = libraryTrioResult{jars: jars, err: err}
	if err == nil && rc != nil && rcKey != "" {
		if stored, ok := bc.trioResultStore(jars); ok {
			rc.put(rcKey, stored)
		}
	}
	return append([]string(nil), jars...), err
}

// trioResultStore encodes a trio answer for the cross-build
// result cache: plain jar paths as-is, trimmed jars (under
// the build files dir) as "@trimmed/<name>:<size>".
func (bc *BuildCommand) trioResultStore(jars []string) ([]string, bool) {
	filesDir := bc.fs.BuildFilesDir()
	out := make([]string, len(jars))
	for i, jar := range jars {
		if rel, err := filepath.Rel(filesDir, jar); err == nil && !strings.HasPrefix(rel, "..") {
			info, err := os.Stat(jar)
			if err != nil {
				return nil, false
			}
			out[i] = fmt.Sprintf("@trimmed/%s:%d", filepath.ToSlash(rel), info.Size())
		} else {
			out[i] = jar
		}
	}
	return out, true
}

// trioResultRestore decodes a stored trio answer, verifying
// every trimmed jar still exists at its recorded size.
func (bc *BuildCommand) trioResultRestore(stored []string) ([]string, bool) {
	filesDir := bc.fs.BuildFilesDir()
	out := make([]string, len(stored))
	for i, entry := range stored {
		if strings.HasPrefix(entry, "@trimmed/") {
			rest := strings.TrimPrefix(entry, "@trimmed/")
			idx := strings.LastIndex(rest, ":")
			if idx < 0 {
				return nil, false
			}
			size, err := strconv.ParseInt(rest[idx+1:], 10, 64)
			if err != nil {
				return nil, false
			}
			path := filepath.Join(filesDir, filepath.FromSlash(rest[:idx]))
			info, err := os.Stat(path)
			if err != nil || info.Size() != size {
				return nil, false
			}
			out[i] = path
		} else {
			out[i] = entry
		}
	}
	return out, true
}

// kotlinRefResult is one memoized mergedJarsRefKotlin answer (S14).
type kotlinRefResult struct {
	refClass string
	refJar   string
	found    bool
}

// kotlinRefScan is mergedJarsRefKotlin memoized per build (S14):
// the same jar list is scanned three times per build — the
// keepKotlin flip, the stdlib fallback, the stdlib gate — and a
// scan that finds nothing walks every class of every jar. The jars
// do not change during a build, so one scan per list per build is
// enough; the memo key is the joined list (jar paths never contain
// NUL). A BuildCommand lives for exactly one build, so the memo
// never outlives the jars it describes.
func (bc *BuildCommand) kotlinRefScan(jarPaths []string) (string, string, bool) {
	key := strings.Join(jarPaths, "\x00")
	if bc.kotlinRefMemo == nil {
		bc.kotlinRefMemo = make(map[string]kotlinRefResult)
	}
	if r, ok := bc.kotlinRefMemo[key]; ok {
		return r.refClass, r.refJar, r.found
	}
	// The shared per-jar content cache (kotlin_ref_cache.go)
	// makes repeat builds skip the inflate-every-class scan
	// entirely; order semantics match the serial scan.
	refClass, refJar, found := bc.mergedJarsRefKotlinCached(jarPaths)
	bc.kotlinRefMemo[key] = kotlinRefResult{refClass: refClass, refJar: refJar, found: found}
	return refClass, refJar, found
}

// kotlinInDeps is the free kotlinInDeps with the ref scan memoized
// per build (S14). The free function stays for its tests; this
// method is the one the merge uses. (A method and a free function
// sharing the name is legal Go; the call sites — bc.kotlinInDeps
// vs kotlinInDeps — are unambiguous.)
func (bc *BuildCommand) kotlinInDeps(jarPaths []string) bool {
	if mergedJarsContainKotlin(jarPaths) {
		return true
	}
	_, _, found := bc.kotlinRefScan(jarPaths)
	return found
}

// mergedJarsRefKotlin reports whether any class in the jars about
// to be merged into AndroidRuntime.jar symbolically references the
// Kotlin standard library (CONSTANT_Class entries only — see
// classRefsKotlin), and if so which class and jar it came from.
// FP2-2: the stdlib gate used to inspect only the extension's own
// classes, so a Kotlin-written dependency whose POM scopes the
// stdlib as `provided` shipped with no stdlib behind it. Only
// merged classes are read (a jar that cannot be opened is skipped:
// the merge loop fails loudly on it moments later, so this never
// hides a corrupt jar), and a class entry that cannot be read is
// skipped the same way the gate skips it.
func mergedJarsRefKotlin(jarPaths []string) (refClass, refJar string, found bool) {
	for _, jarPath := range jarPaths {
		zr, err := zip.OpenReader(jarPath)
		if err != nil {
			continue
		}
		for _, f := range zr.File {
			if f.FileInfo().IsDir() || !strings.HasSuffix(f.Name, ".class") {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				continue
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil || !classRefsKotlin(data) {
				continue
			}
			zr.Close()
			return f.Name, jarPath, true
		}
		zr.Close()
	}
	return "", "", false
}

// restoreKotlinModuleEntries rewrites jarPath with the snapshotted
// .kotlin_module resources appended. Existing entries are copied
// verbatim (CreateRaw, like normalizeJar) with pinned timestamps, so
// the rewrite is deterministic; the appended resources get the same
// pinned timestamp. The install is atomic (temp file + rename,
// fsynced before the rename and the directory fsynced after, like
// stripClassesFromJar), so a crash cannot lose the rewrite. An
// entry a future R8 already kept is skipped, never duplicated.
func restoreKotlinModuleEntries(jarPath string, modules map[string][]byte) error {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	dir := filepath.Dir(jarPath)
	tmp, err := os.CreateTemp(dir, ".aixfy-kotlinmod-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	zw := zip.NewWriter(tmp)
	for _, file := range zr.File {
		if strings.HasSuffix(file.Name, "/") {
			continue
		}
		if _, dup := modules[file.Name]; dup {
			continue
		}
		rc, err := file.OpenRaw()
		if err != nil {
			zw.Close()
			tmp.Close()
			return err
		}
		hdr := &zip.FileHeader{
			Name:               file.Name,
			Method:             file.Method,
			CRC32:              file.CRC32,
			CompressedSize64:   file.CompressedSize64,
			UncompressedSize64: file.UncompressedSize64,
			ExternalAttrs:      file.ExternalAttrs &^ (0o7000 << 16),
			CreatorVersion:     file.CreatorVersion,
			ReaderVersion:      file.ReaderVersion,
		}
		hdr.SetModTime(utils.ReproducibleTime())
		w, err := zw.CreateRaw(hdr)
		if err != nil {
			zw.Close()
			tmp.Close()
			return err
		}
		if _, err := io.Copy(w, rc); err != nil {
			zw.Close()
			tmp.Close()
			return err
		}
	}
	// Sorted names, so the output does not depend on map order.
	names := make([]string, 0, len(modules))
	for name := range modules {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetModTime(utils.ReproducibleTime())
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			zw.Close()
			tmp.Close()
			return err
		}
		if _, err := w.Write(modules[name]); err != nil {
			zw.Close()
			tmp.Close()
			return err
		}
	}
	if err := zw.Close(); err != nil {
		tmp.Close()
		return err
	}
	// Flush the rewritten jar to disk before the rename, so the
	// new contents — not just the directory entry — survive a
	// crash (same durability rule as stripClassesFromJar).
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("failed to fsync rewritten jar %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0644); err != nil {
		return err
	}
	// Close the source jar BEFORE the rename: Go opens files on
	// Windows without FILE_SHARE_DELETE, so renaming over a jar
	// that is still open fails with "Access is denied" there
	// (on Unix the rename works with the file open). Every entry
	// is already copied into the temp file by now, so closing
	// here loses nothing. The deferred Close above stays as the
	// safety net for the early error returns (a second Close is
	// a harmless error).
	if err := zr.Close(); err != nil {
		return fmt.Errorf("failed to close %s before installing the rewritten jar: %w", jarPath, err)
	}
	if err := os.Rename(tmpName, jarPath); err != nil {
		return fmt.Errorf("failed to install %s: %w", jarPath, err)
	}
	// Flush the directory entry itself, so the rename survives
	// a crash too. The rewrite already succeeded at this point;
	// failing loudly here is the honest signal, not a silent
	// durability gap. Windows has no directory fsync:
	// FlushFileBuffers on a directory handle fails with "Access
	// is denied", so the step is Unix-only there (the file
	// itself is already fsynced above).
	if runtime.GOOS != "windows" {
		if dirFile, err := os.Open(dir); err == nil {
			syncErr := dirFile.Sync()
			dirFile.Close()
			if syncErr != nil {
				return fmt.Errorf("failed to fsync directory %s after installing rewritten jar over %s: %w", dir, jarPath, syncErr)
			}
		}
	}
	return nil
}

// kotlinReflectJarPath returns the path of the kotlin-reflect jar
// when it ships whole (shared_deps / resource AAR shipped as-is —
// bc.refOnlyJars), or "" when it is merged into the program jar
// or absent. A6-M3: the shipped-whole jar is the input the
// shrinkers never see, so gatherProguardRules scans it for the
// stdlib classes reflect references and keeps those (see
// jarReferencedKotlinClasses).
func (bc *BuildCommand) kotlinReflectJarPath() string {
	for _, jarPath := range bc.refOnlyJars {
		if jarHasKotlinReflect(jarPath) {
			return jarPath
		}
	}
	return ""
}

// jarReferencedKotlinClasses returns the sorted internal names
// (kotlin/..., no .class suffix) of the Kotlin classes any class
// in the jar references through its constant pool — the stdlib
// surface the jar's code reaches. A class that cannot be parsed
// contributes nothing; an unreadable jar is an error.
func jarReferencedKotlinClasses(jarPath string) ([]string, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	// Parallel inflate + constant-pool walk with a "kotlin/"
	// substring pre-filter (speed round 2026-12-16): the serial
	// scan inflated every class of the reflect jar on every
	// shrinker build. A class with no "kotlin/" bytes cannot
	// carry a CONSTANT_Class reference under kotlin/.
	perEntry := make([][]string, len(zr.File))
	readErrs := make([]error, len(zr.File))
	parallelCacheWork(len(zr.File), func(i int) {
		f := zr.File[i]
		if f.FileInfo().IsDir() || !strings.HasSuffix(f.Name, ".class") {
			return
		}
		rc, err := f.Open()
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
		if !bytes.Contains(data, []byte("kotlin/")) {
			return
		}
		cp, ok := parseClassConstantPool(data)
		if !ok {
			return
		}
		for classIdx := range cp.classes {
			if name := cp.className(classIdx); strings.HasPrefix(name, "kotlin/") {
				perEntry[i] = append(perEntry[i], name)
			}
		}
	})
	for _, err := range readErrs {
		if err != nil {
			return nil, err
		}
	}
	seen := make(map[string]bool)
	for _, names := range perEntry {
		for _, name := range names {
			seen[name] = true
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

// kotlinReflectPresent reports whether kotlin-reflect ships in this
// build: merged into artJarPath, or whole in bc.refOnlyJars (A4-L2).
// It is the same jar set the strip tool scans
// (StripDebug.hasKotlinReflect), so the shrinker rules, the
// keepnames below, and the strip hatch all agree on when reflection
// is present. An empty artJarPath (unit tests calling
// gatherProguardRules with no jar) answers from refOnlyJars alone.
func (bc *BuildCommand) kotlinReflectPresent(artJarPath string) bool {
	if artJarPath != "" && bc.jarHasKotlinReflectMemo(artJarPath) {
		return true
	}
	return bc.refOnlyHasKotlinReflect()
}

// jarHasKotlinReflectMemo is jarHasKotlinReflect memoized per
// jar identity for this build. The merged jar is rewritten
// during a build (strip, shrink), so the key carries
// size+mtime — a rewritten jar re-scans, an unchanged one
// answers from the memo.
func (bc *BuildCommand) jarHasKotlinReflectMemo(jarPath string) bool {
	info, err := os.Stat(jarPath)
	if err != nil {
		return jarHasKotlinReflect(jarPath)
	}
	key := fmt.Sprintf("%s\x00%d\x00%d", jarPath, info.Size(), info.ModTime().UnixNano())
	if bc.reflectMemo == nil {
		bc.reflectMemo = make(map[string]bool)
	}
	if v, ok := bc.reflectMemo[key]; ok {
		return v
	}
	v := jarHasKotlinReflect(jarPath)
	bc.reflectMemo[key] = v
	return v
}

// kotlinMetadataClasses returns the internal names (com/example/Foo,
// no .class suffix, sorted) of the classes in a jar that carry the
// class-level kotlin.Metadata annotation. kotlin/Metadata itself is
// excluded: the annotation type is already fully kept by the
// -keep class kotlin.Metadata rule, so it needs no keepnames entry
// of its own. A class that cannot be parsed counts as not carrying
// the annotation — the shrinker then treats it like any other
// class, as today — and an unreadable jar is an error.
func kotlinMetadataClasses(jarPath string) ([]string, error) {
	return kotlinAnnotatedClasses(jarPath, "Lkotlin/Metadata;", classHasKotlinMetadata)
}

// kotlinSerializableClasses returns the internal names (sorted)
// of the classes in a jar that carry the class-level
// kotlinx.serialization @Serializable annotation (A6-L1).
// A class that cannot be parsed counts as not carrying it, and an
// unreadable jar is an error — the same contract as
// kotlinMetadataClasses.
func kotlinSerializableClasses(jarPath string) ([]string, error) {
	return kotlinAnnotatedClasses(jarPath, "Lkotlinx/serialization/Serializable;", classHasSerializable)
}

// kotlinAnnotatedClasses returns the internal names (sorted) of
// the classes in a jar for which check reports true on the class
// bytes. kotlin/Metadata itself is excluded: the annotation type
// is already fully kept by the -keep class kotlin.Metadata rule.
func kotlinAnnotatedClasses(jarPath string, marker string, check func([]byte) bool) ([]string, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	// Parallel inflate with a descriptor substring pre-filter
	// (speed round 2026-12-16): gatherProguardRules runs the
	// @Serializable scan over the whole merged jar on every
	// shrinker build — 2,728 classes / 161ms on XtendTest,
	// ~5k classes on AdMob — although almost no class carries
	// the annotation. A class whose bytes never contain the
	// descriptor cannot carry it as a class-level annotation
	// (the Utf8 entry would spell it out), so the constant-pool
	// parse only runs for the rare candidate. Results are
	// collected in entry order and sorted, exactly as the
	// serial scan returned them.
	found := make([]bool, len(zr.File))
	readErrs := make([]error, len(zr.File))
	parallelCacheWork(len(zr.File), func(i int) {
		f := zr.File[i]
		if f.FileInfo().IsDir() || !strings.HasSuffix(f.Name, ".class") {
			return
		}
		if f.Name == "kotlin/Metadata.class" {
			return
		}
		rc, err := f.Open()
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
		if !bytes.Contains(data, []byte(marker)) {
			return
		}
		found[i] = check(data)
	})
	for _, err := range readErrs {
		if err != nil {
			return nil, err
		}
	}
	var classes []string
	for i, f := range zr.File {
		if found[i] {
			classes = append(classes, strings.TrimSuffix(f.Name, ".class"))
		}
	}
	sort.Strings(classes)
	return classes, nil
}

// kotlinClassMembers returns, for each class in want, the sorted
// member names (fields + methods) it carries in the jar. A class
// that cannot be parsed is skipped. An unreadable jar is an error.
func kotlinClassMembers(jarPath string, want map[string]bool) (map[string][]string, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := make(map[string][]string)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !strings.HasSuffix(f.Name, ".class") {
			continue
		}
		name := strings.TrimSuffix(f.Name, ".class")
		if !want[name] {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		if members, ok := classMemberNames(data); ok {
			sort.Strings(members)
			out[name] = members
		}
	}
	return out, nil
}

// kotlinClassBytes returns the bytes of one entry in a jar, or
// (nil, nil) when the entry is absent. An unreadable jar is an
// error.
func kotlinClassBytes(jarPath string, entry string) ([]byte, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != entry {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		return data, nil
	}
	return nil, nil
}

// jarClassNameSet returns the set of internal class names
// (com/example/Foo, no .class suffix) in a jar. An unreadable jar
// is an error.
func jarClassNameSet(jarPath string) (map[string]bool, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	classes := make(map[string]bool, len(zr.File))
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !strings.HasSuffix(f.Name, ".class") {
			continue
		}
		classes[strings.TrimSuffix(f.Name, ".class")] = true
	}
	return classes, nil
}

// kotlinInDeps reports whether any of the given dependency jars
// carries Kotlin-compiled code or references kotlin/* — the two
// shapes that mean the merged jar will contain real Kotlin classes
// (A5-L3). mergedJarsContainKotlin alone misses a Java-written jar
// that merely references kotlin/*, and mergedJarsRefKotlin alone
// misses a Kotlin-written jar whose classes reference nothing
// kotlin/* outside their own metadata.
func kotlinInDeps(jarPaths []string) bool {
	if mergedJarsContainKotlin(jarPaths) {
		return true
	}
	_, _, found := mergedJarsRefKotlin(jarPaths)
	return found
}

// kotlinShrinkSnapshot is the pre-shrink state execR8/execProGuard
// capture so the post-shrink Kotlin steps can tell what the
// shrinker did: which .kotlin_module files to restore, which
// classes it renamed or removed (for the A5-L2 staleness drop),
// and how many @Metadata classes went in (for the A5-M1
// post-shrink verification).
type kotlinShrinkSnapshot struct {
	modules         map[string][]byte
	builtins        map[string][]byte
	classes         map[string]bool
	reflectPresent  bool
	metadataClasses int
	// metadataMembers records, for each non-kotlin @Metadata class
	// (the classes the A6-M2 -keep rules protect), the member
	// names it carried before shrinking, so the backstop can
	// name ghost members the shrinker removed while the
	// annotation still names them.
	metadataMembers map[string][]string
	// serializableMetadata counts the @Serializable classes that
	// carried @Metadata before shrinking (A6-L1 backstop).
	serializableMetadata int
	// serializableClasses lists those classes by internal name
	// (A7-L1 backstop): the pre-shrink @Serializable list, so a
	// class that lost the @Serializable marker annotation itself
	// in the shrinker output is still named when its @Metadata
	// goes too — re-deriving the set post-shrink is blind to
	// exactly that failure mode.
	serializableClasses []string
}

// snapshotKotlinBeforeShrink captures the pre-shrink state of
// artJarPath. It runs only when the build keeps Kotlin metadata
// (keepKotlin) or kotlin-reflect ships (reflectPresent): other
// builds pay nothing for the scan, and their shrink output stays
// byte-identical. An unreadable jar is an error — the shrinker
// would fail on it moments later anyway.
func (bc *BuildCommand) snapshotKotlinBeforeShrink(artJarPath string) (*kotlinShrinkSnapshot, error) {
	reflectPresent := bc.kotlinReflectPresent(artJarPath)
	if !bc.keepKotlin && !reflectPresent {
		return nil, nil
	}
	modules, err := readKotlinModuleEntries(artJarPath)
	if err != nil {
		return nil, fmt.Errorf("failed to snapshot .kotlin_module metadata before shrinking: %w", err)
	}
	// A6-M1: the *.kotlin_builtins files ride the same
	// snapshot/restore as the modules — both shrinkers drop
	// or rewrite them, so restoring only the modules would
	// undo the merge fix one step later.
	builtins, err := readKotlinBuiltinsEntries(artJarPath)
	if err != nil {
		return nil, fmt.Errorf("failed to snapshot .kotlin_builtins metadata before shrinking: %w", err)
	}
	classes, err := jarClassNameSet(artJarPath)
	if err != nil {
		return nil, fmt.Errorf("failed to list classes before shrinking: %w", err)
	}
	metadataClasses := 0
	var metadataMembers map[string][]string
	if reflectPresent {
		meta, err := kotlinMetadataClasses(artJarPath)
		if err != nil {
			return nil, fmt.Errorf("failed to list Kotlin metadata classes before shrinking: %w", err)
		}
		metadataClasses = len(meta)
		// A6-M2 backstop baseline: member names of the
		// non-stdlib @Metadata classes only — the stdlib's
		// members are legitimately shrunk (keepnames, not
		// keep), so their loss is not a ghost.
		want := make(map[string]bool)
		for _, cls := range meta {
			if !strings.HasPrefix(cls, "kotlin/") {
				want[cls] = true
			}
		}
		if len(want) > 0 {
			members, err := kotlinClassMembers(artJarPath, want)
			if err != nil {
				return nil, fmt.Errorf("failed to list Kotlin metadata class members before shrinking: %w", err)
			}
			metadataMembers = members
		}
	}
	// A6-L1 backstop baseline: @Serializable classes that
	// carried @Metadata going in. Computed whenever a snapshot
	// is taken (keepKotlin builds), reflect or not.
	serializableMetadata := 0
	var serializableClasses []string
	if serializable, err := kotlinSerializableClasses(artJarPath); err != nil {
		return nil, fmt.Errorf("failed to list @Serializable classes before shrinking: %w", err)
	} else if len(serializable) > 0 {
		metaSet := make(map[string]bool)
		if meta, err := kotlinMetadataClasses(artJarPath); err != nil {
			return nil, fmt.Errorf("failed to list Kotlin metadata classes before shrinking: %w", err)
		} else {
			for _, cls := range meta {
				metaSet[cls] = true
			}
		}
		for _, cls := range serializable {
			if metaSet[cls] {
				serializableMetadata++
				serializableClasses = append(serializableClasses, cls)
			}
		}
	}
	return &kotlinShrinkSnapshot{
		modules:              modules,
		builtins:             builtins,
		classes:              classes,
		reflectPresent:       reflectPresent,
		metadataClasses:      metadataClasses,
		metadataMembers:      metadataMembers,
		serializableMetadata: serializableMetadata,
		serializableClasses:  serializableClasses,
	}, nil
}

// restoreKotlinModulesAfterShrink re-adds the snapshotted
// .kotlin_module files to the shrunk jar (A5-L1: the ProGuard path
// had no equivalent of the R8 snapshot/restore, so ProGuard gutted
// every module to its 20-byte header), and the snapshotted
// *.kotlin_builtins files with them (A6-M1 — the shrinkers drop
// those too, so restoring only the modules would undo the merge
// fix one step later). When kotlin-reflect ships,
// the restored modules then pass the A5-L2 staleness check against
// the classes the shrinker renamed or removed — a module naming
// those classes is dropped with the same loud warning the
// relocation drop gives, instead of being restored stale. Without
// reflect the restored modules skip that check and are restored
// verbatim, so shrink output for non-reflect builds is unchanged.
// (A7-L4: the drop protects the Kotlin compiler/IDE view of the
// jar, not a runtime reader — nothing in the shipped stack reads
// .kotlin_module files at runtime.)
func (bc *BuildCommand) restoreKotlinModulesAfterShrink(artJarPath string, snap *kotlinShrinkSnapshot, shrinker string) error {
	if snap == nil || (len(snap.modules) == 0 && len(snap.builtins) == 0) {
		return nil
	}
	restored := make(map[string][]byte, len(snap.modules)+len(snap.builtins))
	for name, data := range snap.modules {
		restored[name] = data
	}
	for name, data := range snap.builtins {
		restored[name] = data
	}
	if err := restoreKotlinModuleEntries(artJarPath, restored); err != nil {
		return fmt.Errorf("failed to restore .kotlin_module metadata to %s output: %w", shrinker, err)
	}
	if !snap.reflectPresent {
		return nil
	}
	postClasses, err := jarClassNameSet(artJarPath)
	if err != nil {
		return fmt.Errorf("failed to list classes after %s for the Kotlin module staleness check: %w", shrinker, err)
	}
	var moved []string
	for cls := range snap.classes {
		if !postClasses[cls] {
			moved = append(moved, cls)
		}
	}
	if len(moved) == 0 {
		return nil
	}
	movedSet := make(map[string]bool, len(moved))
	for _, cls := range moved {
		movedSet[cls] = true
	}
	if _, err := dropStaleKotlinModulesAfterShrink(artJarPath, movedSet, shrinker, func(msg string) { bc.lgr.Warn(msg) }); err != nil {
		return fmt.Errorf("failed to drop stale Kotlin modules from %s output: %w", shrinker, err)
	}
	return nil
}

// warnIfShrinkerLostKotlinMetadata is the A5-M1 backstop: the
// pre-shrink strip logs "kotlin.Metadata kept (kotlin-reflect
// present)", and the keepnames rules are meant to make that true
// end-to-end — but if the shrunk jar nevertheless carries no
// @Metadata class although some went in, say so loudly instead of
// shipping a green build whose reflection silently finds nothing.
// It runs only when reflect ships and at least one @Metadata class
// went into the shrinker; a jar that never had any cannot lose one.
// A6-M2: the same shape one level down — a class that still
// carries @Metadata but lost members the annotation names is a
// ghost: kotlin-reflect enumerates the member and throws
// IllegalCallableAccessException reading it. The -keep rules for
// non-stdlib @Metadata classes are meant to prevent that; if one
// slips through, name the class and the lost members loudly.
// A6-L1: the same shape for @Serializable classes without
// reflect — the strip exempts them, the keepnames gate must
// protect them, and if one nevertheless lost its @Metadata the
// loss must not be silent either.
func (bc *BuildCommand) warnIfShrinkerLostKotlinMetadata(artJarPath string, snap *kotlinShrinkSnapshot, shrinker string) {
	if snap == nil {
		return
	}
	if snap.reflectPresent && snap.metadataClasses > 0 {
		post, err := kotlinMetadataClasses(artJarPath)
		if err != nil {
			return
		}
		if len(post) == 0 {
			bc.lgr.Warn(fmt.Sprintf("kotlin-reflect is present but the %s output carries no @Metadata on any class, although %d class(es) carried it before shrinking — the shrinker dropped the Kotlin metadata, so reflection over Kotlin classes (for example ::class.members or findAnnotation) will find nothing; the kept names in the shrinker rules did not survive, please report this build", shrinker, snap.metadataClasses))
			// A8-01: do NOT return here — the @Serializable
			// backstop below must still run. Total loss is
			// exactly when it matters most: it names the
			// @Serializable classes that lost their @Metadata
			// (and whether they also lost the marker), which
			// this generic warning cannot. Only the A6-M2
			// member check below needs surviving @Metadata
			// classes, so that section alone is guarded on
			// len(post) instead.
		}
		// A6-M2 member-level backstop, for the classes the
		// -keep rules protect (non-stdlib @Metadata classes).
		// A class that lost its @Metadata entirely is already
		// covered above by the class-level check only when
		// none survives; here a surviving class is checked
		// member by member. Guarded on len(post): with no
		// surviving @Metadata class there is nothing to
		// compare members against (A8-01).
		if len(post) > 0 && len(snap.metadataMembers) > 0 {
			postSet := make(map[string]bool, len(post))
			for _, cls := range post {
				postSet[cls] = true
			}
			want := make(map[string]bool)
			for cls := range snap.metadataMembers {
				if postSet[cls] {
					want[cls] = true
				}
			}
			if len(want) > 0 {
				if postMembers, err := kotlinClassMembers(artJarPath, want); err == nil {
					var ghosts []string
					for cls, before := range snap.metadataMembers {
						if !want[cls] {
							continue
						}
						after := make(map[string]bool, len(postMembers[cls]))
						for _, m := range postMembers[cls] {
							after[m] = true
						}
						for _, m := range before {
							if !after[m] {
								ghosts = append(ghosts, cls+"."+m)
							}
						}
					}
					if len(ghosts) > 0 {
						sort.Strings(ghosts)
						bc.lgr.Warn(fmt.Sprintf("kotlin-reflect is present but the %s output dropped member(s) %s from class(es) that still carry @Metadata — kotlin-reflect enumerates those members and throws IllegalCallableAccessException reading them; the -keep rules for @Metadata classes did not keep them, please report this build", shrinker, strings.Join(ghosts, ", ")))
					}
				}
			}
		}
		// A6-M2 (ProGuard half): kotlin.Metadata must still
		// carry its AnnotationDefault attributes — without
		// them a @Metadata instance omitting pn throws
		// IncompleteAnnotationException when kotlin-reflect
		// reads it through the annotation proxy.
		if postMeta, err := kotlinClassBytes(artJarPath, "kotlin/Metadata.class"); err == nil && postMeta != nil {
			if !classHasAnnotationDefault(postMeta) {
				bc.lgr.Warn(fmt.Sprintf("kotlin-reflect is present but the %s output stripped AnnotationDefault from kotlin/Metadata — a @Metadata instance omitting an element (for example pn) will throw IncompleteAnnotationException when kotlin-reflect reads it; the -keepattributes AnnotationDefault rule did not survive, please report this build", shrinker))
			}
		}
	}
	// A6-L1: @Serializable classes that went in with @Metadata
	// and come out without it — the strip exempted them
	// deliberately, so a silent loss here defeats that
	// exemption. Runs with or without reflect. A7-L1: the
	// comparison is against the PRE-shrink @Serializable list
	// in the snapshot, not a post-shrink re-scan — a class the
	// shrinker stripped of the @Serializable marker itself is
	// invisible to a post-shrink scan, so the old check never
	// fired for exactly the failure R8 produces (marker lost
	// first, @Metadata dropped by the strip second).
	if snap.serializableMetadata > 0 {
		// The pre-shrink list is the authority; only a
		// snapshot built before this field existed (never in
		// this codebase — the field landed with the list)
		// falls back to the post-shrink scan.
		before := snap.serializableClasses
		if len(before) == 0 {
			if serializable, err := kotlinSerializableClasses(artJarPath); err == nil {
				before = serializable
			}
		}
		if len(before) > 0 {
			if meta, err := kotlinMetadataClasses(artJarPath); err == nil {
				metaSet := make(map[string]bool, len(meta))
				for _, cls := range meta {
					metaSet[cls] = true
				}
				// A class the shrinker removed entirely is
				// legitimate tree-shaking, not metadata loss:
				// an unreferenced @Serializable library class
				// (e.g. kotlinx-serialization-json's JsonArray
				// in a build that never touches JSON) is
				// removed, annotations and all, and warning
				// about it would cry wolf on every build. Only
				// a class that SURVIVES without its @Metadata
				// is a loss — that is the A7-L1 failure mode.
				// A jar that cannot be listed fails the check
				// silently (no post set to compare against).
				postClasses, err := jarClassNameSet(artJarPath)
				if err != nil {
					return
				}
				var lost []string
				for _, cls := range before {
					if postClasses[cls] && !metaSet[cls] {
						lost = append(lost, cls)
					}
				}
				if len(lost) > 0 {
					sort.Strings(lost)
					// Name the classes that also lost the
					// @Serializable marker itself: that is the
					// silent mode, and the warning is the only
					// place it surfaces.
					var markerLost []string
					if postSerializable, err := kotlinSerializableClasses(artJarPath); err == nil {
						postSet := make(map[string]bool, len(postSerializable))
						for _, cls := range postSerializable {
							postSet[cls] = true
						}
						for _, cls := range lost {
							if !postSet[cls] {
								markerLost = append(markerLost, cls)
							}
						}
					}
					msg := fmt.Sprintf("the %s output dropped @Metadata from @Serializable class(es) %s, although %d @Serializable class(es) carried it before shrinking — the strip exempts @Serializable classes from the metadata drop precisely so their metadata survives, so this loss is silent breakage for kotlinx.serialization's reflective lookup; please report this build", shrinker, strings.Join(lost, ", "), snap.serializableMetadata)
					if len(markerLost) > 0 {
						msg += fmt.Sprintf(" — %s also lost the @Serializable annotation itself in the %s output, so a post-shrink scan would not even have seen it as @Serializable", strings.Join(markerLost, ", "), shrinker)
					}
					bc.lgr.Warn(msg)
				}
			}
		}
	}
}

// sweepStaleScratchFiles deletes scratch/temp files left in the
// build staging dir (.AIXFY/build/raw/) by an interrupted build —
// the Java relocator's `.AndroidRuntime.jar.relocated.*.tmp`, Go's
// `.aixfy-copy-*` / `.aixfy-jar-*` / `.aixfy-kotlinmod-*` temps and
// the other shapes in utils.IsBuildScratchFile. A kill mid-step
// cannot run any cleanup, so without this sweep the next build
// would pack the leftover into the .aix (assemble() zips the whole
// staging dir) — a stale 9 MB relocator temp once turned a 6 KB
// .aix into an 11 MB one.
//
// Only scratch names are removed, never real outputs: the
// predicate matches only the exact temp shapes the tool itself
// produces (see utils.IsBuildScratchFile), so AndroidRuntime.jar,
// components.json, staged .aar/.jar/.so files and assets are never
// touched — including a user asset that happens to be called
// `data.tmp` or `notes.temp` (D-P2-24). Note the sweep walks the
// WHOLE staging dir, staged user assets under `raw/assets/` included:
// what protects them is the narrowness of the matcher, not any
// directory exclusion. A file that cannot be removed is warned
// about, not fatal: assemble() skips scratch files while packing
// anyway, so the build still ships clean. Best-effort by design —
// the sweep must never fail a build.
func (bc *BuildCommand) sweepStaleScratchFiles() {
	rawDir := bc.fs.BuildRawDir()
	_ = filepath.WalkDir(rawDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !utils.IsBuildScratchFile(d.Name()) {
			return nil
		}
		rel, relErr := filepath.Rel(rawDir, path)
		if relErr != nil {
			rel = path
		}
		if err := os.Remove(path); err != nil {
			bc.lgr.Warn(fmt.Sprintf("Could not remove stale scratch file %s left by an interrupted build (%v) — it will be skipped while packaging, but delete it by hand if builds keep warning about it.", rel, err))
			return nil
		}
		bc.lgr.Info(fmt.Sprintf("Removed stale scratch file left by an interrupted build: %s", rel))
		return nil
	})
}

// cleanStagingDir removes the whole build staging dir
// (.AIXFY/build/raw/) and recreates it empty, so a build that
// runs always stages from scratch (see the call in Run). Only
// scratch files were swept before (sweepStaleScratchFiles), and
// only the shipped-AARs dir was ever cleared (stageShippedAars)
// — every other staged file (assets, res/, native .so files,
// xmls copies, app assets, shared jars, the component icon) was
// additive, so removing the input left the staged copy shipping
// forever. Every raw/ file is regenerated by a build that runs
// (the processor rewrites the metadata + icon, the copy steps
// re-stage the current lists, the merge/dex steps rewrite the
// jars), so nothing is lost; a failed build after this point
// leaves raw/ empty while last-build.json still describes the
// previous build, and the next build rebuilds instead of
// skipping — never a stale .aix presented as new.
func (bc *BuildCommand) cleanStagingDir() error {
	rawDir := bc.fs.BuildRawDir()
	if err := os.RemoveAll(rawDir); err != nil {
		return fmt.Errorf("failed to clean build staging dir %s (stale files from the previous build could ship in the new .aix): %w", rawDir, err)
	}
	if err := os.MkdirAll(rawDir, 0755); err != nil {
		return fmt.Errorf("failed to recreate build staging dir %s: %w", rawDir, err)
	}
	return nil
}

// assemble packages the compiled extension into out/<org>.aix — or, when
// versioned output is on (config `versioned_aix` or the --versioned-aix
// flag), into out/<org>-v<version>.aix so older versions are not
// overwritten. The version comes from aixfy.yml (`version:`), defaulting
// to 1.0 when unset.
// componentPackages returns the distinct packages of the components
// in components.json, in first-seen order (A-P2-8). The package is
// the component type minus its last segment; entries without a
// usable type are skipped.
func componentPackages(comps []map[string]interface{}) []string {
	var pkgs []string
	seen := make(map[string]bool)
	for _, comp := range comps {
		fullType, ok := comp["type"].(string)
		if !ok {
			continue
		}
		idx := strings.LastIndex(fullType, ".")
		if idx == -1 {
			continue
		}
		pkg := fullType[:idx]
		if !seen[pkg] {
			seen[pkg] = true
			pkgs = append(pkgs, pkg)
		}
	}
	return pkgs
}

// zipNamePlainASCII reports whether archive/zip's CreateHeader
// would leave the UTF-8 flag clear for name (its detectUTF8:
// bytes below 0x20, above 0x7d, or backslash require UTF-8).
// Only such names take the pre-deflated CreateRaw path in
// assemble, whose header replication does not stamp that flag.
func zipNamePlainASCII(name string) bool {
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] > 0x7d || name[i] == '\\' {
			return false
		}
	}
	return true
}

// rawDeflateHeader builds the FileHeader CreateHeader would
// have stamped for a Deflate entry with the reproducible
// timestamp, for use with CreateRaw on pre-deflated bytes:
// version 20, data-descriptor flag set (so the local header
// carries zero CRC/sizes and a descriptor follows the data,
// exactly as the streaming writer emits), MS-DOS time from
// SetModTime, and the extended-timestamp extra field
// CreateHeader appends when Modified is set.
func rawDeflateHeader(zipPath string, crc uint32, compLen, rawLen int) *zip.FileHeader {
	ts := utils.ReproducibleTime()
	hdr := &zip.FileHeader{
		Name:               zipPath,
		Method:             zip.Deflate,
		CRC32:              crc,
		CompressedSize64:   uint64(compLen),
		UncompressedSize64: uint64(rawLen),
		CreatorVersion:     20,
		ReaderVersion:      20,
		Flags:              0x8,
	}
	hdr.SetModTime(ts)
	extra := make([]byte, 9)
	binary.LittleEndian.PutUint16(extra[0:], 0x5455) // extended timestamp
	binary.LittleEndian.PutUint16(extra[2:], 5)
	extra[4] = 1 // modification time present
	binary.LittleEndian.PutUint32(extra[5:], uint32(ts.Unix()))
	hdr.Extra = extra
	return hdr
}

func (bc *BuildCommand) assemble(cfg *config.Config) error {
	componentsFile := filepath.Join(bc.fs.BuildRawDir(), "components.json")
	compJSON, err := os.ReadFile(componentsFile)
	if err != nil {
		return err
	}

	var comps []map[string]interface{}
	if err := json.Unmarshal(compJSON, &comps); err != nil {
		return err
	}

	if len(comps) == 0 {
		return fmt.Errorf("no component metadata found in components.json")
	}

	fullType, ok := comps[0]["type"].(string)
	if !ok {
		return fmt.Errorf("component type is missing or invalid")
	}

	// package name is prefix (e.g. com.example.MyExtension -> com.example)
	idx := strings.LastIndex(fullType, ".")
	if idx == -1 {
		return fmt.Errorf("invalid package type format")
	}
	org := fullType[:idx]

	// A-P2-8: a loud check, NOT a fail — an .aix whose components
	// live in more than one package is named after the first
	// component's package only, which confuses the file name and
	// any tooling that assumes one package per .aix. The build
	// still succeeds.
	if pkgs := componentPackages(comps); len(pkgs) > 1 {
		bc.lgr.Warn(fmt.Sprintf("components.json declares components in %d different packages (%s) — the .aix is named after the first component's package (%s); keep all components in one package unless you mean this", len(pkgs), strings.Join(pkgs, ", "), pkgs[0]))
	}

	outDir := filepath.Join(bc.fs.Cwd, "out")
	os.MkdirAll(outDir, 0755)

	// Repackage whole AARs listed in repackage_aars: (round 6) before
	// staging — repackaging swaps the shippedAars entries for the
	// repacked file paths.
	stageT0 := time.Now()
	if err := bc.repackageAars(cfg); err != nil {
		return err
	}
	bc.profileNested("assemble repackage aars", stageT0)

	// Stage shared plain-JAR dependencies under files/ (see
	// shared_deps.go) before the raw directory is zipped.
	stageT0 = time.Now()
	if err := bc.stageSharedJars(); err != nil {
		return err
	}
	bc.profileNested("assemble stage shared jars", stageT0)

	// Stage resource-bearing AARs and tell App Inventor about them
	// (see aar.go) before the raw directory is zipped.
	stageT0 = time.Now()
	if err := bc.stageShippedAars(cfg); err != nil {
		return err
	}
	bc.profileNested("assemble stage shipped aars", stageT0)
	stageT0 = time.Now()
	if err := bc.updateBuildInfosLibraries(); err != nil {
		return err
	}
	// Every "libraries" entry must name a file the .aix ships
	// (see uses_annotations.go): an @UsesLibraries name with no
	// staged file would fail the app build on MIT's server.
	if err := bc.validateBuildInfoLibraries(); err != nil {
		return err
	}
	// Every "features" entry must be linkable (see
	// uses_annotations.go): a <uses-feature> carrying both
	// android:name and android:glEsVersion would fail aapt2 at
	// `aixfy apk` link time — fail here, naming the component
	// and the annotation, instead.
	if err := bc.validateBuildInfoFeatures(); err != nil {
		return err
	}
	bc.profileNested("assemble build-info checks", stageT0)

	aixName := org + ".aix"
	if bc.effectiveVersionedAix(cfg) {
		version := strings.TrimSpace(cfg.Version)
		if version == "" {
			version = "1.0"
		}
		aixName = org + "-v" + sanitizeVersion(version) + ".aix"
	}

	aixFile := filepath.Join(outDir, aixName)
	bc.outputAix = aixFile

	// Write to a temp file first: os.Create truncates the previous
	// good .aix immediately, so a failed build used to destroy the
	// last working artifact. The temp file is renamed into place only
	// once the whole zip is written and closed successfully (see
	// publishAix), and is deleted on any failure. Oversize is a
	// warning, not a failure, so the rename always happens on a
	// complete zip — the previous .aix is replaced by the new one
	// even when it is over 4 MB.
	tmpAixFile := aixFile + ".tmp"
	os.Remove(tmpAixFile) // stale temp from a crashed build
	outFile, err := os.Create(tmpAixFile)
	if err != nil {
		return err
	}
	var outFileClosed bool
	defer func() {
		if !outFileClosed {
			outFile.Close()
		}
	}()

	zw, bw := newBufferedZipWriter(outFile)
	if bc.zipOptimize {
		// -o: hardest compression for the streaming fallback
		// entries too (the pre-deflated ones pick the level
		// below).
		zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
			return flate.NewWriter(w, flate.BestCompression)
		})
	}
	var zwClosed bool
	defer func() {
		if !zwClosed {
			zw.Close()
			bw.Flush()
		}
	}()

	// Sweep again right before packing: a step in this build may
	// have died leaving a temp behind after the start-of-build
	// sweep ran (and a concurrent stale file is possible too).
	// The WalkDir below also skips scratch files outright, so
	// even a file the sweep could not delete never ships.
	bc.sweepStaleScratchFiles()

	zipT0 := time.Now()
	rawDir := bc.fs.BuildRawDir()
	// Collect the staging tree first, deflate the entries in
	// parallel, then write them in walk order (speed round
	// 2026-12-16). Assemble was a serial Deflate pass over every shipped byte — 366ms
	// on AdMob, most of it the two AndroidRuntime.jar copies.
	// A pre-deflated entry written with CreateRaw is
	// byte-identical to the streaming CreateHeader entry when
	// the header carries exactly what CreateHeader would have
	// stamped: CreatorVersion/ReaderVersion 20, the
	// data-descriptor flag, the reproducible MS-DOS time, and
	// the extended-timestamp extra field (verified byte for
	// byte against archive/zip). Entries whose names would
	// need the UTF-8 flag, and anything at Zip64 scale, keep
	// the streaming path; stored native libraries keep theirs.
	type aixEntry struct {
		path, rel, zipPath string
		stored             bool
		size               int64
		comp               []byte
		crc                uint32
		rawLen             int
		preErr             error
	}
	var entries []*aixEntry
	var totalDeflate int64
	err = filepath.WalkDir(rawDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(rawDir, path)
		rel = strings.ReplaceAll(rel, "\\", "/")
		if utils.IsBuildScratchFile(d.Name()) {
			bc.lgr.Warn(fmt.Sprintf("Skipping stale scratch file in the build staging dir (left by an interrupted build, not part of the extension): %s", rel))
			return nil
		}
		zipPath := org + "/" + rel
		e := &aixEntry{path: path, rel: rel, zipPath: zipPath, stored: aixZipMethod(zipPath) == zip.Store}
		if info, ierr := d.Info(); ierr == nil {
			e.size = info.Size()
		}
		if !e.stored {
			totalDeflate += e.size
		}
		entries = append(entries, e)
		return nil
	})
	if err == nil && totalDeflate <= 512<<20 {
		parallelCacheWork(len(entries), func(i int) {
			e := entries[i]
			if e.stored || !zipNamePlainASCII(e.zipPath) {
				return
			}
			data, rerr := os.ReadFile(e.path)
			if rerr != nil {
				e.preErr = rerr
				return
			}
			if uint64(len(data)) >= 0xffffffff {
				return // Zip64 scale: streaming path
			}
			var buf bytes.Buffer
			level := 5 // archive/zip's default Deflate level
			if bc.zipOptimize {
				level = flate.BestCompression
			}
			fw, ferr := flate.NewWriter(&buf, level)
			if ferr != nil {
				e.preErr = ferr
				return
			}
			if _, werr := fw.Write(data); werr != nil {
				e.preErr = werr
				return
			}
			if cerr := fw.Close(); cerr != nil {
				e.preErr = cerr
				return
			}
			e.comp = buf.Bytes()
			e.crc = crc32.ChecksumIEEE(data)
			e.rawLen = len(data)
		})
	}
	if err == nil {
		for _, e := range entries {
			if e.preErr != nil {
				err = e.preErr
				break
			}
			if e.stored {
				if werr := writeStoredZipEntry(zw, e.zipPath, e.path); werr != nil {
					err = werr
					break
				}
				continue
			}
			if e.comp != nil {
				w, werr := zw.CreateRaw(rawDeflateHeader(e.zipPath, e.crc, len(e.comp), e.rawLen))
				if werr != nil {
					err = werr
					break
				}
				if _, werr := w.Write(e.comp); werr != nil {
					err = fmt.Errorf("failed to write %s into the .aix: %w", e.rel, werr)
					break
				}
				continue
			}
			hdr := &zip.FileHeader{Name: e.zipPath, Method: zip.Deflate}
			hdr.SetModTime(utils.ReproducibleTime())
			w, werr := zw.CreateHeader(hdr)
			if werr != nil {
				err = werr
				break
			}
			f, oerr := os.Open(e.path)
			if oerr != nil {
				err = oerr
				break
			}
			_, copyErr := io.Copy(w, f)
			f.Close()
			if copyErr != nil {
				err = fmt.Errorf("failed to write %s into the .aix: %w", e.rel, copyErr)
				break
			}
		}
	}

	bc.profileNested("assemble zip pack", zipT0)
	zwClosed = true
	if closeErr := zw.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if flushErr := bw.Flush(); flushErr != nil && err == nil {
		err = flushErr
	}
	outFileClosed = true
	if closeErr := outFile.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(tmpAixFile)
		return err
	}

	// Publish the temp file into place by renaming it. There is
	// deliberately NO size gate here: an oversize .aix is a loud
	// warning, not a failure (see aixSizeWarning), so the build
	// succeeds and the file is published — the Run backstop warns
	// after assemble. The gate used to run here (P1-03) so an
	// oversize build deleted only the temp file and left the
	// previous good .aix in place; under the new rule the oversize
	// file IS the wanted output and replaces the previous one.
	// The docs size placeholder is updated below, so a successful
	// build always writes its real size into out/documentation.md.
	if err := publishAix(tmpAixFile, aixFile); err != nil {
		return err
	}

	bc.lgr.Dbg("Wrote " + filepath.Base(aixFile))

	// Save (or clear) the shrink mapping next to the published
	// .aix — see publishShrinkMapping. A failure here must not
	// fail the build: the .aix is already published above, and
	// the mapping is a companion file, not the artifact. Warn
	// loudly instead, naming the file.
	if err := bc.publishShrinkMapping(aixFile); err != nil {
		bc.lgr.Warn(err.Error())
	}

	// Update documentation.md size placeholder if it exists. A
	// failure here must not fail the build: the .aix is already
	// published above, and the placeholder is cosmetic — failing
	// now would report a failed build for a good artifact, and
	// every later build would fail the same way (the fingerprint
	// still differs from the unwritten last-build record) while
	// the .aix on disk is the new one. Warn loudly instead, with
	// the file named.
	if err := updateDocsSizePlaceholder(outDir, aixFile); err != nil {
		bc.lgr.Warn(err.Error())
	}
	return nil
}

// mappingPathForAix names the mapping file that pairs with a built
// .aix: the same base name in the same directory, with .aix swapped
// for .mapping.txt — out/com.example.ext-v1.0.aix pairs with
// out/com.example.ext-v1.0.mapping.txt, versioned or not — so the
// file on disk always names the build it belongs to. `aixfy
// retrace` resolves its default mapping through this same name.
func mappingPathForAix(aixPath string) string {
	return strings.TrimSuffix(aixPath, ".aix") + ".mapping.txt"
}

// publishShrinkMapping saves the mapping this build's shrinker
// wrote (bc.shrinkMapping, set by execR8/execProGuard) next to the
// published .aix, overwriting whatever the previous shrunk build
// left there. A mapping is only ever valid for the exact build
// that produced it — the shrinker renames afresh every run — so
// the file in out/ is replaced on every shrunk build, never left
// to go stale. When this build did NOT shrink, a mapping left
// beside the .aix by an earlier shrunk build is removed instead:
// the .aix on disk is unshrunk, so that mapping belongs to a build
// that no longer exists, and retracing with it would map names
// that were never obfuscated. A fingerprint-skipped build touches
// neither file: the .aix on disk IS the last build's, so its
// mapping still pairs (delete the mapping by hand and the next
// real build re-saves it; `aixfy build --force` re-saves it now).
// The mapping is published atomically (temp file + rename), like
// the .aix itself, so a failed copy never leaves a truncated
// mapping beside a good .aix.
func (bc *BuildCommand) publishShrinkMapping(aixFile string) error {
	mappingPath := mappingPathForAix(aixFile)
	if bc.shrinkMapping == "" {
		if _, err := os.Stat(mappingPath); err == nil {
			if err := os.Remove(mappingPath); err != nil {
				return fmt.Errorf("this build did not shrink, but the stale mapping %s from an earlier shrunk build could not be removed (%v) — delete it by hand, or `aixfy retrace` would use a mapping for a build that no longer exists", mappingPath, err)
			}
			bc.lgr.Info(fmt.Sprintf("Removed stale mapping %s — this build did not shrink, so the mapping from the earlier shrunk build no longer pairs with the .aix", filepath.Base(mappingPath)))
		}
		return nil
	}
	data, err := os.ReadFile(bc.shrinkMapping)
	if err != nil {
		return fmt.Errorf("cannot read the mapping this build's shrinker wrote at %s (%v) — the shrunk .aix is published, but without its mapping `aixfy retrace` cannot map its crash reports back", bc.shrinkMapping, err)
	}
	tmpPath := mappingPath + ".tmp"
	// FIMP-22: flush the content to disk before the rename (same
	// tmp.Sync-before-Close as replaceFileAtomic in
	// components_order.go): without it a crash can leave a
	// truncated or missing mapping beside a published .aix.
	tmp, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("cannot save the mapping next to the .aix at %s (%v) — the shrunk .aix is published, but without its mapping `aixfy retrace` cannot map its crash reports back", mappingPath, err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("cannot save the mapping next to the .aix at %s (%v) — the shrunk .aix is published, but without its mapping `aixfy retrace` cannot map its crash reports back", mappingPath, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("cannot save the mapping next to the .aix at %s (%v) — the shrunk .aix is published, but without its mapping `aixfy retrace` cannot map its crash reports back", mappingPath, err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("cannot save the mapping next to the .aix at %s (%v) — the shrunk .aix is published, but without its mapping `aixfy retrace` cannot map its crash reports back", mappingPath, err)
	}
	if err := os.Rename(tmpPath, mappingPath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("cannot save the mapping next to the .aix at %s (%v) — the shrunk .aix is published, but without its mapping `aixfy retrace` cannot map its crash reports back", mappingPath, err)
	}
	syncDirBestEffort(filepath.Dir(mappingPath))
	bc.lgr.Info(fmt.Sprintf("Crash-report mapping: %s (retrace with `aixfy retrace`)", filepath.Base(mappingPath)))
	return nil
}

// publishAix renames a finished .aix temp file into place. The
// rename is atomic; a rename failure deletes the temp file too,
// so a failed publish leaves no stray .tmp. There is no size gate
// here — oversize is a warning (aixSizeWarning, called from Run),
// not a failure, so an oversize .aix is published like any other.
// FIMP-22: the temp file is flushed to disk before the rename and
// the directory after it, like copyFile — a bare rename used to
// leave a truncated .aix behind after a crash in the window.
func publishAix(tmpPath, finalPath string) error {
	if f, err := os.OpenFile(tmpPath, os.O_RDWR, 0); err == nil {
		syncErr := f.Sync()
		closeErr := f.Close()
		if syncErr != nil {
			os.Remove(tmpPath)
			return fmt.Errorf("failed to publish %s: could not flush %s: %w", finalPath, tmpPath, syncErr)
		}
		if closeErr != nil {
			os.Remove(tmpPath)
			return fmt.Errorf("failed to publish %s: %w", finalPath, closeErr)
		}
	}
	// If the temp file cannot be opened for the flush, the rename
	// below fails loudly on it anyway — do not mask that error
	// with a sync error here.
	if err := os.Rename(tmpPath, finalPath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("failed to publish %s: %w", finalPath, err)
	}
	syncDirBestEffort(filepath.Dir(finalPath))
	return nil
}

// updateDocsSizePlaceholder replaces the ":aix-size: KB" placeholder in
// out/documentation.md with the built .aix size. A missing docs file,
// a docs file without the placeholder, or an unreadable file is not
// an error (docs are optional) — but a failed write IS: silently
// leaving the placeholder in the published docs is worse than failing
// the build. The write is atomic (temp file + rename), so a failure
// leaves the previous docs untouched instead of truncated.
func updateDocsSizePlaceholder(outDir, aixFile string) error {
	docFile := filepath.Join(outDir, "documentation.md")
	if fi, statErr := os.Stat(docFile); statErr != nil || fi.IsDir() {
		return nil
	}
	docBytes, readErr := os.ReadFile(docFile)
	if readErr != nil {
		return nil
	}
	docContent := string(docBytes)
	aixFi, aixStatErr := os.Stat(aixFile)
	if aixStatErr != nil {
		return nil
	}
	aixSize := aixFi.Size()
	var sizeStr string
	aixSizeKB := float64(aixSize) / 1024.0
	if aixSizeKB >= 1024.0 {
		sizeStr = fmt.Sprintf("%.2f MB", aixSizeKB/1024.0)
	} else {
		sizeStr = fmt.Sprintf("%.2f KB", aixSizeKB)
	}
	placeholder := ":aix-size: KB"
	if !strings.Contains(docContent, placeholder) {
		return nil
	}
	docContent = strings.Replace(docContent, placeholder, sizeStr, -1)
	if err := replaceFileAtomic(docFile, []byte(docContent)); err != nil {
		return fmt.Errorf("failed to update the extension size in %s: %w", docFile, err)
	}
	return nil
}

func (bc *BuildCommand) javaExe() string {
	return bc.fs.JavaExe()
}

func (bc *BuildCommand) javacExe() string {
	return bc.fs.JavacExe()
}

func getCpSeparator() string {
	if runtime.GOOS == "windows" {
		return ";"
	}
	return ":"
}

// sanitizeVersion makes a version string safe for a filename: spaces and
// path separators become "-", and anything that is not a letter, digit,
// dot, dash or underscore is dropped.
func sanitizeVersion(v string) string {
	var b strings.Builder
	for _, r := range v {
		switch {
		case r == ' ' || r == '/' || r == '\\':
			b.WriteByte('-')
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_':
			b.WriteRune(r)
		}
	}
	out := b.String()
	if out == "" {
		return "1.0"
	}
	return out
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	// Write to a temp file in the destination directory and rename it
	// into place, so a failed copy never leaves a truncated dst
	// behind — dst may be the previous good build output, and a
	// half-written jar shipped as success is worse than a failure.
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".aixfy-copy-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	// FIMP-22: flush the content to disk before the rename (same
	// tmp.Sync-before-Close as WriteLastBuild, D-P2-38): without
	// it a crash can leave a zero-length binary or tool file
	// behind after the rename, even though the copy "succeeded".
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// Preserve the source's exec bits: a forced 0644 used to strip
	// them off executable tool files (tools/aixfy-jvm-runner) on
	// upgrade install and on rollback, so the Android JVM bridge
	// could no longer run. Plain files stay 0644; executables keep
	// their bits.
	mode := os.FileMode(0644)
	if info, err := os.Stat(src); err == nil {
		mode |= info.Mode().Perm() & 0111
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	syncDirBestEffort(dir)
	return nil
}

// replaceJarAtomic normalizes src (sorted entries, pinned timestamps —
// see normalizeJar in aarrename.go) into a temp file next to dst and
// renames it over dst. The rename is atomic, so a failure anywhere
// before it leaves the previous good jar untouched, and the result is
// byte-identical across builds no matter what timestamps the tool
// (ProGuard, R8, the desugarer, the relocator) stamped on its output.
func replaceJarAtomic(src, dst string) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".aixfy-jar-*")
	if err != nil {
		return fmt.Errorf("failed to create temp file for %s: %w", dst, err)
	}
	tmpName := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpName)
	if err := normalizeJar(src, tmpName); err != nil {
		return fmt.Errorf("failed to normalize %s: %w", src, err)
	}
	if err := os.Chmod(tmpName, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("failed to install %s: %w", dst, err)
	}
	// FIMP-22: the file itself is flushed by normalizeJar before
	// the rename; flush the directory entry too, like copyFile.
	syncDirBestEffort(dir)
	return nil
}

func (bc *BuildCommand) copyAssets(cfg *config.Config) error {
	if len(cfg.Assets) == 0 {
		return nil
	}
	// Defensive: Run validates up front, but never stage
	// unvalidated entries if this is ever called directly.
	if err := ValidateAssets(bc.fs.Cwd, cfg.Assets); err != nil {
		return err
	}
	assetsDir := filepath.Join(bc.fs.Cwd, "assets")
	assetsDestDir := filepath.Join(bc.fs.BuildRawDir(), "assets")
	os.MkdirAll(assetsDestDir, 0755)

	for _, el := range cfg.Assets {
		src := filepath.Join(assetsDir, el)
		dest := filepath.Join(assetsDestDir, el)
		if _, err := os.Stat(src); err == nil {
			// Nested asset paths are rejected by ValidateAssets
			// above, so dest is always a top-level file here.
			if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
				return err
			}
			if err := copyFile(src, dest); err != nil {
				return err
			}
		} else {
			return fmt.Errorf("asset %s does not exist", el)
		}
	}
	return nil
}

// ValidateAssets resolves and validates the `assets:` entries from
// aixfy.yml. Each entry is a path relative to the project's
// `assets/` directory; every failure names the entry and the
// problem — a missing file, a directory, a duplicate, an absolute
// path, a symlink escaping the project, or a nested path fails the
// build loudly here, never silently skipped. An empty list returns
// nil and changes nothing.
//
// A nested path (e.g. "data/nested/file.json") is rejected, not
// flattened: MIT's AttachCompAssets copies each listed asset from
// <extCompDir>/assets/<name> into the APK with Guava Files.copy,
// which creates no parent directories — so a nested name fails the
// app build. Flattening would silently change the runtime path the
// extension reads, so rejecting loudly is the honest fix.
func ValidateAssets(projectDir string, assets []string) error {
	if len(assets) == 0 {
		return nil
	}
	assetsDir := filepath.Join(projectDir, "assets")
	// Staged names are compared case-folded: on Windows and
	// default macOS filesystems Logo.png and logo.png are the
	// SAME file, so both entries would stage to one destination —
	// the second copy silently overwriting the first — while
	// components.json lists both names, and MIT's Linux build
	// server then fails the app build (AttachCompAssets cannot
	// find the second name). The collision must fail loudly here,
	// at `aixfy build` time, not at app-build time.
	seen := make(map[string]string, len(assets))
	for _, entry := range assets {
		if entry == "" {
			return fmt.Errorf("assets: entry must not be empty")
		}
		if filepath.IsAbs(entry) || (len(entry) >= 2 && entry[1] == ':') {
			return fmt.Errorf("asset %q must be a path relative to the assets/ directory, not absolute", entry)
		}
		// A `..` segment is a traversal attempt even when Clean
		// would neutralise it — flag it before Clean runs.
		slashed := strings.ReplaceAll(entry, "\\", "/")
		for _, seg := range strings.Split(slashed, "/") {
			if seg == ".." {
				return fmt.Errorf("asset %q contains a \"..\" segment and escapes the project directory", entry)
			}
		}
		rel := filepath.ToSlash(filepath.Clean(slashed))
		if strings.HasPrefix(rel, "/") {
			return fmt.Errorf("asset %q must be a path relative to the assets/ directory, not absolute", entry)
		}
		if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
			return fmt.Errorf("asset %q escapes the project directory", entry)
		}
		if strings.Contains(rel, "/") {
			return fmt.Errorf("asset %q is a nested path under assets/ — MIT's build server cannot create parent directories for extension assets, so only top-level files under assets/ are allowed; flatten the file to assets/%s or list it under app_assets: instead", entry, filepath.Base(rel))
		}
		if prev, ok := seen[strings.ToLower(rel)]; ok {
			return fmt.Errorf("assets %q and %q would both stage as assets/%s — they differ only by case, so on Windows/macOS (case-insensitive filesystems) the second copy silently overwrites the first while components.json lists both names, and MIT's build server then fails the app build; give them different file names", prev, entry, rel)
		}
		seen[strings.ToLower(rel)] = entry
		abs := filepath.Join(assetsDir, filepath.FromSlash(rel))
		info, err := os.Stat(abs)
		if err != nil {
			return fmt.Errorf("asset %q does not exist", entry)
		}
		if info.IsDir() {
			return fmt.Errorf("asset %q is a directory, not a file", entry)
		}
		// A symlink inside assets/ could point outside the
		// project — Stat/copyFile follow it silently, so the
		// outside file would ship in the .aix. Resolve and
		// verify it stays inside the project (see
		// resolveInsideProject).
		if _, err := resolveInsideProject(projectDir, abs); err != nil {
			if errors.Is(err, errEscapesProject) {
				return fmt.Errorf("asset %q escapes the project directory", entry)
			}
			return fmt.Errorf("asset %q cannot be resolved: %v", entry, err)
		}
	}
	return nil
}

func (bc *BuildCommand) copyLicense(cfg *config.Config) error {
	if cfg.License == "" || strings.HasPrefix(cfg.License, "http://") || strings.HasPrefix(cfg.License, "https://") {
		return nil
	}
	src := filepath.Join(bc.fs.Cwd, cfg.License)
	destDir := filepath.Join(bc.fs.BuildRawDir(), "aiwebres")
	os.MkdirAll(destDir, 0755)
	dest := filepath.Join(destDir, "LICENSE")

	if _, err := os.Stat(src); err == nil {
		return copyFile(src, dest)
	} else {
		// A-P2-4: a configured license file that cannot be read
		// must fail loudly, not silently ship an .aix without the
		// license the author configured — a typo in `license:`
		// used to vanish here with no trace.
		return fmt.Errorf("license file %q (aixfy.yml `license:`) cannot be read at %s: %w", cfg.License, src, err)
	}
}

// nonXMLResFiles returns the res-relative paths of the validated
// `res/` entries that are not XML files, for the build warning in
// Run (MIT's build server never merges those into the app).
func nonXMLResFiles(entries []ResFile) []string {
	var out []string
	for _, e := range entries {
		if !e.IsXML {
			out = append(out, "res/"+e.RelPath)
		}
	}
	return out
}

// emitSkipPathWarnings prints, on the fingerprint-skip path,
// the cheap warnings a full build prints during its up-front
// validations — without running those validations. Each check
// here is a directory listing or a config read, never a file
// parse, a CMake run or a sync: the fingerprint already proved
// the inputs identical to the last successful build, so these
// warnings describe that same state. The rebuild path does not
// call this — its validations emit the same warnings (with the
// same text) as part of failing fast.
func (bc *BuildCommand) emitSkipPathWarnings(cfg *config.Config) {
	// Non-XML res/ files (see ValidateResDir warning in Run).
	var nonXML []string
	resDir := filepath.Join(bc.fs.Cwd, "res")
	_ = filepath.WalkDir(resDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if rel, err := filepath.Rel(resDir, path); err == nil && !services.HasExtFold(rel, ".xml") {
			nonXML = append(nonXML, "res/"+filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(nonXML)
	if len(nonXML) > 0 {
		bc.lgr.Warn(fmt.Sprintf("res files %s are not XML: MIT's build server has no way to merge non-XML extension resources into the app, so they ship in the .aix at <package>/res/... for reference only and never reach the app's res/ or assets/", strings.Join(nonXML, ", ")))
	}
	// Unlisted deps/ files (see checkLocalDeps).
	listed := listedLocalDepEntries(cfg)
	listedSet := make(map[string]bool, len(listed))
	for norm := range listed {
		listedSet[norm] = true
	}
	if unlisted := unlistedLocalDepFiles(bc.fs, listedSet); len(unlisted) > 0 {
		bc.lgr.Warn(fmt.Sprintf("deps/ file(s) ignored — not listed in aixfy.yml, so the build will not use them: %s — add each under dependencies: (or shared_deps:/provided_dependencies:/compile_time:/override:) or delete it", strings.Join(unlisted, ", ")))
	}
	// cpp/CMakeLists.txt with no native: key, and armeabi with
	// no prebuilt .so (see the native block in Run).
	if cfg.Native == nil {
		if _, err := os.Stat(filepath.Join(bc.fs.Cwd, "cpp", "CMakeLists.txt")); err == nil {
			bc.lgr.Warn("cpp/CMakeLists.txt exists but aixfy.yml has no `native:` key — the C/C++ sources are ignored; add a `native:` key (with `compile: true`) to compile them")
		}
		return
	}
	hasArmeabi := false
	for _, abi := range cfg.NativeTargetABIs() {
		if abi == "armeabi" {
			hasArmeabi = true
		}
	}
	if hasArmeabi {
		hasPrebuiltArmeabi := false
		for _, entry := range cfg.Native.JniLibs {
			if filepath.Base(filepath.Dir(filepath.ToSlash(entry))) == "armeabi" {
				hasPrebuiltArmeabi = true
			}
		}
		if !hasPrebuiltArmeabi {
			bc.lgr.Warn("target_abis includes armeabi, but the NDK cannot compile armeabi (ARMv5) — support was removed in NDK r17 — so no armeabi .so is compiled; ship it prebuilt via native.jni_libs, or drop armeabi from target_abis")
		}
	}
}

// mergeResXmls appends the validated `res/` XML files to the
// "xmls" array of every component in component_build_infos.json,
// in "dir/name:content" form — the shape MIT's build server reads
// (XmlConfig.createXmls). The annotation processor never sees
// res/ (it renders yaml.xmls only), so Go does this embedding
// here, before the analyzer reads the file. A project with no
// res/ XML files leaves the file untouched.
func (bc *BuildCommand) mergeResXmls(buildInfosJson string) error {
	entries := bc.validatedRes
	if len(entries) == 0 {
		return nil
	}
	return appendToMetadataArrays(buildInfosJson, "xmls", ResXmlsBuildInfoStrings(entries))
}

// mergeAppAssets appends the validated `app_assets:` names to the
// "assets" array of every component in components.json and
// component_build_infos.json — the arrays MIT's build server reads
// to copy the files into the APK (AttachCompAssets). A project
// with no app_assets leaves both files untouched.
func (bc *BuildCommand) mergeAppAssets(componentsJson, buildInfosJson string) error {
	names := AppAssetNames(bc.validatedAppAssets)
	if len(names) == 0 {
		return nil
	}
	if err := appendToMetadataArrays(componentsJson, "assets", names); err != nil {
		return err
	}
	return appendToMetadataArrays(buildInfosJson, "assets", names)
}

// copyResFiles stages the validated `res/` files into the raw build
// directory at res/<path>, so the .aix carries them at
// <package>/res/<path>. The entries are validated up front in Run;
// the defensive re-validation below only covers a direct call.
func (bc *BuildCommand) copyResFiles(cfg *config.Config) error {
	entries := bc.validatedRes
	if entries == nil {
		var err error
		entries, err = ValidateResDir(bc.fs.Cwd, cfg.Xmls)
		if err != nil {
			return err
		}
	}
	return stageResFiles(bc.fs.Cwd, bc.fs.BuildRawDir(), entries)
}

// copyNativeLibs stages the validated `native.jni_libs` files
// into the raw build directory at files/<abi>/<name>.so — the
// directory MIT's AttachNativeLibs reads. Only the ABIs in
// target_abis are staged: a file listed for another ABI is skipped
// silently here — validateNativeBuildInfos already warned for it,
// naming the declaring component (A8R8-01). Stripping is on by default (see
// NativeConfig.Strip): each staged copy is run through llvm-strip
// --strip-all when a strip tool can be found. When no strip tool
// is found the .so files ship unstripped and the build warns
// loudly, with the wasted bytes named — phase 1 packs prebuilt
// .so files and must work on a machine with no NDK installed, so
// a missing strip tool is a warning, not a failure. The staged
// entries (with their post-strip sizes) replace
// bc.validatedNative, so the size breakdown and the 4 MB check
// below report what actually ships.
func (bc *BuildCommand) copyNativeLibs(cfg *config.Config) error {
	if cfg.Native == nil {
		return nil
	}
	libs := bc.validatedNative
	if libs == nil {
		var err error
		libs, err = ValidateNativeLibs(bc.fs.Cwd, cfg.Native)
		if err != nil {
			return err
		}
	}
	target := make(map[string]bool, len(cfg.NativeTargetABIs()))
	for _, abi := range cfg.NativeTargetABIs() {
		target[abi] = true
	}
	var staged []NativeLib
	for _, lib := range libs {
		if !target[lib.ABI] {
			// No warning here: validateNativeBuildInfos already
			// warned for this exact (ABI, .so) — naming the
			// declaring component — before copyNativeLibs runs,
			// and an undeclared out-of-target lib fails that
			// step loudly first. Warning here too announced the
			// same dropped .so a second time in every build
			// (A8R8-01).
			continue
		}
		staged = append(staged, lib)
	}
	stripTool := ""
	if cfg.NativeStripEnabled() {
		stripTool = findStripTool(cfg.Native.NdkPath)
		if stripTool == "" {
			var unstripped int64
			for _, lib := range staged {
				unstripped += lib.Size
			}
			bc.lgr.Warn(fmt.Sprintf("no llvm-strip tool found (checked the NDK's llvm-strip and `llvm-strip`/`strip` on PATH) — %s of native libraries ship unstripped; install the Android NDK and set ANDROID_NDK_HOME (or ANDROID_HOME) to strip them", formatBytes(unstripped)))
		}
	}
	staged, err := stageNativeLibs(bc.fs.BuildRawDir(), staged, stripTool)
	if err != nil {
		return err
	}
	bc.validatedNative = staged
	return nil
}

// logNativeSizeBreakdown prints what the native payload cost:
// each .so per ABI before/after stripping, the native total, and
// the finished .aix total against the 4 MB limit — so the author
// can see where the bytes went instead of discovering the limit
// at import time.
func (bc *BuildCommand) logNativeSizeBreakdown() {
	if bc.outputAix == "" {
		return
	}
	var nativeTotal, originalTotal int64
	for _, lib := range bc.validatedNative {
		nativeTotal += lib.StrippedSize
		originalTotal += lib.Size
	}
	aixSize := int64(-1)
	if fi, err := os.Stat(bc.outputAix); err == nil {
		aixSize = fi.Size()
	}
	var b strings.Builder
	b.WriteString("Native libraries (size control):")
	for _, lib := range bc.validatedNative {
		if lib.Stripped {
			fmt.Fprintf(&b, "\n  %s (%s): %s -> %s after strip", lib.Name, lib.ABI, formatBytes(lib.Size), formatBytes(lib.StrippedSize))
		} else {
			fmt.Fprintf(&b, "\n  %s (%s): %s (not stripped)", lib.Name, lib.ABI, formatBytes(lib.Size))
		}
	}
	fmt.Fprintf(&b, "\n  native total: %s (was %s before stripping)", formatBytes(nativeTotal), formatBytes(originalTotal))
	if aixSize >= 0 {
		if aixSize <= MaxAixSizeBytes {
			fmt.Fprintf(&b, "\n  .aix total: %s of 4.00 MB limit (%s headroom)", formatBytes(aixSize), formatBytes(MaxAixSizeBytes-aixSize))
		} else {
			fmt.Fprintf(&b, "\n  .aix total: %s of 4.00 MB limit (%s OVER the limit — the build succeeds, but the Designer will refuse this .aix until it is under 4 MB)", formatBytes(aixSize), formatBytes(aixSize-MaxAixSizeBytes))
		}
	}
	bc.lgr.Log(b.String())
}

// copyAppAssets stages the validated `app_assets:` files into the
// raw build directory at assets/<basename>, so the .aix carries
// them at <package>/assets/<basename> — the directory MIT's build
// server reads extension assets from. The entries are validated up
// front in Run; the defensive re-validation below only covers a
// direct call.
func (bc *BuildCommand) copyAppAssets(cfg *config.Config) error {
	entries := bc.validatedAppAssets
	if entries == nil && len(cfg.AppAssets) > 0 {
		var err error
		entries, err = ValidateAppAssets(bc.fs.Cwd, cfg.AppAssets, cfg.Assets)
		if err != nil {
			return err
		}
	}
	return stageAppAssets(bc.fs.Cwd, bc.fs.BuildRawDir(), entries)
}

// copyXmls stages the validated `xmls:` files into the raw build
// directory at their resource path (e.g. xml/my_layout.xml), so the
// .aix carries them at <package>/xml/my_layout.xml. The entries are
// project-relative paths (see ValidateXmls): the file lives at
// <project>/xml/my_layout.xml, not under assets/. The file contents
// themselves travel in component_build_infos.json — the annotation
// processor embeds each one as a "dir/name:content" string, which is
// what MIT's build server reads (XmlConfig.createXmls writes it to
// res/<dir>/<name> at app-build time). An empty list stages nothing.
func (bc *BuildCommand) copyXmls(cfg *config.Config) error {
	entries := bc.validatedXmls
	if entries == nil && len(cfg.Xmls) > 0 {
		// Defensive: Run validates up front, but never stage
		// unvalidated entries if this is ever called directly.
		var err error
		entries, err = ValidateXmls(bc.fs.Cwd, cfg.Xmls)
		if err != nil {
			return err
		}
	}
	for _, e := range entries {
		src := filepath.Join(bc.fs.Cwd, filepath.FromSlash(e.RelPath))
		dest := filepath.Join(bc.fs.BuildRawDir(), filepath.FromSlash(e.RelPath))
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		if err := copyFile(src, dest); err != nil {
			return err
		}
	}
	return nil
}

// incrementComponentVersions bumps the version of every component in
// components.json (and component_build_infos.json) by one and returns
// the new version of the first component ("" when nothing was bumped),
// so the output filename can use the bumped version. It also returns
// the bumped version of every component by type, so Run can record
// the per-component floors in last-build.json (A8R2-01). pkgVersion
// is the aixfy.yml package version (before the bump); it is only
// used for the A8R2-02 old-format migration, compared with
// compareVersions, never string equality.
// compareVersions compares two version strings segment by segment:
// numeric segments compare numerically ("2" > "1.1", "1.10" >
// "1.9"), non-numeric segments lexically, and a shorter version
// with an equal prefix is smaller. Returns -1, 0 or 1. It exists
// only to pick the higher base for an auto_version bump.
func compareVersions(a, b string) int {
	as := strings.Split(a, ".")
	bs := strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		an, aErr := strconv.Atoi(as[i])
		bn, bErr := strconv.Atoi(bs[i])
		switch {
		case aErr == nil && bErr == nil:
			if an != bn {
				if an < bn {
					return -1
				}
				return 1
			}
		case as[i] != bs[i]:
			if as[i] < bs[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(as) < len(bs):
		return -1
	case len(as) > len(bs):
		return 1
	default:
		return 0
	}
}

// bumpDottedVersion bumps the last numeric segment of a dotted
// version string ("1.0" -> "1.1", "1" -> "2"). A trailing
// non-numeric segment ("1.0-beta") is left alone: auto_version
// cannot know what a bump means there.
func bumpDottedVersion(s string) string {
	if i, err := strconv.Atoi(s); err == nil {
		return strconv.Itoa(i + 1)
	}
	if idx := strings.LastIndex(s, "."); idx >= 0 {
		if n, err := strconv.Atoi(s[idx+1:]); err == nil {
			return s[:idx+1] + strconv.Itoa(n+1)
		}
	}
	return s
}

// marshalJSONNoEscape renders v as indented JSON with HTML escaping
// off (A-P2-5): json.MarshalIndent escapes <, > and & as \u003c and
// friends, but the processor writes them literally — rewriting
// components.json that way changed bytes the processor never
// produced. The trailing newline the encoder adds is trimmed so
// the output shape matches MarshalIndent's.
func marshalJSONNoEscape(v interface{}) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func (bc *BuildCommand) incrementComponentVersions(pkgVersion string) (string, map[string]string, error) {
	componentsFile := filepath.Join(bc.fs.BuildRawDir(), "components.json")
	if _, err := os.Stat(componentsFile); os.IsNotExist(err) {
		return "", nil, nil
	}

	compBytes, err := os.ReadFile(componentsFile)
	if err != nil {
		return "", nil, err
	}

	var comps []map[string]interface{}
	// UseNumber (A-P2-5): a plain Unmarshal turns every JSON number
	// into a float64, so "1.10" and "1.1" become the same value and
	// a dotted numeric version can never bump faithfully. Keeping
	// the literal lets a numeric version bump exactly like a
	// string one.
	dec := json.NewDecoder(bytes.NewReader(compBytes))
	dec.UseNumber()
	if err := dec.Decode(&comps); err != nil {
		return "", nil, err
	}

	incrVersion := func(v interface{}) interface{} {
		switch val := v.(type) {
		case json.Number:
			// A numeric version bumps the same way as a string
			// one — the last segment ("1.0" -> "1.1"), not the
			// whole value ("1.0" -> "2.0"). The bumped literal
			// stays a JSON number, so the field's type never
			// changes; a non-numeric tail is left alone.
			bumped := bumpDottedVersion(val.String())
			if _, err := strconv.ParseFloat(bumped, 64); err == nil {
				return json.Number(bumped)
			}
			return val
		case float64:
			// Unreachable with UseNumber above, kept for safety:
			// same last-segment rule, formatted first.
			bumped := bumpDottedVersion(strconv.FormatFloat(val, 'f', -1, 64))
			if f, err := strconv.ParseFloat(bumped, 64); err == nil {
				return f
			}
			return val
		case int:
			return val + 1
		case string:
			return bumpDottedVersion(val)
		}
		return v
	}
	formatVersion := func(v interface{}) string {
		switch val := v.(type) {
		case json.Number:
			return val.String()
		case float64:
			return strconv.FormatFloat(val, 'f', -1, 64)
		case int:
			return strconv.Itoa(val)
		case string:
			return val
		}
		return ""
	}

	// auto_version must count UP across builds. The processor
	// regenerates components.json from the base version (the
	// @DesignerComponent version in the sources) on every build,
	// so bumping the fresh value alone always yields base+1
	// (1 -> 2, 2, 2, ...) — the version never moves past the
	// first bump. The last built COMPONENT version (recorded in
	// last-build.json's componentVersions map, A8R2-01) is the
	// floor, per component: bump from whichever base is higher,
	// so 2 -> 3 -> 4 ...; raising the base in the sources still
	// wins when it passes the last built version. A component
	// with no recorded floor of its own bumps from its
	// annotation base alone — never from another component's
	// version: the old single floor (last-build.json's
	// componentVersion, the FIRST component's version, A8-02)
	// yanked every trailing component up to the first
	// component's version + 1. That single value is kept only
	// as the legacy floor, and only when it is unambiguous:
	// the record stores no component type, so it is
	// attributable to a component only when the project has
	// exactly one (A8R3-02). With several components it
	// applies to nobody — each bumps from its annotation base
	// alone — because component order is lexical source order
	// and a component added since the record was written
	// would otherwise inherit another component's floor. The
	// true owner re-ships one build lower; the per-component
	// map this build writes closes the window after one
	// build. The record's version
	// field must NOT be the floor on its own: it holds the
	// aixfy.yml package version ("1.0" in every new project)
	// whenever auto_version was off, and comparing a component
	// version against it bumped 1 to "1.1" on the first build
	// after enabling auto_version. The one exception is the
	// A8R2-02 migration: a record written by the pre-fix tool
	// after an auto_version build holds the bumped component
	// version in Version and nothing else, so when neither a
	// per-component floor nor the legacy single floor exists,
	// Version IS the floor — but only when it differs from the
	// current aixfy.yml package version (compareGuardVersions,
	// not string equality, and not compareVersions: the
	// comparison must be spelling-insensitive, so "2" and
	// "2.0" count as the same version — A8R3-01). A Version
	// equal to the package version can only be the verbatim
	// package version from an auto_version-off build, never a
	// bump. When no floor of any kind exists, there is no
	// floor — bump from the annotation base alone.
	floors := map[string]string{}
	firstFloor := ""
	if st, err := buildstate.ReadLastBuild(bc.fs); err == nil && st != nil {
		floors = st.ComponentVersions
		if st.ComponentVersion != "" {
			firstFloor = st.ComponentVersion
		} else if len(st.ComponentVersions) == 0 && st.Version != "" &&
			compareGuardVersions(st.Version, buildstate.NormalizeVersion(pkgVersion)) != 0 {
			// A8R2-02 migration (old-format record): the
			// bumped first-component version is the only
			// floor this record can offer. A8R3-01: the
			// comparison is spelling-insensitive —
			// compareGuardVersions pads missing segments
			// with 0, so "2" and "2.0" are the same version;
			// compareVersions' shorter-is-smaller rule
			// misread a respelled verbatim package version
			// as a bump floor.
			firstFloor = st.Version
		}
	}
	// The legacy single floor belongs to exactly one
	// component, but the record stores no component type, so
	// it is only attributable when the project has exactly
	// one component — then it must be that component's. With
	// several components the single value cannot say whose it
	// was (component order is lexical source order, and
	// adding a component that sorts first moves the floor
	// onto a different component — A8R3-02), so it applies
	// to nobody: every component bumps from its annotation
	// base alone. The true owner re-ships one build lower;
	// the per-component map this build writes closes the
	// window after one build.
	firstType := ""
	if len(comps) == 1 {
		firstType, _ = comps[0]["type"].(string)
	}
	floorFor := func(compType string) string {
		if compType != "" {
			if f, ok := floors[compType]; ok && f != "" {
				return f
			}
			if compType == firstType && firstFloor != "" {
				return firstFloor
			}
		}
		return ""
	}
	bumpVersion := func(compType string, v interface{}) interface{} {
		if floor := floorFor(compType); floor != "" && compareVersions(formatVersion(v), floor) < 0 {
			return incrVersion(floor)
		}
		return incrVersion(v)
	}

	newVersions := map[string]string{}
	for _, comp := range comps {
		if v, ok := comp["version"]; ok {
			compType, _ := comp["type"].(string)
			bumped := bumpVersion(compType, v)
			comp["version"] = bumped
			if compType != "" {
				newVersions[compType] = formatVersion(bumped)
			}
		}
	}

	updatedBytes, err := marshalJSONNoEscape(comps)
	if err != nil {
		return "", nil, err
	}

	if err := os.WriteFile(componentsFile, updatedBytes, 0644); err != nil {
		return "", nil, err
	}

	buildInfosFile := filepath.Join(bc.fs.BuildRawDir(), "files", "component_build_infos.json")
	if _, err := os.Stat(buildInfosFile); err == nil {
		infoBytes, err := os.ReadFile(buildInfosFile)
		if err != nil {
			return "", nil, err
		}
		// The processor writes component_build_infos.json as a JSON
		// array of objects (not a map), so unmarshal into a slice.
		var buildInfos []map[string]interface{}
		infoDec := json.NewDecoder(bytes.NewReader(infoBytes))
		infoDec.UseNumber()
		if err := infoDec.Decode(&buildInfos); err != nil {
			return "", nil, err
		}
		for _, infoMap := range buildInfos {
			if v, ok := infoMap["version"]; ok {
				infoType, _ := infoMap["type"].(string)
				infoMap["version"] = bumpVersion(infoType, v)
			}
		}
		updatedInfoBytes, err := marshalJSONNoEscape(buildInfos)
		if err != nil {
			return "", nil, err
		}
		if err := os.WriteFile(buildInfosFile, updatedInfoBytes, 0644); err != nil {
			return "", nil, err
		}
	} else if !os.IsNotExist(err) {
		// A stat failure other than "missing" (e.g. permissions) is
		// a real failure, not "no infos file": report it instead of
		// silently shipping components.json at N+1 with infos at N.
		return "", nil, err
	}

	if len(comps) > 0 {
		if v, ok := comps[0]["version"]; ok {
			return formatVersion(v), newVersions, nil
		}
	}
	return "", newVersions, nil
}

// deannotateClassFiles are the precompiled Deannotate class files
// listed in the signed tools manifest (tools/deannotate/). All four
// run as JVM code in the precompiled branch of deannotateSources,
// so all four are verified — not just the main class.
var deannotateClassFiles = []string{
	"Deannotate.class",
	"Deannotate$1.class",
	"Deannotate$1$1.class",
	"Deannotate$1$2.class",
}

// verifyDeannotateClasses hash-checks every precompiled Deannotate
// class file against the signed tools manifest (same policy as
// verifyOwnJarFile: a hash mismatch or bad manifest signature
// fails loudly; a missing manifest or manifest entry only warns
// once and proceeds).
func (bc *BuildCommand) verifyDeannotateClasses(classDir string) error {
	for _, name := range deannotateClassFiles {
		if err := verifyOwnJarFile(bc.fs, bc.lgr, filepath.Join(classDir, name)); err != nil {
			return err
		}
	}
	return nil
}

// stripDebugClassFiles are the precompiled StripDebug class files
// listed in the signed tools manifest (tools/strip-debug/). All
// three run as JVM code in the precompiled branch of runStripTool,
// so all three are verified — not just the main class.
var stripDebugClassFiles = []string{
	"StripDebug.class",
	"StripDebug$1.class",
	"StripDebug$2.class",
}

// verifyStripDebugClasses hash-checks every precompiled StripDebug
// class file against the signed tools manifest, like
// verifyDeannotateClasses above.
func (bc *BuildCommand) verifyStripDebugClasses(classDir string) error {
	for _, name := range stripDebugClassFiles {
		if err := verifyOwnJarFile(bc.fs, bc.lgr, filepath.Join(classDir, name)); err != nil {
			return err
		}
	}
	return nil
}

// obfuscateStringsClassFiles are the precompiled ObfuscateStrings
// class files listed in the signed tools manifest
// (tools/obfuscate-strings/). All three run as JVM code in the
// precompiled branch of obfuscateStrings, so all three are
// verified — not just the main class.
var obfuscateStringsClassFiles = []string{
	"ObfuscateStrings.class",
	"ObfuscateStrings$ObfuscatingVisitor.class",
	"ObfuscateStrings$ObfuscatingVisitor$1.class",
}

// verifyObfuscateStringsClasses hash-checks every precompiled
// ObfuscateStrings class file against the signed tools manifest,
// like verifyDeannotateClasses above.
func (bc *BuildCommand) verifyObfuscateStringsClasses(classDir string) error {
	for _, name := range obfuscateStringsClassFiles {
		if err := verifyOwnJarFile(bc.fs, bc.lgr, filepath.Join(classDir, name)); err != nil {
			return err
		}
	}
	return nil
}

func (bc *BuildCommand) deannotateSources(sourcesJarPath string, cfg *config.Config) error {
	desugarJar, err := bc.fs.ResolveFilePath("tools", "aixfy-desugar.jar")
	if err != nil {
		return fmt.Errorf("failed to locate aixfy-desugar.jar: %w", err)
	}
	// Hash-check the desugar jar against the signed manifest. No
	// token here: this step runs `java Deannotate.java ...` — the
	// generated Deannotate main, not the desugar jar's code — so
	// no own-jar code executes in this JVM (the desugar jar is
	// only on the classpath, and Deannotate's ASM classes come
	// from asmJar, not from it).
	if err := verifyOwnJarFile(bc.fs, bc.lgr, desugarJar); err != nil {
		return err
	}
	// Deannotate.java imports org.objectweb.asm.*. The desugar jar does not
	// contain ASM classes (ProGuard repackaged them under
	// desugarcore.internal.*), so the ASM jar must be on the classpath too,
	// otherwise the build fails with NoClassDefFoundError.
	asmJar, err := bc.fs.ResolveFilePath("tools", "asm-9.11.1.jar")
	if err != nil {
		return fmt.Errorf("failed to locate asm-9.11.1.jar (needed by deannotate): %w", err)
	}
	// D-P2-8: ASM runs on the JVM classpath here — hash-check it
	// against the signed manifest like the desugar jar above.
	if err := verifyOwnJarFile(bc.fs, bc.lgr, asmJar); err != nil {
		return err
	}

	deannotateCode := `import org.objectweb.asm.*;
import java.io.*;
import java.nio.file.*;
import java.util.zip.*;
import java.util.*;

public class Deannotate {
    private static final Set<String> STRIP_ANNOTATIONS = new HashSet<>(Arrays.asList(
        "Lcom/google/appinventor/components/annotations/Asset;",
        "Lcom/google/appinventor/components/annotations/IsColor;",
        "Lcom/google/appinventor/components/annotations/Shadow;",
        "Lcom/google/appinventor/components/annotations/DefaultValue;",
        "Lcom/google/appinventor/components/annotations/Options;",
        "Lcom/google/appinventor/components/annotations/DesignerComponent;",
        "Lcom/google/appinventor/components/annotations/Component;",
        "Lcom/google/appinventor/components/annotations/SimpleObject;",
        "Lcom/google/appinventor/components/annotations/DesignerProperty;",
        "Lcom/google/appinventor/components/annotations/Designer;",
        "Lcom/google/appinventor/components/annotations/SimpleProperty;",
        "Lcom/google/appinventor/components/annotations/Property;",
        "Lcom/google/appinventor/components/annotations/SimplePropertyCopier;",
        "Lcom/google/appinventor/components/annotations/SimpleFunction;",
        "Lcom/google/appinventor/components/annotations/Function;",
        "Lcom/google/appinventor/components/annotations/SimpleEvent;",
        "Lcom/google/appinventor/components/annotations/Event;",
        "Lcom/google/appinventor/components/annotations/PropertyCategory;",
        "Lcom/google/appinventor/components/common/ComponentCategory;",
        "Lcom/google/appinventor/components/common/ShadowType;",
        "Lcom/google/appinventor/components/common/DefaultValueType;",
        "Lcom/google/appinventor/components/common/PropertyTypeConstants;"
    ));

    public static void main(String[] args) throws Exception {
        Path jarPath = Paths.get(args[0]);

        Path tempJarPath = jarPath.resolveSibling(jarPath.getFileName().toString().replace(".jar", "_temp.jar"));

        try (ZipInputStream zis = new ZipInputStream(new BufferedInputStream(Files.newInputStream(jarPath)));
             ZipOutputStream zos = new ZipOutputStream(new BufferedOutputStream(Files.newOutputStream(tempJarPath)))) {

            ZipEntry entry;
            byte[] buffer = new byte[4096];
            while ((entry = zis.getNextEntry()) != null) {
                String name = entry.getName();
                ZipEntry outEntry = new ZipEntry(name);
                outEntry.setTime(entry.getTime());
                zos.putNextEntry(outEntry);

                if (name.endsWith(".class")) {
                    ByteArrayOutputStream baos = new ByteArrayOutputStream();
                    int len;
                    while ((len = zis.read(buffer)) != -1) {
                        baos.write(buffer, 0, len);
                    }
                    byte[] classBytes = baos.toByteArray();
                    byte[] modifiedBytes = deannotateClass(classBytes);
                    zos.write(modifiedBytes);
                } else {
                    int len;
                    while ((len = zis.read(buffer)) != -1) {
                        zos.write(buffer, 0, len);
                    }
                }
                zos.closeEntry();
            }
        }

        Files.delete(jarPath);
        Files.move(tempJarPath, jarPath);
    }

    private static byte[] deannotateClass(byte[] classBytes) {
        ClassReader cr = new ClassReader(classBytes);
        ClassWriter cw = new ClassWriter(0);

        ClassVisitor cv = new ClassVisitor(Opcodes.ASM9, cw) {
            private boolean shouldStrip(String desc) {
                // The same full set for Java and Kotlin: the
                // annotation processor already consumed these at
                // compile time, so keeping them on Kotlin classes
                // (the old code stripped only @SimpleObject there,
                // for no documented reason) only leaked designer
                // metadata into the shipped jar.
                return STRIP_ANNOTATIONS.contains(desc);
            }

            @Override
            public AnnotationVisitor visitAnnotation(String desc, boolean visible) {
                if (shouldStrip(desc)) {
                    return null;
                }
                return super.visitAnnotation(desc, visible);
            }

            @Override
            public AnnotationVisitor visitTypeAnnotation(int typeRef, TypePath typePath, String desc, boolean visible) {
                // TYPE_USE annotations live here, not in
                // visitAnnotation: a @Options/@Asset on a return
                // type (or a type parameter, or a field's type)
                // used to survive deannotate and leak designer
                // metadata into the shipped jar.
                if (shouldStrip(desc)) {
                    return null;
                }
                return super.visitTypeAnnotation(typeRef, typePath, desc, visible);
            }

            @Override
            public FieldVisitor visitField(int access, String name, String desc, String signature, Object value) {
                FieldVisitor fv = super.visitField(access, name, desc, signature, value);
                return new FieldVisitor(Opcodes.ASM9, fv) {
                    @Override
                    public AnnotationVisitor visitAnnotation(String desc, boolean visible) {
                        if (shouldStrip(desc)) {
                            return null;
                        }
                        return super.visitAnnotation(desc, visible);
                    }

                    @Override
                    public AnnotationVisitor visitTypeAnnotation(int typeRef, TypePath typePath, String desc, boolean visible) {
                        if (shouldStrip(desc)) {
                            return null;
                        }
                        return super.visitTypeAnnotation(typeRef, typePath, desc, visible);
                    }
                };
            }

            @Override
            public MethodVisitor visitMethod(int access, String name, String desc, String signature, String[] exceptions) {
                MethodVisitor mv = super.visitMethod(access, name, desc, signature, exceptions);
                return new MethodVisitor(Opcodes.ASM9, mv) {
                    @Override
                    public AnnotationVisitor visitAnnotation(String desc, boolean visible) {
                        if (shouldStrip(desc)) {
                            return null;
                        }
                        return super.visitAnnotation(desc, visible);
                    }

                    @Override
                    public AnnotationVisitor visitParameterAnnotation(int parameter, String desc, boolean visible) {
                        // A @Options/@Asset on a parameter used to
                        // survive: parameter annotations are a
                        // separate visit from method annotations.
                        if (shouldStrip(desc)) {
                            return null;
                        }
                        return super.visitParameterAnnotation(parameter, desc, visible);
                    }

                    @Override
                    public AnnotationVisitor visitTypeAnnotation(int typeRef, TypePath typePath, String desc, boolean visible) {
                        if (shouldStrip(desc)) {
                            return null;
                        }
                        return super.visitTypeAnnotation(typeRef, typePath, desc, visible);
                    }
                };
            }
        };

        cr.accept(cv, 0);
        return cw.toByteArray();
    }
}`

	env := []string{
		"AIXFY_PROJECT_ROOT=" + bc.fs.Cwd,
		"AIXFY_VERSION=" + utils.PackageVersion,
		"AIXFY_BUILT_WITH=" + utils.BuiltWithString,
		"AIXFY_HOME=" + bc.fs.AIXFYHomeDir,
	}

	// Precompiled Deannotate (tools/deannotate/Deannotate.class,
	// built by scripts/build-deannotate-class.sh from
	// aixfy-deannotate/Deannotate.java): running the class is the
	// only form the Android JVM bridge supports — the old
	// `java Deannotate.java` single-file launch does not exist
	// under the bridge (or on ART). The class is also used on
	// desktop when present: same source, same ASM, same output
	// (verified by the byte-identical matrix pins). Only when
	// the class is missing (a checkout that predates it) does
	// the build fall back to writing Deannotate.java and
	// launching it as a source file, exactly as before.
	if classDir, err := bc.fs.ResolveFilePath("tools", "deannotate"); err == nil {
		if _, err := os.Stat(filepath.Join(classDir, "Deannotate.class")); err == nil {
			// R2-J1: the precompiled classes run as JVM code —
			// hash-check them against the signed tools manifest
			// before executing, like the desugar and ASM jars
			// above. A tampered Deannotate.class used to run
			// unchecked.
			if err := bc.verifyDeannotateClasses(classDir); err != nil {
				return err
			}
			pr := &utils.ProcessRunner{LogCallback: bc.logLine}
			cp := desugarJar + string(filepath.ListSeparator) + asmJar + string(filepath.ListSeparator) + classDir
			args := append(fastJVMArgs(),
				"-cp", cp,
				"Deannotate",
				sourcesJarPath,
			)
			return pr.RunExecutable(bc.javaExe(), args, env)
		}
	}

	// Android: the source-file fallback below cannot run under
	// the JVM bridge (`java File.java` source launch does not
	// exist there) — fail loudly naming the missing precompiled
	// class instead of dying cryptically inside the runner.
	if runtime.GOOS == "android" {
		return fmt.Errorf("tools/deannotate/Deannotate.class is missing — the Android bundle is incomplete (reinstall the app)")
	}

	javaFile := filepath.Join(bc.fs.BuildFilesDir(), "Deannotate.java")
	if err := os.WriteFile(javaFile, []byte(deannotateCode), 0644); err != nil {
		return err
	}
	defer os.Remove(javaFile)

	pr := &utils.ProcessRunner{LogCallback: bc.logLine}
	args := append(fastJVMArgs(),
		"-cp", desugarJar+string(filepath.ListSeparator)+asmJar,
		javaFile,
		sourcesJarPath,
	)

	return pr.RunExecutable(bc.javaExe(), args, env)
}

// removeStaleBlockImages deletes the generated out/blocks tree
// when a build does not generate block images. GenerateBlocksImages
// wipes the tree when it runs, but a build without -b and without
// docs used to leave the previous build's PNGs behind — stale block
// images that shipped as if they were current. out/blocks holds only
// generated images, so removing the whole tree is safe.
func removeStaleBlockImages(projectDir string) error {
	blocksDir := filepath.Join(projectDir, "out", "blocks")
	if err := os.RemoveAll(blocksDir); err != nil {
		return fmt.Errorf("failed to clear stale block images: %w", err)
	}
	return nil
}

// removeStaleDocumentation deletes the generated
// out/documentation.md when a build does not generate docs.
// Leaving it behind (the old behaviour) shipped stale docs
// whose block images the same build had just removed.
func removeStaleDocumentation(projectDir string) error {
	docPath := filepath.Join(projectDir, "out", "documentation.md")
	if err := os.Remove(docPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to clear stale documentation: %w", err)
	}
	return nil
}

// docsBlocksJob is the docs + block-images generation running
// overlapped with the packaging pipeline (see Run). The goroutine
// captures plain values only — paths and config scalars copied at
// launch — and never touches BuildCommand state (logger,
// diagnostics collector, profile steps, warnOnce set): those are
// single-goroutine state, and the generators themselves are pure
// file-to-file functions that report only through their error
// return. join is idempotent and must be called before Run
// returns on every path (Run defers a backstop join), so the job
// can never write out/ files into a later build.
type docsBlocksJob struct {
	done   chan docsBlocksResult
	joined bool
	err    error
	took   time.Duration
}

type docsBlocksResult struct {
	err  error
	took time.Duration
}

// startDocsBlocks launches docs + block-image generation (or the
// stale-image cleanup when neither is wanted) on a goroutine.
// The docs embed block images (including Helper dropdowns), so a
// build that generates docs must generate the block images too —
// otherwise the published docs link to images that do not exist.
func (bc *BuildCommand) startDocsBlocks(cfg *config.Config) *docsBlocksJob {
	rawDir := bc.fs.BuildRawDir()
	cwd := bc.fs.Cwd
	sharedDir := docsBlocksSharedDir(bc.fs)
	blockPNGCacheDir := ""
	if sharedDir != "" && !bc.forceRebuild {
		blockPNGCacheDir = filepath.Join(filepath.Dir(sharedDir), "block-png-cache")
	}
	genDocs := bc.effectiveDocs(cfg)
	targetPlatform := cfg.TargetPlatform
	shadowBlocks := cfg.ShadowBlocks
	blocks := bc.blocks
	job := &docsBlocksJob{done: make(chan docsBlocksResult, 1)}
	go func() {
		t0 := time.Now()
		job.done <- docsBlocksResult{err: generateDocsAndBlocks(rawDir, cwd, sharedDir, blockPNGCacheDir, genDocs, blocks, targetPlatform, shadowBlocks, bc.forceRebuild), took: time.Since(t0)}
	}()
	return job
}

// generateDocsAndBlocksUncached is the overlapped work itself,
// split out so tests can drive it without a full build. The
// generateDocsAndBlocks wrapper in docs_blocks_cache.go skips it
// when the docs/blocks cache proves the outputs on disk are
// already exactly what it would write.
func generateDocsAndBlocksUncached(rawDir, cwd, blockPNGCacheDir string, genDocs, blocks bool, targetPlatform string, shadowBlocks bool) error {
	if genDocs {
		if err := docs.Generate(rawDir, cwd, targetPlatform); err != nil {
			return err
		}
	}
	if !genDocs {
		if err := removeStaleDocumentation(cwd); err != nil {
			return err
		}
	}
	if blocks || genDocs {
		componentsJson := filepath.Join(rawDir, "components.json")
		if _, err := os.Stat(componentsJson); os.IsNotExist(err) {
			return nil
		}
		return pkgblocks.GenerateBlocksImagesCached(componentsJson, cwd, shadowBlocks, blockPNGCacheDir)
	}
	return removeStaleBlockImages(cwd)
}

// join waits for the job and returns its error. Idempotent: the
// first call receives the result, later calls return it again.
func (j *docsBlocksJob) join() error {
	if !j.joined {
		res := <-j.done
		j.err = res.err
		j.took = res.took
		j.joined = true
	}
	return j.err
}

func (bc *BuildCommand) devDepsNeedSync(cfg *config.Config) bool {
	if _, err1 := bc.lib.ProcessorJar(); err1 != nil {
		return true
	}
	if _, err2 := bc.lib.DesugarJar(); err2 != nil {
		return true
	}

	if cfg != nil && cfg.Kotlin.Enabled {
		ktVer := cfg.Kotlin.CompilerVersion
		if ktVer == "" {
			// Was a hardcoded "1.8.0": a version the 2.4 engine
			// cannot even parse as a language version, so every
			// Kotlin project without an explicit pin failed the
			// sync check. The default pin is the single source.
			ktVer = utils.DefaultKtVersion
		}
		if !bc.lib.HasLocalKotlin(ktVer) {
			compCoord := services.KotlinGroupId + ":kotlin-compiler-embeddable:" + ktVer
			kaptCoord := services.KotlinGroupId + ":kotlin-annotation-processing-embeddable:" + ktVer

			// Check runtime jars
			if _, err := bc.lib.KotlinRuntimeJars(ktVer); err != nil {
				return true
			}
			// Check compiler
			if art, err := bc.lib.BuildLibsBox.Get(compCoord); err != nil || art == nil {
				return true
			}
			// Check kapt
			if art, err := bc.lib.BuildLibsBox.Get(kaptCoord); err != nil || art == nil {
				return true
			}
		}
	}

	// Xtend (C7): the same self-heal as Kotlin above. Without
	// this check a lost Xtend toolchain (a hand-deleted or corrupt
	// build-libs box — the 11-22 F1 wipe had exactly this shape)
	// sailed past the sync check and failed later with "Xtend
	// compiler not found … run aixfy sync first", while a Kotlin
	// build in the same state re-synced itself. The core coord
	// must be present and its whole compiler tree resolvable.
	// The bundled AixfyXtend driver jar counts as the toolchain:
	// with it present the box entry is not needed, so a missing
	// one must not trigger a re-sync.
	if cfg != nil && cfg.Xtend {
		if _, err := bc.lib.AixfyXtendJar(); err != nil {
			if art, err := bc.lib.BuildLibsBox.Get(services.XtendCoreCoord); err != nil || art == nil {
				return true
			}
			if _, err := bc.lib.XtendCompilerJars(); err != nil {
				return true
			}
		}
	}

	return false
}

func writeArgsFile(path string, args []string) error {
	var lines []string
	for _, arg := range args {
		// Convert all backslashes to forward slashes to avoid escape sequence issues
		normalized := strings.ReplaceAll(arg, "\\", "/")

		if strings.Contains(normalized, " ") {
			// Double quote and escape double quotes
			escaped := strings.ReplaceAll(normalized, "\"", "\\\"")
			lines = append(lines, `"`+escaped+`"`)
		} else {
			lines = append(lines, normalized)
		}
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0644)
}

// getJavaMajorVersionE returns the major version of the JDK that
// compiles this project (8, 11, 17, 21, ...). It FAILS LOUDLY when
// the version cannot be determined: the old silent fallback to 8
// skipped the --add-opens flags the Kotlin compiler and the
// desugarer need on JDK 9+, and the build then failed later with a
// cryptic module error instead of saying the JDK could not be read.
func (bc *BuildCommand) getJavaMajorVersionE() (int, error) {
	// Cached per build: the probe spawns a whole JVM (`java
	// -version`), and the Kotlin path asks twice per build
	// (kotlinc, desugarer) — on the phone each probe is a cold
	// JVM start through the jvm-runner. The JDK cannot change
	// mid-build, so the second probe would only repeat the first.
	if bc.javaMajorVersionOK {
		return bc.javaMajorVersion, nil
	}
	// S10: share the fingerprint memo's probe — Run already ran
	// `java -version` once for the fingerprint, so a second
	// spawn here is pure waste. A memo miss (no memo yet, or a
	// cached probe failure) falls through to the direct probe
	// below, which fails loudly as before.
	if bc.fpMemo != nil {
		if out, ok := bc.fpMemo.JavaVersion(bc.javaExe()); ok {
			if major, err := parseJavaMajorVersion(out, bc.javaExe()); err == nil {
				bc.javaMajorVersion = major
				bc.javaMajorVersionOK = true
				return major, nil
			}
		}
	}
	// The probe goes through ProcessRunner, not exec.Command
	// directly: on Android `java` is the jvm-runner, and the
	// runner's argv translation (plus its -version handling)
	// lives behind that funnel. The output is the same either
	// way — `java -version` writes to stderr, and RunOutput
	// captures stdout+stderr combined. Capped at a minute: the
	// probe should answer in well under a second, and the
	// ProcessRunner default (30 minutes) would stall the build
	// on a hung runner.
	pr := &utils.ProcessRunner{Timeout: time.Minute}
	outStr, err := pr.RunOutput(bc.javaExe(), []string{"-version"}, nil)
	if err != nil {
		return 0, fmt.Errorf("failed to run %s -version: %w", bc.javaExe(), err)
	}
	major, err := parseJavaMajorVersion(outStr, bc.javaExe())
	if err != nil {
		return 0, err
	}
	bc.javaMajorVersion = major
	bc.javaMajorVersionOK = true
	return major, nil
}

// parseJavaMajorVersion extracts the major version from `java
// -version` output ("17.0.9" -> 17, "1.8.0_392" -> 8,
// "22-ea" -> 22). Shared by getJavaMajorVersionE's direct probe
// and its fingerprint-memo path (S10).
func parseJavaMajorVersion(output, javaExe string) (int, error) {
	idx := strings.Index(output, "version \"")
	if idx == -1 {
		return 0, fmt.Errorf("could not parse a version from %s -version output: %q", javaExe, output)
	}
	start := idx + len("version \"")
	end := strings.Index(output[start:], "\"")
	if end == -1 {
		return 0, fmt.Errorf("could not parse a version from %s -version output: %q", javaExe, output)
	}
	verStr := output[start : start+end]
	var major int
	if strings.HasPrefix(verStr, "1.") {
		parts := strings.Split(verStr, ".")
		if len(parts) > 1 {
			if v, err := leadingMajor(parts[1]); err == nil {
				major = v
			}
		}
	} else {
		parts := strings.Split(verStr, ".")
		if len(parts) > 0 {
			if v, err := leadingMajor(parts[0]); err == nil {
				major = v
			}
		}
	}
	if major == 0 {
		return 0, fmt.Errorf("could not parse Java version %q from %s -version", verStr, javaExe)
	}
	return major, nil
}

// leadingMajor parses the major version out of one dotted version
// segment ("22-ea" -> 22, "22+35" -> 22): Early Access and build
// numbers ride on the segment as a non-digit suffix, and a plain
// Atoi on the whole segment fails on them (A-P2-6) — so `java
// -version` reporting "22-ea" used to fail the whole build. An
// empty leading run is not a version.
func leadingMajor(segment string) (int, error) {
	i := 0
	for i < len(segment) && segment[i] >= '0' && segment[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, fmt.Errorf("no leading digits in %q", segment)
	}
	return strconv.Atoi(segment[:i])
}

// getJavaMajorVersion is the legacy fallback used by callers outside
// the build pipeline (aixfy test): 8 when the version cannot be
// determined. Build code must use getJavaMajorVersionE and fail loudly.
func (bc *BuildCommand) getJavaMajorVersion() int {
	if v, err := bc.getJavaMajorVersionE(); err == nil {
		return v
	}
	return 8
}

// classSig identifies one .class entry's bytes WITHOUT reading
// them: the CRC32 + uncompressed size from the zip central
// directory. Two entries with equal CRC32 and size have (with
// overwhelming probability) equal bytes, so the dedup passes
// compare sigs instead of decompressing + SHA-256ing every
// duplicated class — the old code hashed ~8,000 duplicated
// classes per pass (~1.5s even after hashing went lazy, because
// each hash re-opened its jar). A CRC32 collision between two
// genuinely different class files would only ever suppress a
// differing-bytes warning, never change a drop decision (drops
// are by name); the shrinker/D8 still fail loudly on real
// duplicates.
type classSig struct {
	crc  uint32
	size uint64
}

// knownDifferingClassPair reports whether two jars are the known
// annotations.jar / AndroidRuntime.jar pair: aixfy ships its own
// Kotlin-compiled versions of the MIT annotation classes in
// runtime/annotations.jar while MIT's Java versions live in
// runtime/AndroidRuntime.jar, and AndroidRuntime.jar leads the
// classpath, so its copy is the intended winner by design. The
// bytes genuinely differ (36 classes in AdMob's build), so
// warning about every one of them on every build is noise, not
// signal — the pair is debug-logged instead, and any other pair
// still warns.
//
// The match is by tool-tree path, not by file name (A3-L1): a
// local jar can legally be named anything, so a
// provided_dependencies: entry for deps/annotations.jar used to
// match by basename and silence a genuine differing-bytes warning
// — and, when it sorted first, silently win over the
// AndroidRuntime.jar copy. Both sides must be the bundled runtime
// jars, in the same tool-tree directory.
func knownDifferingClassPair(keptJar, otherJar string) bool {
	if a, ok := toolRuntimeJarRoot(keptJar, "AndroidRuntime.jar"); ok {
		if b, ok := toolRuntimeJarRoot(otherJar, "annotations.jar"); ok && a == b {
			return true
		}
	}
	if a, ok := toolRuntimeJarRoot(keptJar, "annotations.jar"); ok {
		if b, ok := toolRuntimeJarRoot(otherJar, "AndroidRuntime.jar"); ok && a == b {
			return true
		}
	}
	return false
}

// toolRuntimeJarRoot reports whether jarPath is one of the bundled
// runtime jars (name) in a tool-tree directory, and if so the
// tool-tree root prefix before that directory. The bundled jars
// live in runtime/ (new layout, absolute like
// <toolRoot>/runtime/annotations.jar, or tool-root-relative as
// runtime/annotations.jar) or lib/appinventor/ (old layout), and
// ai2ProvidedParts falls back to a top-level libs/ directory — so
// the parent directory's base name is one of "runtime",
// "appinventor" or "libs". The root prefix must match on both
// sides, so a local deps/annotations.jar next to a tool-tree
// AndroidRuntime.jar never qualifies, and neither does a pair of
// same-named jars in an unrelated directory.
func toolRuntimeJarRoot(jarPath, name string) (string, bool) {
	cleaned := filepath.Clean(jarPath)
	for _, dir := range []string{"runtime", "appinventor", "libs"} {
		rel := dir + string(filepath.Separator) + name
		if cleaned == rel {
			return "", true
		}
		if suffix := string(filepath.Separator) + rel; strings.HasSuffix(cleaned, suffix) {
			return strings.TrimSuffix(cleaned, suffix), true
		}
	}
	return "", false
}

// warnDifferingClass warns that two jars ship the same class with
// different bytes, naming the class and both jars — the merge
// loop's C-1 warning, for the provided-classpath helpers the merge
// never sees (a provided-only jar is never merged, so the merge
// warning cannot fire for it). keptJar is the jar whose copy wins;
// resolution describes what happens to the other copy.
func (bc *BuildCommand) warnDifferingClass(class, keptJar, otherJar, resolution string) {
	if knownDifferingClassPair(keptJar, otherJar) {
		// Known pair, intended winner: debug only, no warning.
		bc.lgr.Dbg(fmt.Sprintf("Duplicate class %s shipped by both %s and %s with different content — keeping the copy from %s by design (aixfy's annotations.jar vs MIT's AndroidRuntime.jar)", class, filepath.Base(keptJar), filepath.Base(otherJar), filepath.Base(keptJar)))
		return
	}
	bc.warnOnce(fmt.Sprintf("Duplicate class %s shipped by both %s and %s with different content — %s; if the other copy is the newer implementation, the extension may fail at runtime (NoSuchMethodError/NoSuchFieldError)", class, filepath.Base(keptJar), filepath.Base(otherJar), resolution))
}

// deduplicateClasspathJars drops jars that add nothing new — and ONLY
// those. This is the single dedup pass over a library classpath:
// the old second pass (deduplicateStrictClasspathJars, A-IMP-1) did
// exactly the same per-class check, so after this pass ran it could
// never drop anything — it was a no-op and is gone. The dedup decision is per class, not per jar: a jar is dropped
// only when every one of its classes is already provided by an earlier
// jar. The old rule dropped a jar at >90% overlap, silently losing the
// unique classes in its remaining <10% (and the android.jar filter
// below did the same at >10% overlap). A dropped jar is logged at
// debug level (-v only) with its class count — the drop is routine
// on every build (same jars every time), so it must not look like a
// warning; a dropped class whose bytes DIFFER from the kept copy
// still warns loudly (see warnDifferingClass below).
// jarClassScan is one cached jar listing (see jarScan).
type jarClassScan struct {
	size    int64
	mtime   int64 // UnixNano
	classes []string
	// sigList holds one signature per class, aligned with
	// classes; sigs is the name-keyed form built lazily by
	// sig() — most jars never need a signature lookup, and
	// building 26k-entry maps for the whole classpath on
	// cache load was a visible slice of the dedup scan.
	sigList []classSig
	sigs    map[string]classSig
	// fresh marks an entry validated or scanned in this
	// build: jarScan serves it without re-statting the jar
	// (the trio asks for the same jars repeatedly, and library
	// jars are immutable inputs for one Run — the cache resets
	// at the top of Run). Entries loaded from disk start
	// un-fresh and validate by size+mtime once. The hit is
	// only trusted inside a real build (bc.fs set) and never
	// for jars under the build dir: scratch jars there (the
	// trio's trimmed outputs) can be rewritten mid-build and
	// must revalidate.
	fresh bool
}

// jarScan returns the cached listing of one jar: the .class entry
// names (in zip order) plus one signature per entry (see
// classSig), validated by file size + mtime. The dedup trio lists
// every classpath jar three times per D8/shrinker step, and the
// listing + signature read is one central-directory pass per jar
// per build.
// pathUnderDir reports whether path lives under dir (both made
// absolute first; a relative path reads against the cwd).
func pathUnderDir(path, dir string) bool {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absDir, absPath)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// underBuildDir is pathUnderDir(path, BuildDir) with the build
// dir's absolute form cached on the command and a string-prefix
// fast path for the absolute jar paths the trio passes: the
// fresh-entry check in jarScan runs once per duplicate class
// (thousands per build), and two filepath.Abs calls each time
// cost more than the cache lookup being guarded. A relative
// path, or any doubt, falls back to pathUnderDir exactly.
func (bc *BuildCommand) underBuildDir(path string) bool {
	if bc.buildDirAbs == "" {
		abs, err := filepath.Abs(bc.fs.BuildDir())
		if err != nil {
			return pathUnderDir(path, bc.fs.BuildDir())
		}
		bc.buildDirAbs = abs
	}
	if filepath.IsAbs(path) {
		return strings.HasPrefix(path, bc.buildDirAbs+string(filepath.Separator))
	}
	return pathUnderDir(path, bc.fs.BuildDir())
}

func (bc *BuildCommand) jarScan(path string) (jarClassScan, error) {
	if !bc.jarScanCacheLoaded {
		bc.jarScanCacheLoaded = true
		bc.jarClassCache = loadJarScanCache(bc.fs)
	}
	if e, ok := bc.jarClassCache[path]; ok && e.fresh && bc.fs != nil && !bc.underBuildDir(path) {
		return e, nil
	}
	if info, err := os.Stat(path); err == nil {
		if e, ok := bc.jarClassCache[path]; ok && e.size == info.Size() && e.mtime == info.ModTime().UnixNano() {
			e.fresh = true
			bc.jarClassCache[path] = e
			return e, nil
		}
	}
	r, err := zip.OpenReader(path)
	if err != nil {
		return jarClassScan{}, err
	}
	defer r.Close()
	scan := jarClassScan{}
	for _, f := range r.File {
		if !f.FileInfo().IsDir() && strings.HasSuffix(f.Name, ".class") {
			scan.classes = append(scan.classes, f.Name)
			scan.sigList = append(scan.sigList, classSig{crc: f.CRC32, size: f.UncompressedSize64})
		}
	}
	if info, err := os.Stat(path); err == nil {
		if bc.jarClassCache == nil {
			bc.jarClassCache = make(map[string]jarClassScan)
		}
		scan.size = info.Size()
		scan.mtime = info.ModTime().UnixNano()
		scan.fresh = true
		bc.jarClassCache[path] = scan
		// S7: a fresh listing means the persistent cache has
		// something new to save when Run exits — except a jar
		// under the build dir (the merged artJar and friends):
		// it changes every build, so persisting it never hits
		// next time and only forces a full multi-MB cache
		// rewrite on every build's exit path (2026-12-17).
		if bc.fs == nil || !bc.underBuildDir(path) {
			bc.jarScanCacheDirty = true
		}
	}
	return scan, nil
}

// jarClasses returns the .class entry names of one jar, cached per
// build (validated by file size + mtime): the dedup trio opens
// every classpath jar three times per D8/shrinker step, and once
// hashing went lazy the central-directory listing alone is most of
// the remaining scan cost (~0.30s for the whole 83-jar union on
// XtendTest, measured 2026-12-11 — the "~1.5s" this comment used
// to claim is stale, from before hashing went lazy). S7: the cache
// persists across builds (see jarscan_cache.go), so a repeat build
// re-lists only new or changed jars. A jar whose content changes
// with preserved size+mtime is missed — the same documented
// residual hole as the fingerprint cache (see fingerprintCache) —
// and a wrongly-cached listing only ever changes which duplicate
// classes the shrinker/D8 sees, which it still fails loudly on if
// they are real duplicates.
func (bc *BuildCommand) jarClasses(path string) ([]string, error) {
	scan, err := bc.jarScan(path)
	if err != nil {
		return nil, err
	}
	return scan.classes, nil
}

// jarScanSig returns cls's signature in the jar at path,
// building the name-keyed sig map on first use and caching it
// back into the per-build scan cache so repeat lookups for the
// same jar stay map hits.
func (bc *BuildCommand) jarScanSig(path string, scan jarClassScan, cls string) (classSig, bool) {
	if scan.sigs == nil {
		scan.sigs = make(map[string]classSig, len(scan.classes))
		for i, name := range scan.classes {
			if i < len(scan.sigList) {
				scan.sigs[name] = scan.sigList[i]
			}
		}
		if bc.jarClassCache != nil {
			if e, ok := bc.jarClassCache[path]; ok && e.size == scan.size && e.mtime == scan.mtime {
				e.sigs = scan.sigs
				bc.jarClassCache[path] = e
			}
		}
	}
	sig, ok := scan.sigs[cls]
	return sig, ok
}

// classSigDiffer reports whether cls has different bytes in jars
// a and b, by central-directory signature (see classSig). A
// same-path pair never differs; an unreadable side is treated as
// "unknown", not differing.
func (bc *BuildCommand) classSigDiffer(a, b, cls string) bool {
	if a == b {
		return false
	}
	sa, errA := bc.jarScan(a)
	if errA != nil {
		return false
	}
	sb, errB := bc.jarScan(b)
	if errB != nil {
		return false
	}
	sigA, okA := bc.jarScanSig(a, sa, cls)
	sigB, okB := bc.jarScanSig(b, sb, cls)
	return okA && okB && sigA != sigB
}

func (bc *BuildCommand) deduplicateClasspathJars(jarPaths []string) []string {
	type JarInfo struct {
		path    string
		classes []string
	}

	var jars []JarInfo
	for _, path := range jarPaths {
		classes, err := bc.jarClasses(path)
		if err != nil {
			jars = append(jars, JarInfo{path: path, classes: nil})
			continue
		}
		jars = append(jars, JarInfo{path: path, classes: classes})
	}

	// seenClasses records, per class, the jar whose copy wins —
	// first jar wins, like the trim below. A jar dropped whole
	// here loses every one of its classes, so when a dropped
	// class's bytes differ from the kept copy, warn naming the
	// class and both jars instead of dropping the duplicate
	// silently, the way mergeJarEntries does for merged deps
	// (A2-L3). Identical bytes stay silent: the common overlap
	// (annotations.jar vs AndroidRuntime.jar) is byte-identical
	// by construction. A partially-overlapping jar is KEPT whole
	// here — its duplicate classes are dropped downstream by
	// trimOverlappingClasspathJars, which warns for them there —
	// so this pass warns only for the jars it actually drops, and
	// no class is warned about twice. Bytes are compared by
	// central-directory signature (see classSig), never by
	// decompressing the entries.
	seenClasses := make(map[string]mergedClassOrigin)
	var finalJars []string

	for _, jar := range jars {
		if len(jar.classes) == 0 {
			finalJars = append(finalJars, jar.path)
			continue
		}

		dupCount := 0
		var differing []mergedClassOrigin
		var differingNames []string
		for _, cls := range jar.classes {
			if origin, exists := seenClasses[cls]; exists {
				dupCount++
				if bc.classSigDiffer(origin.jar, jar.path, cls) {
					differing = append(differing, origin)
					differingNames = append(differingNames, cls)
				}
			}
		}

		if dupCount == len(jar.classes) {
			for i, cls := range differingNames {
				bc.warnDifferingClass(cls, differing[i].jar, jar.path, fmt.Sprintf("keeping the copy from %s and dropping the one from %s", filepath.Base(differing[i].jar), filepath.Base(jar.path)))
			}
			bc.lgr.Dbg(fmt.Sprintf("Filtering out duplicate classpath jar: %s (all %d classes already on the classpath; safe to ignore)", filepath.Base(jar.path), len(jar.classes)))
			continue
		}

		for _, cls := range jar.classes {
			if _, exists := seenClasses[cls]; !exists {
				seenClasses[cls] = mergedClassOrigin{jar: jar.path}
			}
		}
		finalJars = append(finalJars, jar.path)
	}

	return finalJars
}

// trimOverlappingClasspathJars enforces the shrinker invariant that
// no class may appear twice on a library classpath (R8 fails the
// build with "Classpath type already present", and ProGuard/D8 reject
// duplicate library classes the same way) WITHOUT losing the unique
// classes of a partially-overlapping jar. A jar whose classes are all
// already seen is dropped; a jar with some overlap is rewritten to
// tmpDir as trimmed-<index>-<basename> holding only its not-yet-seen
// classes (plus its non-class entries), and the trimmed path replaces
// it. Runs after filterJarsAgainstLibJar so a jar fully shadowed by
// the --lib jar (e.g. android.jar itself) is already gone and is
// never copied. The trimmed jars live in the build scratch dir
// (.AIXFY/build/files) beside r8.args; their entries carry pinned
// reproducible timestamps.
func (bc *BuildCommand) trimOverlappingClasspathJars(jarPaths []string, tmpDir string) ([]string, error) {
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create scratch dir for trimmed classpath jars: %w", err)
	}
	// seenClasses records, per class, the jar whose copy wins —
	// first jar wins. A later jar shipping the same class with
	// different bytes is dropped below, so warn naming the class
	// and both jars (A2-L3), the way mergeJarEntries does for
	// merged deps; identical bytes stay silent. Bytes are
	// compared by central-directory signature (see classSig).
	seenClasses := make(map[string]mergedClassOrigin)
	result := make([]string, 0, len(jarPaths))
	for idx, path := range jarPaths {
		classes, err := bc.jarClasses(path)
		if err != nil {
			result = append(result, path)
			continue
		}
		if len(classes) == 0 {
			result = append(result, path)
			continue
		}
		dupCount := 0
		for _, cls := range classes {
			if origin, exists := seenClasses[cls]; exists {
				dupCount++
				if bc.classSigDiffer(origin.jar, path, cls) {
					bc.warnDifferingClass(cls, origin.jar, path, fmt.Sprintf("keeping the copy from %s and dropping the one from %s", filepath.Base(origin.jar), filepath.Base(path)))
				}
			}
		}
		if dupCount == 0 {
			for _, cls := range classes {
				seenClasses[cls] = mergedClassOrigin{jar: path}
			}
			result = append(result, path)
			continue
		}
		if dupCount == len(classes) {
			bc.lgr.Dbg(fmt.Sprintf("Trimming classpath jars: dropping %s (all %d classes already on the classpath; safe to ignore)", filepath.Base(path), len(classes)))
			continue
		}
		// Partial overlap: keep only the classes no earlier jar
		// provides. The classic case is annotations.jar: it shares
		// the long annotations with AndroidRuntime.jar but is the
		// only jar carrying the short annotations
		// Component/Designer/Event/Function/Property — dropping it
		// whole made R8 fail with "Missing class
		// ...annotations.Component" (J04, 2026-11-22). The jar is
		// opened only here, on the trim path: the listing above
		// came from the shared cache, and a jar that is kept whole
		// or dropped whole never needs its bytes.
		r, err := zip.OpenReader(path)
		if err != nil {
			result = append(result, path)
			continue
		}
		trimmedName := fmt.Sprintf("trimmed-%02d-%s", idx, filepath.Base(path))
		trimmedPath := filepath.Join(tmpDir, trimmedName)
		if err := writeTrimmedJar(r, trimmedPath, seenClasses); err != nil {
			r.Close()
			return nil, fmt.Errorf("failed to trim overlapping classpath jar %s: %w", path, err)
		}
		r.Close()
		for _, cls := range classes {
			if _, exists := seenClasses[cls]; !exists {
				seenClasses[cls] = mergedClassOrigin{jar: path}
			}
		}
		bc.lgr.Dbg(fmt.Sprintf("Trimming classpath jar %s: kept %d of %d classes (the rest already on the classpath; safe to ignore)", filepath.Base(path), len(classes)-dupCount, len(classes)))
		result = append(result, trimmedPath)
	}
	return result, nil
}

// writeTrimmedJar copies src (already open) to dst, keeping every
// entry except .class files whose name is in seen. Entry timestamps
// are pinned to the reproducible time so the trimmed jar is stable
// across builds.
func writeTrimmedJar(src *zip.ReadCloser, dst string, seen map[string]mergedClassOrigin) error {
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	zw, bw := newBufferedZipWriter(out)
	defer func() {
		zw.Close()
		bw.Flush()
	}()
	for _, f := range src.File {
		if !f.FileInfo().IsDir() && strings.HasSuffix(f.Name, ".class") {
			if _, dup := seen[f.Name]; dup {
				continue
			}
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		hdr := &zip.FileHeader{
			Name:     f.Name,
			Method:   zip.Deflate,
			Modified: utils.ReproducibleTime(),
		}
		hdr.SetMode(f.Mode())
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			rc.Close()
			return err
		}
		if _, err := io.Copy(w, rc); err != nil {
			rc.Close()
			return err
		}
		rc.Close()
	}
	return nil
}

// filterJarsAgainstLibJar removes from jarPaths any jar whose classes
// are ALL already present in libJar (e.g. android.jar) — fully
// shadowed jars only. R8 and ProGuard both reject duplicate class
// definitions across --lib and --classpath entries, but a jar with
// even one unique class must stay, or that class is lost.
func (bc *BuildCommand) filterJarsAgainstLibJar(jarPaths []string, libJar string) []string {
	// Build the set of all class names in the lib jar: a jar fully
	// shadowed by the lib jar is dropped below, and a dropped
	// class whose bytes differ from the lib copy is a real hazard,
	// so warn naming the class and both jars (A2-L3), the way
	// mergeJarEntries does for merged deps; byte-identical overlap
	// stays silent. The drop decision is by name; bytes are
	// compared by central-directory signature (see classSig) and
	// only for the classes of a jar that is actually dropped —
	// never for the whole lib jar (android.jar is 6,227 classes,
	// and it is also usually a candidate itself, so the old code
	// hashed it twice per pass). A candidate that IS the lib jar
	// (same path) never compares: identical bytes by definition.
	libClasses := make(map[string]bool)
	if classes, err := bc.jarClasses(libJar); err == nil {
		for _, cls := range classes {
			libClasses[cls] = true
		}
	}

	if len(libClasses) == 0 {
		return jarPaths
	}

	var result []string
	for _, path := range jarPaths {
		classes, err := bc.jarClasses(path)
		if err != nil {
			result = append(result, path)
			continue
		}
		dupCount := 0
		total := 0
		var shadowed []string
		for _, cls := range classes {
			total++
			if libClasses[cls] {
				dupCount++
				shadowed = append(shadowed, cls)
			}
		}
		// Drop only jars fully shadowed by the lib jar: the old rule
		// dropped anything with >10% overlap, silently losing the
		// jar's unique classes (see deduplicateClasspathJars).
		if total > 0 && dupCount == total {
			for _, cls := range shadowed {
				if bc.classSigDiffer(libJar, path, cls) {
					bc.warnDifferingClass(cls, libJar, path, fmt.Sprintf("keeping the copy from %s and dropping the one from %s", filepath.Base(libJar), filepath.Base(path)))
				}
			}
			bc.lgr.Dbg(fmt.Sprintf("Removing classpath jar shadowed by lib jar: %s (all %d classes overlap with %s; safe to ignore)", filepath.Base(path), total, filepath.Base(libJar)))
			continue
		}
		result = append(result, path)
	}
	return result
}

// getManifestClasses returns the classes the merged manifest
// declares (activities, services, receivers, providers, ...),
// for the shrinker keep rules and the manifest-class check. It
// FAILS LOUDLY (A-P2-3) instead of returning nil when the merged
// manifest cannot be read or parsed: mergeManifests requires
// src/AndroidManifest.xml for every build and always writes the
// merged manifest, so a missing or malformed merged manifest means
// something already went wrong upstream — returning nil silently
// dropped every component from the keep rules and let the
// manifest-class check pass vacuously. A manifest that parses but
// declares no components still returns an empty list with no error.
func (bc *BuildCommand) getManifestClasses() ([]string, error) {
	manifestPath := filepath.Join(bc.fs.BuildFilesDir(), "AndroidManifest.xml")
	data, err := os.ReadFile(manifestPath)
	readPath := manifestPath
	if err != nil {
		// Belt and braces beside mergeManifests copying the main
		// manifest through: a stale build dir (or a build that never
		// merged) must not silently drop the extension's own
		// components from the keep rules.
		srcPath := filepath.Join(bc.fs.SrcDir(), "AndroidManifest.xml")
		data, err = os.ReadFile(srcPath)
		if err != nil {
			return nil, fmt.Errorf("could not read the merged manifest at %s or the source manifest at %s: %w", manifestPath, srcPath, err)
		}
		readPath = srcPath
	}

	// The parsing itself lives in manifest_classes.go, so the
	// merged manifest, the extension's own manifest, and each
	// dependency AAR's manifest all resolve names the same way.
	classes, err := manifestClassesFromData(data)
	if err != nil {
		return nil, fmt.Errorf("could not parse the manifest at %s: %w", readPath, err)
	}
	return classes, nil
}

// gatherProguardRules returns the ProGuard/R8 rules for the build.
// It fails instead of silently dropping rules when the extension
// dependencies cannot be listed: a resolver failure used to leave
// AAR proguard.txt rules out of the build, which only surfaced later
// as a confusing shrinker error.
// serializableTypePresent reports whether the
// kotlinx.serialization.Serializable annotation type is present
// in the merged jar or any library jar (entry names only, via
// the cached jar scans). Any doubt — an unreadable jar — answers
// true, so the @Serializable scan runs exactly as before.
func (bc *BuildCommand) serializableTypePresent(artJarPath string, libraryJars []string) bool {
	const entry = "kotlinx/serialization/Serializable.class"
	// Direct central-directory entry scan (2026-12-17): the
	// old path went through jarScan, whose first call parses
	// the multi-MB jarscan cache — defeating the trio result
	// cache that just avoided it. Four zip opens are cheaper
	// than one cache parse. An unreadable jar answers true,
	// exactly as before.
	if artJarPath != "" {
		found, err := jarHasEntryName(artJarPath, entry)
		if err != nil {
			return true
		}
		if found {
			return true
		}
	}
	for _, jar := range libraryJars {
		found, err := jarHasEntryName(jar, entry)
		if err != nil {
			return true
		}
		if found {
			return true
		}
	}
	return false
}

// jarHasEntryName reports whether a jar's central directory
// lists entry. No class bytes are read.
func jarHasEntryName(jarPath, entry string) (bool, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return false, err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == entry {
			return true, nil
		}
	}
	return false, nil
}

func (bc *BuildCommand) gatherProguardRules(cfg *config.Config, artJarPath string, libraryJars []string) ([]string, error) {
	var rules []string
	rules = append(rules, "# Default rules provided by AIXFY")
	rules = append(rules, "-keep class * extends com.google.appinventor.components.runtime.AndroidNonvisibleComponent {")
	rules = append(rules, "    public protected *;")
	rules = append(rules, "}")
	rules = append(rules, "-keep class * extends com.google.appinventor.components.runtime.AndroidViewComponent {")
	rules = append(rules, "    public protected *;")
	rules = append(rules, "}")
	rules = append(rules, "-keepnames class * implements com.google.appinventor.components.common.OptionList {")
	rules = append(rules, "    enum *;")
	rules = append(rules, "    public protected *;")
	rules = append(rules, "    public static **[] values();")
	rules = append(rules, "    public static ** valueOf(java.lang.String);")
	rules = append(rules, "}")
	rules = append(rules, "-keep class * implements com.google.appinventor.components.common.OptionList {")
	rules = append(rules, "    enum *;")
	rules = append(rules, "    public protected *;")
	rules = append(rules, "    public static **[] values();")
	rules = append(rules, "    public static ** valueOf(java.lang.String);")
	rules = append(rules, "}")
	rules = append(rules, "-keepclassmembers enum * implements com.google.appinventor.components.common.OptionList {")
	rules = append(rules, "    enum *;")
	rules = append(rules, "    public protected *;")
	rules = append(rules, "    public static **[] values();")
	rules = append(rules, "    public static ** valueOf(java.lang.String);")
	rules = append(rules, "}")
	rules = append(rules, "-keepclassmembers enum * {")
	rules = append(rules, "    public static **[] values();")
	rules = append(rules, "    public static ** valueOf(java.lang.String);")
	rules = append(rules, "}")
	// No "-keeppackagenames gnu.kawa**, gnu.expr**" here, on
	// purpose: kawa/expr classes ship in runtime/kawa*.jar as
	// -libraryjars, never as program classes — no merged jar
	// carries them (0 entries in every merged jar checked) — so
	// the rule matched nothing in any build, while the tool still
	// warned the author about their own copy of it in
	// src/proguard-rules.pro. The create template dropped its
	// copy in item 3; this drops the tool's own. Projects that
	// still carry the rule in their local file keep working, and
	// the matches-nothing warning names it so the line can go.
	rules = append(rules, "-dontwarn java.lang.invoke.LambdaMetafactory")
	// javac --release 11+ (java_version 11/17/21) compiles string
	// concatenation ("a" + b) to invokedynamic StringConcatFactory,
	// and the compile android.jar does not carry that class (nor
	// LambdaMetafactory above — Android implements string concat
	// differently), so every '+' in extension code fails the
	// ProGuard step with "can't find referenced class
	// java.lang.invoke.StringConcatFactory". D8 rewrites the indy
	// to StringBuilder appends at dex time, so the reference never
	// reaches a device — silence it the same way. Only when a
	// java_version is set: at the 1.8 default javac emits
	// StringBuilder code, no indy.
	if cfg.JavaRelease() >= 11 {
		rules = append(rules, "-dontwarn java.lang.invoke.StringConcatFactory")
	}
	// Xtend projects: the precompiled Xtend runtime libraries (xbase
	// lib, xtend lib, and Guava via xtext) reference JDK/Android-absent
	// classes and members that no extension ever executes — indy
	// StringConcatFactory in the precompiled libs, Guava reflection's
	// AnnotatedType, Guava's hashing method-handle classes, and
	// Field/Method.canAccess (Java 9+). ProGuard fails every Xtend
	// build on these ("Please correct the above warnings first")
	// while R8 tolerates them, so `build -r` could never build an
	// Xtend extension. Silence them when Xtend is on; the
	// StringConcatFactory rule above is java_version-gated, but the
	// Xtend libs carry the indy references regardless of it.
	if cfg.Xtend {
		rules = append(rules, "-dontwarn java.lang.invoke.StringConcatFactory")
		rules = append(rules, "-dontwarn java.lang.reflect.AnnotatedType")
		rules = append(rules, "-dontwarn com.google.common.reflect.**")
		rules = append(rules, "-dontwarn com.google.common.hash.**")
		rules = append(rules, "-dontwarn org.eclipse.xtext.xbase.lib.util.ReflectExtensions")
	}
	rules = append(rules, "-dontwarn kotlin.**")
	rules = append(rules, "-dontwarn org.jetbrains.annotations.**")
	// Kotlin metadata (NDK audit P1-1): R8 stripped @Metadata and
	// .kotlin_module silently — the shrunk jar carried no
	// RuntimeVisibleAnnotations at all and no META-INF/ entry, so
	// any Kotlin code that needs its metadata (reflection,
	// ::class, data/sealed-class machinery, kotlinx.serialization)
	// broke at runtime with no warning. Keep the annotation
	// attribute and the kotlin.Metadata annotation type itself.
	// Gated on keepKotlin (a Kotlin project or --kt) so Java
	// builds keep their pinned shrink output byte-for-byte.
	// (.kotlin_module itself is a resource, not a class: R8 drops
	// it from its output and its pg-compat parser rejects
	// -keepresourcefiles, so execR8 snapshots it before R8 runs
	// and re-adds it to the shrunk jar afterwards.)
	// A4-L2: the same two rules are needed when kotlin-reflect
	// ships whole (shared_deps / resource AAR shipped as-is) even
	// when keepKotlin is false — the merged jar's Kotlin classes
	// then came only from the stdlib fallback, so the flip never
	// fired, but ProGuard still strips their @Metadata by default
	// while a working reflect implementation ships in the same
	// .aix. (The ASM strip hatch covers the same case on both
	// shrinker paths; these rules cover ProGuard's own annotation
	// stripping.)
	if bc.keepKotlin || bc.refOnlyHasKotlinReflect() {
		rules = append(rules, "-keepattributes RuntimeVisibleAnnotations")
		rules = append(rules, "-keep class kotlin.Metadata { *; }")
	}
	// A5-M1: the two rules above do NOT keep @Metadata on a class
	// the shrinker renames — both R8 and ProGuard drop the
	// annotation from every renamed Kotlin class, so a build with
	// kotlin-reflect ships zero usable Kotlin metadata while the
	// strip log still says "kotlin.Metadata kept". The fix is
	// keepnames, not keep, for exactly the classes that carry
	// @Metadata, and only when kotlin-reflect ships (merged or
	// whole — kotlinReflectPresent): with their names unchanged
	// the metadata stays valid, and -keepnames — unlike -keep —
	// does not arm ProGuard's Kotlin metadata support, which
	// cannot read Kotlin 2.4 metadata at all (AGENTS.md). A
	// keepnames rule keeps names only: an unused class or member
	// is still removed, so shrinking still shrinks — only the
	// obfuscation of Kotlin classes in reflect builds is traded
	// away, and only there. Builds without reflect get no rules
	// at all here, so their shrink output is byte-identical.
	// The member wildcard matters too: @Metadata names the
	// class's members, so renaming a member would leave the
	// metadata pointing at names that no longer exist.
	// A6-M2: keepnames is not enough at the MEMBER level. R8
	// removes unused property accessors while @Metadata still
	// names the properties, and kotlin-reflect then throws
	// IllegalCallableAccessException reading them — the
	// annotation survives, the member does not. So the
	// non-stdlib @Metadata classes (the author's code and
	// Kotlin-written dependencies — the classes reflection is
	// actually read over) get -keep instead, which keeps their
	// members alive too. The stdlib's own kotlin/* classes
	// keep -keepnames: -keep on all 994 of them would keep the
	// whole stdlib alive and defeat shrinking, and reflect's
	// own stdlib needs are kept by the A6-M3 library jar
	// instead. The A5-M1 rationale against -keep on the
	// ProGuard path is about the PROCESSOR-jar build only
	// (ProGuard 7.4.2 + kotlinx-metadata 0.6.0 on its
	// classpath, scripts/rebuild-processor-jar.sh) — the
	// shrinker path bundles ProGuard 7.10.0, which this
	// cycle proved live rewrites @Metadata d1/d2 (it drops
	// removed accessors and renames a constructor parameter),
	// so -keep on this path does not arm a metadata reader
	// that cannot read Kotlin 2.4 metadata. See AGENTS.md.
	if bc.kotlinReflectPresent(artJarPath) && artJarPath != "" {
		if classes, err := kotlinMetadataClasses(artJarPath); err != nil {
			bc.lgr.Warn(fmt.Sprintf("Could not scan %s for Kotlin classes carrying @Metadata — the shrinker may rename them and drop their metadata even though kotlin-reflect ships; the build continues without the keepnames rules: %v", artJarPath, err))
		} else if len(classes) > 0 {
			rules = append(rules, "# A5-M1/A6-M2: keep the names of classes carrying kotlin.Metadata while kotlin-reflect ships, so the shrinker cannot rename them and drop the annotation; non-stdlib classes get -keep so their members survive too (A6-M2 ghost properties)")
			for _, cls := range classes {
				dotted := strings.ReplaceAll(cls, "/", ".")
				if strings.HasPrefix(cls, "kotlin/") {
					rules = append(rules, "-keepnames class "+dotted+" { *; }")
				} else {
					rules = append(rules, "-keep class "+dotted+" { *; }")
				}
			}
		}
	}
	// A6-M2 (ProGuard half): ProGuard strips AnnotationDefault
	// attributes unless kept, and kotlin.Metadata's elements
	// (pn, xs, bv, ...) are only present on an annotation
	// instance when non-default — the shipped
	// kotlin/Metadata.class then has no default for pn, so
	// kotlin-reflect reading any @Metadata through the Java
	// annotation proxy throws IncompleteAnnotationException
	// ("kotlin.Metadata missing element pn") on first use
	// (verified live on the ProGuard path; R8 keeps the
	// defaults already). Keep the attribute whenever reflect
	// ships, on both shrinker paths — it costs nothing on
	// R8 and is load-bearing on ProGuard.
	if bc.kotlinReflectPresent(artJarPath) && artJarPath != "" {
		rules = append(rules, "# A6-M2: keep AnnotationDefault so kotlin-reflect can read @Metadata through the annotation proxy (ProGuard strips it, and a @Metadata instance omitting pn then throws IncompleteAnnotationException)")
		rules = append(rules, "-keepattributes AnnotationDefault")
	}
	// A6-M3: keep the stdlib classes the shipped-whole
	// kotlin-reflect jar itself references, whole — class, name
	// and members. The shrinkers tree-shake the merged stdlib
	// down to what the extension's own code uses, and reflect
	// ships whole in files/, never a shrinker input, so its
	// own stdlib needs are shaken away underneath it (R8 ships
	// 1 kotlin class, ProGuard 74 gutted ones). Passing the
	// reflect jar as a -libraryjar does NOT fix this: R8's
	// --classpath references keep no program class at all
	// (verified live — still 1 kotlin class), and ProGuard
	// keeps the referenced classes but RENAMES them
	// (kotlin/jvm/internal/Reflection -> kotlin/jvm/internal/p),
	// while the shipped-whole reflect jar looks them up by
	// name. So the needs are stated as rules instead, driven
	// by scanning the reflect jar's own constant pools for the
	// kotlin/* classes it references — general across reflect
	// versions, no hand-kept list to rot. -keep, not
	// -keepnames: reflect calls these classes' members
	// (Reflection.getOrCreateKotlinClass, Result's -impl
	// methods), and a name-only keep would leave the members
	// removable. The cost is real — every referenced stdlib
	// class ships whole in a reflect build — but it is the
	// cost of reflect working under a shrinker at all, and it
	// applies only when reflect ships whole; merged reflect
	// needs no rules (its references are program-to-program
	// and the shrinker follows them), and builds without
	// reflect get none either, so their shrink output is
	// byte-identical.
	if reflectJar := bc.kotlinReflectJarPath(); reflectJar != "" {
		if referenced, err := jarReferencedKotlinClasses(reflectJar); err != nil {
			bc.lgr.Warn(fmt.Sprintf("Could not scan %s for the Kotlin stdlib classes kotlin-reflect references — the shrinker may tree-shake the stdlib underneath the shipped-whole reflect jar; the build continues without those keep rules: %v", reflectJar, err))
		} else if len(referenced) > 0 {
			// A7-L2: the scan returns every kotlin/* class the
			// reflect jar references, including the ~2,400
			// kotlin/reflect/jvm/internal/impl/** and
			// kotlin/reflect/full/** classes that live in the
			// reflect jar itself and never in the merged program
			// jar — each became a dead -keep rule and R8
			// reported all 2,401 as "does not match anything",
			// burying real warnings. Intersect with the
			// program jar's classes first: only keep what the
			// shrinker can actually see. With no program jar
			// (unit tests calling gatherProguardRules with no
			// jar) there is nothing to intersect against, so
			// the scan stands as-is.
			if artJarPath != "" {
				if program, err := jarClassNameSet(artJarPath); err != nil {
					bc.lgr.Warn(fmt.Sprintf("Could not list the classes of %s to intersect the kotlin-reflect keep rules — the shrinker rules may name classes that are not in the program jar: %v", artJarPath, err))
				} else {
					kept := referenced[:0]
					for _, cls := range referenced {
						if program[cls] {
							kept = append(kept, cls)
						}
					}
					referenced = kept
				}
			}
			rules = append(rules, "# A6-M3: keep the stdlib classes the shipped-whole kotlin-reflect jar references, so the shrinkers cannot tree-shake them away underneath it")
			for _, cls := range referenced {
				if cls == "kotlin/Metadata" {
					continue // already fully kept by the -keep class kotlin.Metadata rule above
				}
				rules = append(rules, "-keep class "+strings.ReplaceAll(cls, "/", ".")+" { *; }")
			}
		}
	}
	// A6-L1: @Serializable classes get the same keepnames
	// protection whether or not kotlin-reflect ships. The
	// strip deliberately preserves @Metadata on exactly
	// these classes (StripDebug.isSerializable) even without
	// reflect, and without a rule here the shrinker renames
	// them and drops the annotation one step later — the
	// exemption defeated silently. -keepnames, not -keep:
	// the exemption is about the annotation surviving a
	// rename, and the runtime impact of member loss on
	// @Serializable classes could not be confirmed
	// (kotlinx-serialization-core's lookup is plain Java
	// reflection, never @Metadata). Classes already covered
	// by the reflect rules above are not repeated.
	// The @Serializable scan inflates every merged class; skip
	// it when the annotation type exists nowhere it could have
	// been compiled against — neither merged nor on the library
	// classpath (speed round 2026-12-16). A class can only carry
	// @Serializable if the type was on its compile classpath,
	// which is exactly the merged jars plus these library jars;
	// with the type absent from both, the scan could only ever
	// return empty. A nil library list (unit tests) means
	// unknown: scan as before.
	serializableScan := artJarPath != ""
	if serializableScan && libraryJars != nil && !bc.serializableTypePresent(artJarPath, libraryJars) {
		serializableScan = false
	}
	if serializableScan {
		if serializable, err := kotlinSerializableClasses(artJarPath); err != nil {
			bc.lgr.Warn(fmt.Sprintf("Could not scan %s for @Serializable classes — the shrinker may rename them and drop their @Metadata even though the strip exempts them: %v", artJarPath, err))
		} else if len(serializable) > 0 {
			// A7-L1: keep the kotlinx.serialization.Serializable
			// annotation type itself, not just the annotated
			// classes' names. The A6-L1 keepnames rule keeps a
			// @Serializable class's @Metadata through R8 — but
			// R8 strips the @Serializable annotation off the
			// class when nothing keeps the annotation type, and
			// the post-shrink strip then sees a class with
			// @Metadata but no @Serializable, so its exemption
			// no longer fires and it drops the @Metadata the
			// keepnames were protecting (verified live: R8
			// keeps both annotations only with this rule).
			// Emitted whenever any @Serializable class is
			// present, even when every such class is already
			// covered by the reflect -keep rules above — those
			// rules keep the classes, not the annotation type.
			rules = append(rules, "# A7-L1: keep the kotlinx.serialization.Serializable annotation type itself, so R8 cannot strip it off @Serializable classes and the post-shrink strip then drop their @Metadata")
			rules = append(rules, "-keep class kotlinx.serialization.Serializable { *; }")
			covered := make(map[string]bool)
			if bc.kotlinReflectPresent(artJarPath) {
				if meta, err := kotlinMetadataClasses(artJarPath); err == nil {
					for _, cls := range meta {
						covered[cls] = true
					}
				}
			}
			var extra []string
			for _, cls := range serializable {
				if !covered[cls] {
					extra = append(extra, cls)
				}
			}
			if len(extra) > 0 {
				rules = append(rules, "# A6-L1: keep the names of @Serializable classes so the shrinker cannot rename them and drop the @Metadata the strip exempts them for")
				for _, cls := range extra {
					rules = append(rules, "-keepnames class "+strings.ReplaceAll(cls, "/", ".")+" { *; }")
				}
			}
		}
	}
	// Optional references that real libraries carry but never need at
	// runtime on Android — without these, ProGuard refuses to run at
	// all ("Please correct the above warnings first"):
	//  - sun.misc / java.lang.instrument: kotlinx-coroutines' debug
	//    agent (only used with -javaagent, never on Android).
	//  - animal_sniffer: compile-time-only annotation on Kotlin code.
	//  - **.R / **.R$*: a library's R class is compile-time only —
	//    its fields are inlined by javac, and modern AARs do not ship
	//    R.class in classes.jar, so every R reference looks missing.
	//    (That is only about references: ProGuard itself can still
	//    CREATE an `R.class` by renaming a real class to `R`, which
	//    then collides with the resource R class `aixfy apk`
	//    generates — that collision is fixed by the class
	//    obfuscation dictionary in execProGuard, not here.)
	rules = append(rules, "-dontwarn sun.misc.**")
	rules = append(rules, "-dontwarn java.lang.instrument.**")
	rules = append(rules, "-dontwarn org.codehaus.mojo.animal_sniffer.**")
	//  - com.google.errorprone: error_prone_annotations arrives
	//    transitively via guava's listenablefuture in the
	//    appcompat/material tree, and its IncompatibleModifiers /
	//    RequiredModifiers annotations reference
	//    javax.lang.model.element.Modifier — a JDK compiler API
	//    that never exists in android.jar. The annotations are
	//    compile-time-only (error-prone is a static-analysis tool),
	//    so the references are never executed at runtime.
	rules = append(rules, "-dontwarn com.google.errorprone.**")
	//  - OkHttp's optional platform providers (Conscrypt,
	//    BouncyCastle, OpenJSSE): OkHttp probes for them at
	//    runtime and falls back when absent — they are never
	//    bundled. Without these, R8 fails the whole shrink with
	//    "Missing class org.conscrypt.Conscrypt" on any project
	//    that depends on OkHttp (its own consumer rules say the
	//    same; collect_rules is off by default, so they never
	//    arrive). Found by the 2026-12-17 hard-project round.
	//  - java.lang.invoke.MethodHandleProxies: commons-lang3
	//    references it optionally; android.jar does not carry
	//    it, so ProGuard refused to run at all.
	rules = append(rules, "-dontwarn org.conscrypt.**")
	rules = append(rules, "-dontwarn org.bouncycastle.**")
	rules = append(rules, "-dontwarn org.openjsse.**")
	rules = append(rules, "-dontwarn java.lang.invoke.MethodHandleProxies")
	rules = append(rules, "-dontwarn **.R")
	rules = append(rules, "-dontwarn **.R$*")
	// App Inventor ships ancient copies of several libraries as
	// "provided" jars (gson 2.1, old androidx appcompat/fragment/
	// lifecycle, firebase, protobuf...), and the extension bundles
	// the current versions of the same libraries. ProGuard resolves
	// a program class's references against the older provided copy
	// whenever the class exists in both, so it reports hundreds of
	// "can't find referenced method/field" warnings for members the
	// old copy simply does not have yet. Those warnings are not real
	// missing classes — the shipped program classes are the newer
	// ones, and the app build uses them. Silence the overlap.
	rules = append(rules, "-dontwarn androidx.**")
	rules = append(rules, "-dontwarn com.google.gson.**")
	rules = append(rules, "-dontwarn com.google.firebase.**")
	rules = append(rules, "-dontwarn com.google.api.**")
	rules = append(rules, "-dontwarn com.google.protobuf.**")
	// Google's ads SDK internals reference newer-platform APIs that are
	// not in the compile android.jar (AudioDeviceInfo.
	// getSpeakerLayoutChannelMask, Spatializer.getSpatializedChannelMasks
	// — both API 32+; Thread.threadId — Java 19+). The SDK guards those
	// calls at runtime with API-level checks, so the references are never
	// executed on devices that lack them. Silence them the same way.
	rules = append(rules, "-dontwarn com.google.android.gms.internal.ads.**")
	// Google's User Messaging Platform (UMP) consent SDK and the
	// Advertising ID client: R8's tree-shaking drops them even
	// though extension code calls them directly (verified by the
	// AdMob extension: with no keep rule the shipped .aix carried
	// zero com.google.android.ump.* classes and zero
	// com.google.android.gms.ads.identifier.* classes, so the
	// Consent component and the auto test-device ID silently did
	// nothing at runtime). Their AARs ship no keep rule for their
	// own API, so the tool keeps them here.
	rules = append(rules, "-keep class com.google.android.ump.** { *; }")
	rules = append(rules, "-keep class com.google.android.gms.ads.identifier.** { *; }")
	// The ad preloaders, server-side verification options, paid-event
	// value/listener and response info are called directly from
	// extension code, but R8's tree-shaking has silently dropped such
	// library classes before (the UMP consent SDK, 2026-11-20), so
	// they are kept by name here. Without them, PreloadAd, the SSV
	// properties, the AdPaid event and GetResponseInfo would do
	// nothing at runtime.
	rules = append(rules, "-keep class com.google.android.gms.ads.preload.** { *; }")
	rules = append(rules, "-keep class com.google.android.gms.ads.interstitial.InterstitialAdPreloader { *; }")
	rules = append(rules, "-keep class com.google.android.gms.ads.rewarded.RewardedAdPreloader { *; }")
	rules = append(rules, "-keep class com.google.android.gms.ads.appopen.AppOpenAdPreloader { *; }")
	rules = append(rules, "-keep class com.google.android.gms.ads.rewarded.ServerSideVerificationOptions { *; }")
	rules = append(rules, "-keep class com.google.android.gms.ads.rewarded.ServerSideVerificationOptions$* { *; }")
	rules = append(rules, "-keep class com.google.android.gms.ads.AdValue { *; }")
	rules = append(rules, "-keep class com.google.android.gms.ads.OnPaidEventListener { *; }")
	rules = append(rules, "-keep class com.google.android.gms.ads.ResponseInfo { *; }")
	rules = append(rules, "-keep class com.google.android.gms.ads.AdapterResponseInfo { *; }")
	// OneSignal's own classes reference each other in ways ProGuard
	// flags as unresolved (optional code paths the SDK never takes
	// without the missing piece). Silence those, and keep the one
	// descriptor class ProGuard complains is kept only by reference
	// (FCMInstallationIdException's constructor takes it).
	rules = append(rules, "-dontwarn com.onesignal.**")
	rules = append(rules, "-keep class com.onesignal.notifications.internal.registration.impl.FCMInstallationIdFailureReason { *; }")
	rules = append(rules, "-dontnote android.net.**,com.google.**,kotlin**,org.apache.**")
	rules = append(rules, "-dontnote proguard.configuration.ConfigurationLogger")
	rules = append(rules, "-dontnote com.google.devtools.build.android.desugar.runtime.ThrowableExtension")
	rules = append(rules, "-dontnote kotlin.reflect.TypesJVMKt")

	// Add local rules file from project if exists. The text is kept
	// for the matches-nothing warning at the end of this function.
	localRules := filepath.Join(bc.fs.SrcDir(), "proguard-rules.pro")
	localRulesContent := ""
	if _, err := os.Stat(localRules); err == nil {
		// FP2-1: a read error here used to be swallowed
		// (`content, _ := os.ReadFile`), so the shrinker ran
		// without the author's own keep rules and the build
		// still exited 0 — e.g. the file exists but is
		// unreadable, or is a directory of that name. The
		// author's keeps are load-bearing; fail loudly like
		// the AAR proguard.txt path warns loudly, instead of
		// shipping an extension whose kept classes were
		// renamed or removed.
		content, err := os.ReadFile(localRules)
		if err != nil {
			return nil, fmt.Errorf("failed to read %s (the project's own ProGuard keep rules): %w — refusing to run the shrinker without the author's keep rules", localRules, err)
		}
		localRulesContent = string(content)
		// Known Fast-template typos corrected in the gathered
		// rules (the author's file is untouched); the Fast
		// %packageName% placeholder resolves to this project's
		// manifest package, like Fast substituted it.
		if fixed, _ := utils.FixProguardRuleTypos(localRulesContent); fixed != localRulesContent {
			localRulesContent = fixed
		}
		if strings.Contains(localRulesContent, "%packageName%") {
			if pkg := bc.projectManifestPackage(cfg); pkg != "" {
				localRulesContent = strings.ReplaceAll(localRulesContent, "%packageName%", pkg)
			}
		}
		// Backstop for gathers outside a build: a real build
		// already failed fast on a bad local file in
		// runPreCompileChecks, before compiling anything.
		if err := validateProguardRules(localRulesContent, localRules); err != nil {
			return nil, err
		}
		rules = append(rules, "# --- Your rules: src/proguard-rules.pro ---")
		rules = append(rules, localRulesContent)
	}

	// Add collected rules from AARs if collect_rules is enabled.
	// collectedRules keeps the texts (and whether each AAR's classes
	// were merged) for the matches-nothing warning at the end.
	var collectedRules []collectedProguardRules
	if cfg.CollectRules && bc.lib != nil {
		deps, err := bc.extensionDependencies(cfg, false, false, true)
		if err != nil {
			return nil, fmt.Errorf("failed to list extension dependencies for collected ProGuard rules: %w", err)
		}
		// An AAR ships whole when its path is in shippedAars (see
		// the merge loop): its classes never reach the merged jar,
		// so the matches-nothing warning does not apply to its
		// rules — only their rewriting does.
		shipped := make(map[string]bool, len(bc.shippedAars))
		for _, p := range bc.shippedAars {
			shipped[p] = true
		}
		for _, art := range deps {
			// Plain jars carry consumer rules inside themselves
			// (META-INF/proguard/*.pro — Gson, Retrofit and most
			// reflection-heavy libraries ship theirs this way).
			// Only merged scopes: a provided jar's classes are
			// not shrinker input, so its rules would only warn.
			if art.Packaging != "aar" {
				if art.Scope != resolver.ScopeCompile && art.Scope != resolver.ScopeRuntime {
					continue
				}
				texts, err := jarConsumerRules(art.ArtifactFile)
				if err != nil {
					bc.lgr.Warn(fmt.Sprintf("Could not read consumer ProGuard rules from %s (%s): %v — its keep rules will be missing from the shrinker run", art.Coordinate, art.ArtifactFile, err))
					continue
				}
				for _, text := range texts {
					collectedRules = append(collectedRules, collectedProguardRules{
						content: text,
						coord:   art.Coordinate,
						merged:  true,
					})
					rules = append(rules, fmt.Sprintf("# --- Rules from %s (META-INF/proguard) ---", art.Coordinate))
					rules = append(rules, text)
				}
				continue
			}
			// Same layout rule as the manifest merger (C2):
			// remote AARs extract next to the artifact
			// file, local AARs (deps/) under
			// .AIXFY/build/extracted-aars/. The old
			// sibling-directory lookup never found a local
			// AAR's proguard.txt, so the shrinker ran
			// without the library author's own keep rules.
			// A missing extraction is warned about, not
			// skipped silently; a missing proguard.txt is
			// normal (most AARs ship none) and stays silent.
			dir := bc.extractedAarDir(art)
			if dir == "" {
				bc.lgr.Warn(fmt.Sprintf("No extracted AAR found for %s (%s) — its proguard.txt rules (if any) cannot be collected; run `aixfy sync` to re-extract it", art.Coordinate, art.ArtifactFile))
				continue
			}
			ruleTxt := filepath.Join(dir, "proguard.txt")
			if _, err := os.Stat(ruleTxt); err == nil {
				content, err := os.ReadFile(ruleTxt)
				if err != nil {
					bc.lgr.Warn(fmt.Sprintf("Could not read proguard.txt for AAR %s at %s: %v — its keep rules will be missing from the shrinker run", art.Coordinate, ruleTxt, err))
					continue
				}
				collectedRules = append(collectedRules, collectedProguardRules{
					content: string(content),
					coord:   art.Coordinate,
					merged:  (art.Scope == resolver.ScopeCompile || art.Scope == resolver.ScopeRuntime) && !shipped[art.ArtifactFile],
				})
				rules = append(rules, fmt.Sprintf("# --- Rules from %s (proguard.txt) ---", art.Coordinate))
				rules = append(rules, string(content))
			}
		}
	}

	// Manifest-declared components are ALWAYS kept, not only with -m:
	// the app manifest names activities, services, receivers and
	// providers by class name, and ProGuard/R8 cannot rewrite those
	// references. Before this, every AAR-declared component (push
	// receivers, AdActivity, WorkManager services, ...) was renamed
	// or removed as unreachable, so the built app silently lost them.
	manifestClasses, err := bc.getManifestClasses()
	if err != nil {
		// A-P2-3: getManifestClasses fails loudly when the manifest
		// is missing or malformed — but the loud failure belongs to
		// the manifest-class check (validateManifestClasses), which
		// runs before any shrinking in a real build, so a bad
		// manifest can never reach this point there. Rules
		// gathering is also used without a build (tests, tooling),
		// where there is simply nothing to keep: warn once and
		// carry on with no manifest classes instead of failing.
		bc.lgr.Warn(fmt.Sprintf("No manifest components kept in ProGuard/R8 rules: %v", err))
		manifestClasses = nil
	}
	// The @Uses* annotations name manifest components too
	// (activities, services, receivers, providers): keep those
	// classes the same way, or the shrinker renames a class the
	// built app's manifest still names by its original name.
	// Dedup: a class declared in both places gets one rule.
	seenManifestClasses := make(map[string]bool, len(manifestClasses))
	for _, cls := range manifestClasses {
		seenManifestClasses[cls] = true
	}
	for _, cls := range bc.getBuildInfoClasses() {
		if !seenManifestClasses[cls] {
			seenManifestClasses[cls] = true
			manifestClasses = append(manifestClasses, cls)
		}
	}
	if len(manifestClasses) > 0 {
		rules = append(rules, "# Manifest components are always kept: the app manifest names them")
		for _, cls := range manifestClasses {
			rules = append(rules, fmt.Sprintf("-keep class %s { *; }", cls))
		}
	}

	// Shrink safety net: generic keeps for everything reached
	// by name at runtime (JNI, serialization, Parcelable,
	// layout-inflated views, WebView bridges, ServiceLoader
	// providers, serialization field annotations). See
	// shrink_safety.go.
	rules = append(rules, shrinkSafetyRules(artJarPath)...)

	// Relocation already renamed the merged jar's classes, so a rule
	// naming an original class name would match nothing in the
	// shrinker's input. Rewrite the whole final list — local rules,
	// collected AAR rules and generated keeps alike — through the
	// relocation map (see proguard_rewrite.go), and warn loudly
	// about what was rewritten and about rules matching no class
	// in the pre-relocation jar at all. With no relocation the map
	// is nil and the rules pass through byte-identical.
	// R2-B2: this build does no relocation (no in-memory map and
	// no `relocate:` in the config) — a relocation.txt left by an
	// earlier build must not rewrite the rules. Delete it first;
	// relocationForGather's file fallback is only for gathers
	// outside a build.
	if bc.relocation == nil && (cfg == nil || len(cfg.Relocate) == 0) {
		bc.removeStaleRelocationSpec()
	}
	if info := bc.relocationForGather(); info != nil {
		rewritten, changed := rewriteProguardRules(rules, info)
		for _, ch := range changed {
			bc.lgr.Info(fmt.Sprintf("ProGuard rule rewritten for relocation: %q -> %q", ch[0], ch[1]))
		}
		rules = rewritten
		bc.warnProguardRulesMatchingNothing(localRulesContent, collectedRules, info)
	} else if artJarPath != "" {
		// A3-L2: the same matches-nothing check on the
		// non-relocation path, against the merged jar's own
		// classes — a typo'd local/AAR keep rule used to be
		// silently ignored on every normal build, and the
		// shrinkers never warn about a keep that matches
		// nothing. An unreadable jar skips the check: the
		// shrinker fails loudly on it moments later.
		if preClasses, err := listJarClasses(artJarPath); err == nil {
			bc.warnProguardRulesMatchingNothing(localRulesContent, collectedRules, &relocationInfo{preClasses: preClasses})
		}
	}

	// The same rule routinely arrives twice — the author's local
	// file repeating a default, two AARs shipping the same
	// proguard.txt rule — so drop exact duplicates (first wins)
	// and any section left with no rule at all. A duplicate is
	// the same rule twice, so the shrinker is told the same thing
	// either way; the kept file just stops listing it twice.
	// Named at debug level so -v still shows what went.
	deduped, dropped := deduplicateProguardRules(rules)
	for _, d := range dropped {
		bc.lgr.Dbg(fmt.Sprintf("Dropped duplicate ProGuard rule %q — already present above", d))
	}
	return deduped, nil
}
