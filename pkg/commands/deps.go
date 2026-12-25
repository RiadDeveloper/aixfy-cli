package commands

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"aixfy/pkg/config"
	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

type SyncMetadata struct {
	Dependencies         []string `json:"dependencies"`
	SharedDeps           []string `json:"shared_deps"`
	ProvidedDependencies []string `json:"provided_dependencies"`
	CompileTime          []string `json:"compile_time"`
	Overrides            []string `json:"overrides"`
	Excludes             []string `json:"excludes"`
	KotlinEnabled        bool     `json:"kotlin_enabled"`
	KotlinVersion        string   `json:"kotlin_version"`
	XtendEnabled         bool     `json:"xtend_enabled"`
	Resolver             string   `json:"resolver"`
	// YmlResolver is the resolver aixfy.yml actually sets (B4-L1):
	// Resolver above is the EFFECTIVE resolver of the last sync,
	// including a CLI --maven/--gradle flag, so comparing the yml
	// value against it warns "resolver changed" on every `aixfy
	// ide` run after any flagged sync. The drift check compares
	// the yml value against this field instead. Empty in metadata
	// written before this field existed; readers fall back to
	// Resolver then.
	YmlResolver  string   `json:"yml_resolver,omitempty"`
	Repositories []string `json:"repositories"`
}

// slicesEqual compares two string lists as sets: order and duplicates
// do not matter, so reordering `dependencies:` in aixfy.yml alone
// must not trigger a re-sync.
func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, v := range a {
		counts[v]++
	}
	for _, v := range b {
		counts[v]--
		if counts[v] < 0 {
			return false
		}
	}
	return true
}

// errGradleJarUnavailable is returned when the bundled Gradle launcher jar
// cannot be used — typically because a fresh clone only has the Git LFS
// pointer (134 bytes) instead of the real 143 MB jar. Callers fall back to
// the built-in Maven in that case instead of failing the sync.
var errGradleJarUnavailable = errors.New("gradle launcher jar is unavailable")

// isLFSpointerFile reports whether path looks like a Git LFS pointer file
// (a small text file starting with the LFS spec version line).
func isLFSpointerFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 64)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.ErrUnexpectedEOF {
		return false
	}
	return strings.HasPrefix(string(head[:n]), "version https://git-lfs.github.com/spec/v1")
}

// isValidJarFile reports whether path is a readable ZIP archive
// whose entries are intact. Opening the central directory alone
// (the old check) passes a jar whose entry data is truncated: the
// central directory says how big each entry is, but nothing
// verified the bytes are actually there. So every entry is checked
// too: DataOffset reads its local header and fails unless the
// PK\x03\x04 signature is present at the recorded offset, and the
// declared compressed size must fit inside the file. That catches
// truncated/torn entries without decompressing anything: a
// multi-MB jar is validated by reading only its headers. Entry
// *contents* are still not verified — that needs a CRC pass over
// the decompressed data — so corruption inside an entry is caught
// later, when the entry is actually read. isDeepValidJarFile below
// does that CRC pass, for the checks that need it (doctor).
func isValidJarFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	size := fi.Size()
	r, err := zip.NewReader(f, size)
	if err != nil {
		return false
	}
	for _, fh := range r.File {
		dataOff, err := fh.DataOffset()
		if err != nil {
			return false
		}
		// The declared compressed bytes must actually be in the file.
		if dataOff > size || uint64(size-dataOff) < fh.CompressedSize64 {
			return false
		}
	}
	return true
}

// isDeepValidJarFile reports whether path is a readable ZIP archive
// whose entry *contents* verify: every entry is decompressed and
// its CRC checked (C8R11-01). isValidJarFile above only reads
// headers and bounds, so a jar whose entry bytes were corrupted in
// place — same file size, central directory and local headers
// intact — passes it, and installed with exit 0 while doctor
// reported a clean bill of health. A valid empty zip (no entries)
// still passes: there is nothing to verify, and a legal jar shape
// must not be refused. Reading every entry costs a full
// decompression pass over the jar, so this is used for doctor's
// jar checks (and the installers' --from-dir gate) only — not for
// sync-time availability probes, which only need the shallow check.
func isDeepValidJarFile(path string) bool {
	if !isValidJarFile(path) {
		return false
	}
	r, err := zip.OpenReader(path)
	if err != nil {
		return false
	}
	defer r.Close()
	for _, f := range r.File {
		rc, err := f.Open()
		if err != nil {
			return false
		}
		// Reading to EOF verifies the entry's CRC (a mismatch or
		// a broken deflate stream fails the read).
		if _, err := io.Copy(io.Discard, rc); err != nil {
			rc.Close()
			return false
		}
		if err := rc.Close(); err != nil {
			return false
		}
	}
	return true
}

type DepsCommand struct {
	fs  *services.FileService
	lgr *services.Logger
	lib *services.LibService
	// checkJarOnce memoizes the category-check jar resolution for
	// one command run: the three editor-file writers (ensure,
	// IntelliJ index, Eclipse classpath) used to resolve — and
	// warn — separately, so one missing jar warned three times.
	checkJarResolved bool
	checkJarPath     string
	checkJarFailed   bool
	// stripWarned memoizes the stale-wiring warnings for one
	// command run: the strip helper is called from overlapping
	// paths (ide, ensureEditorFiles, update*), and a malformed
	// file would otherwise warn once per call for the same file.
	stripWarned map[string]bool
	// warned is the set of warning texts this command has
	// already logged (see warnOnce): the stdlib collapse is
	// recomputed by the editor-lists step and again by
	// refreshIDEFiles, so the same skew would otherwise warn
	// twice in one sync. A build shares its own set here (see
	// build.go) so the sync and build phases warn once between
	// them, not once each.
	warned map[string]bool
	// logSink, when set, captures warn/info lines instead of
	// printing them: the build's overlapped IDE refresh runs on
	// a clone with a sink, and the build replays the lines in
	// order at join (see ide_overlap.go). Nil prints normally.
	logSink func(level, msg string)
	// deferredIDE is the overlapped IDE refresh starter the
	// sync prepared when SyncOptions.DeferIDERefresh was set:
	// the build calls it after the sync returns and joins the
	// job before packaging. Nil when nothing was deferred.
	deferredIDE func() *ideRefreshJob
}

// resolveCategoryCheckJar resolves tools/aixfy-category-check.jar
// once per command run, warning once on failure. The boolean
// reports whether the jar failed verification (or is missing) with
// a lib that could have verified it: the caller must then not
// wire it — and must strip any stale wiring pointing at it, or
// the editors keep executing a jar the tool just refused. A nil
// lib means no verification was attempted (tests): nothing to
// strip.
func (dc *DepsCommand) resolveCategoryCheckJar() (string, bool) {
	if dc.checkJarResolved {
		return dc.checkJarPath, dc.checkJarFailed
	}
	dc.checkJarResolved = true
	dc.checkJarPath = categoryCheckJar(dc.lib, dc.warn)
	dc.checkJarFailed = dc.checkJarPath == "" && dc.lib != nil
	return dc.checkJarPath, dc.checkJarFailed
}

// stripStaleCheckJarWiring removes the category-check entries
// from BOTH editor annotation-processing files (.factorypath and
// .idea/compiler.xml) when the check jar failed verification.
// It is the one place that strips stale wiring, and every command
// that writes editor files calls it — `aixfy ide` for ANY --ide
// value (including vscode-only, which never calls
// ensureEditorFiles), `aixfy sync`, and `aixfy migrate` (which
// never calls the update* functions). A refused jar must not
// keep running in an editor the command did not regenerate
// (B-R1). It no-ops when the jar resolves fine. Each file it
// cleans is warned about loudly, naming the fix.
func (dc *DepsCommand) stripStaleCheckJarWiring() {
	_, checkFailed := dc.resolveCategoryCheckJar()
	if !checkFailed {
		return
	}
	if dc.stripStaleFactorypathWiring() {
		dc.warnStripOnce("Removed the stale category-check wiring from .factorypath: the check jar failed verification — run `aixfy ide` again once the jar is restored.")
	}
	if stripCategoryCheckFromCompilerXml(filepath.Join(dc.fs.Cwd, ".idea"), func(msg string) {
		dc.warnStripOnce(msg)
	}) {
		dc.warnStripOnce("Removed the stale category-check wiring from .idea/compiler.xml: the check jar failed verification — run `aixfy ide` again once the jar is restored.")
	}
}

// stripStaleFactorypathWiring removes the category-check entries
// from an existing .factorypath, keeping every other processor.
// It reports whether the file changed. A malformed file, or a
// file that cannot be written back, is warned about loudly —
// like stripCategoryCheckFromCompilerXml on the IntelliJ side —
// instead of silently leaving the stale wiring in place (B-R2):
// the caller treats "false" as "nothing to do", so silence here
// used to mean a refused jar kept running with no word to the
// user at all.
func (dc *DepsCommand) stripStaleFactorypathWiring() bool {
	fpPath := filepath.Join(dc.fs.Cwd, ".factorypath")
	existing, err := os.ReadFile(fpPath)
	if err != nil {
		return false
	}
	stripped, err := mergeFactorypath(existing, "")
	if err != nil {
		dc.warnStripOnce(fmt.Sprintf("Could not clean the stale category-check wiring from .factorypath (%v) — leaving the file unchanged; remove the category-check entry by hand.", err))
		return false
	}
	if stripped == nil || bytes.Equal(stripped, existing) {
		return false
	}
	if err := os.WriteFile(fpPath, stripped, 0644); err != nil {
		dc.warnStripOnce(fmt.Sprintf("Could not write .factorypath (%v) — the stale category-check wiring is still in place; remove the category-check entry by hand.", err))
		return false
	}
	return true
}

// warnStripOnce warns about stale-wiring cleanup once per command
// run: the strip helper runs from overlapping paths (ide,
// ensureEditorFiles, update*), so without this a malformed file
// warns once per call for the same problem. The message itself is
// the key — the same file fails the same way every time.
func (dc *DepsCommand) warnStripOnce(msg string) {
	if dc.stripWarned == nil {
		dc.stripWarned = make(map[string]bool)
	}
	if dc.stripWarned[msg] {
		return
	}
	dc.stripWarned[msg] = true
	dc.warn(msg)
}

func (dc *DepsCommand) warn(msg string) {
	if dc.logSink != nil {
		dc.logSink("warn", msg)
		return
	}
	if dc.lgr != nil {
		dc.lgr.Warn(msg)
	}
}

// info is warn's info-level twin, honouring the same capture
// sink (the overlapped IDE refresh's stale-library removal
// note is an info line).
func (dc *DepsCommand) info(msg string) {
	if dc.logSink != nil {
		dc.logSink("info", msg)
		return
	}
	if dc.lgr != nil {
		dc.lgr.Info(msg)
	}
}

// warnOnce logs a warning at most once per command run, keyed by
// its exact text (A3-L4) — the same shape as BuildCommand.warnOnce.
// The stdlib collapse (F6) is recomputed by the editor-lists step
// and again inside refreshIDEFiles, so one sync with a stdlib
// skew warned twice with identical text; identical text is the
// same fact, so later copies are dropped.
func (dc *DepsCommand) warnOnce(msg string) {
	if dc.warned == nil {
		dc.warned = make(map[string]bool)
	}
	if dc.warned[msg] {
		return
	}
	dc.warned[msg] = true
	dc.warn(msg)
}

func NewDepsCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *DepsCommand {
	return &DepsCommand{
		fs:  fs,
		lgr: lgr,
		lib: lib,
	}
}

// SyncOptions carries the cache/merge flags of `aixfy sync` (gap 31):
// the Fast-inspired spellings, in aixfy's own cobra form. The plain
// RunSync wrapper below passes an empty SyncOptions, so every existing
// caller (sync build, test, deps outdated) keeps the old behaviour.
type SyncOptions struct {
	// Self resolves only the tool's own jars (android.jar, the
	// resolvers, the compilers) and works outside any project, with
	// no aixfy.yml. Without it, sync outside a project fails loudly
	// naming the missing aixfy.yml — the same failure Fast reports
	// for a missing fast.yml.
	Self bool
	// Manifest merges src/AndroidManifest.xml with the dependency
	// manifests at sync time, writing the same merged file the
	// build would write (.AIXFY/build/files/AndroidManifest.xml).
	Manifest bool
	// DelRemote removes the project's remote dependencies from the
	// resolver cache (the per-project ExtensionDepsBox). It deletes
	// nothing else and does not re-download: the next plain sync
	// fetches them again. A terminal operation — no sync runs after it.
	DelRemote bool
	// DelLocal removes the project's locally parsed AARs from the
	// cache: the extracted copies under .AIXFY/build/extracted-aars/.
	// The original AAR files in deps/ are never touched. A terminal
	// operation — no sync runs after it.
	DelLocal bool
	// NoSources skips downloading -sources.jar artifacts while
	// resolving (Gradle path and the Maven dev-deps path). Sources
	// already on disk stay attached in the editor files.
	NoSources bool
	// SkipLocalDepsCheck skips the deps/-vs-aixfy.yml check (C4)
	// in RunSyncWithOptions. The build runs the same check up
	// front before deciding a sync is needed, so its own sync
	// would otherwise warn about the same unlisted files twice
	// in one run. A standalone `aixfy sync` never sets this.
	SkipLocalDepsCheck bool
	// LockHeld says the build lock is already held by the caller
	// (B2-L1): `aixfy build` and `aixfy test` run their internal
	// sync under the lock they took, so RunSyncWithOptions must
	// not take it again — the lock file is not re-entrant, and a
	// second acquire would fail as if another build were
	// running. Standalone sync paths leave this false and take
	// the lock themselves.
	LockHeld bool
	// DeferIDERefresh makes the sync prepare the IDE refresh
	// for overlapped execution instead of running it serially:
	// every dependency list is still resolved (and every AAR
	// extracted) inside the sync, but the editor-file writers
	// are handed to the caller as dc.deferredIDE, to start and
	// join itself. Only the build sets this — editor files do
	// not feed the .aix, so they overlap the compile; a plain
	// `aixfy sync` refreshes serially, as before.
	DeferIDERefresh bool
}

// gradleEmbeddedMode reports whether the Gradle resolver must run
// Gradle in-process (Tooling API embedded mode, launcher
// --embedded) instead of spawning a Gradle daemon: on Android the
// daemon spawns <java.home>/bin/java, a files-dir binary Android
// refuses to exec, and no exec-able JDK home exists for it on the
// phone — so Gradle runs inside the launcher JVM the jvm-runner
// already started, with no second java exec at all. The app
// environment (AIXFY_TERMUX_ENV=1) selects it too, so the phone
// path is exercisable on a desktop by setting that one variable.
// Desktop outside the app keeps the daemon path unchanged.
// goos/appEnv are parameters so the decision is unit-testable.
func gradleEmbeddedMode(goos string, appEnv bool) bool {
	return goos == "android" || appEnv
}

// gradleUserHomeDir is the Gradle user home for a resolution
// run. Embedded mode gets its OWN home
// (~/.aixfy-gradle-embedded), never the daemon's
// ~/.aixfy-gradle: an idle desktop daemon holds the journal
// cache lock in its home, and an embedded run sharing that home
// timed out after 60s with LockTimeoutException (proven in the
// sandbox 2026-12-17). On the phone only the embedded home ever
// exists, so nothing is duplicated there; the distribution
// extracts into it on first real-dependency sync.
func gradleUserHomeDir(userHome string, embedded bool) string {
	if embedded {
		return filepath.Join(userHome, ".aixfy-gradle-embedded")
	}
	return filepath.Join(userHome, ".aixfy-gradle")
}

// gradleEmbeddedHeap is the heap for the launcher JVM in embedded
// mode: there is no daemon JVM to size, so the Go side puts the
// -Xmx on the launcher command line itself. Same knob and same
// default as the daemon heap (AIXFY_GRADLE_MAX_HEAP, else 2g) and
// the same plain-size validation, so a typo can never smuggle
// extra JVM flags in; an invalid value reports ok=false and the
// caller warns and uses 2g, exactly like the launcher does for
// the daemon.
func gradleEmbeddedHeap(raw string) (heap string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "2g", true
	}
	if !regexp.MustCompile(`^\d+[gGmM]$`).MatchString(raw) {
		return "2g", false
	}
	return raw, true
}

func (dc *DepsCommand) RunSync(onlyDev, onlyProject, force, useGradle, useMaven bool) int {
	return dc.RunSyncWithOptions(onlyDev, onlyProject, force, useGradle, useMaven, SyncOptions{})
}

// anyScopeToFetch reports whether a scope-keyed fetch map holds any
// coordinate at all, in any scope. The fetch gate used to check only
// ScopeCompile, so provided-scope entries never triggered a fetch.
func anyScopeToFetch(m map[resolver.Scope][]string) bool {
	for _, coords := range m {
		if len(coords) > 0 {
			return true
		}
	}
	return false
}

// dropCoord removes one coordinate from a list, if present.
func dropCoord(coords []string, drop string) []string {
	out := coords[:0]
	for _, c := range coords {
		if c != drop {
			out = append(out, c)
		}
	}
	return out
}

// bundledToolchainFetchCoords returns the bundled-toolchain
// coordinates queued in the dev-deps fetch lists, sorted and
// deduped: the own jars (processor, desugar), R8, ProGuard, the
// Xtend compiler, the AI2 runtime/annotations pair, and the
// Kotlin compiler/kapt/stdlib/reflect at the BUNDLED default
// version. A coordinate at any other version (a user-pinned
// Kotlin, a previously cached artifact) is not bundled toolchain
// and is left alone. See the gate in RunSyncWithOptions.
func bundledToolchainFetchCoords(ai2ProvidedToFetch, toolsToFetch map[resolver.Scope][]string) []string {
	toolchain := map[string]bool{
		services.AIXFYApCoord:   true,
		services.R8Coord:        true,
		services.PgCoord:        true,
		services.DesugarCoord:   true,
		services.XtendCoreCoord: true,
		"io.github.RiadDeveloper.AIXFY:runtime:" + utils.Ai2RuntimeVersion:                            true,
		"io.github.RiadDeveloper.AIXFY:annotations:" + utils.Ai2AnnotationVersion:                     true,
		services.KotlinGroupId + ":kotlin-compiler-embeddable:" + utils.DefaultKtVersion:              true,
		services.KotlinGroupId + ":kotlin-annotation-processing-embeddable:" + utils.DefaultKtVersion: true,
		"org.jetbrains.kotlin:kotlin-stdlib:" + utils.DefaultKtVersion:                                true,
		services.KotlinGroupId + ":kotlin-reflect:" + utils.DefaultKtVersion:                          true,
	}
	seen := make(map[string]bool)
	var missing []string
	for _, fetch := range []map[resolver.Scope][]string{ai2ProvidedToFetch, toolsToFetch} {
		for _, coords := range fetch {
			for _, coord := range coords {
				if toolchain[coord] && !seen[coord] {
					seen[coord] = true
					missing = append(missing, coord)
				}
			}
		}
	}
	sort.Strings(missing)
	return missing
}

func (dc *DepsCommand) RunSyncWithOptions(onlyDev, onlyProject, force, useGradle, useMaven bool, opts SyncOptions) int {
	dc.lgr.StartTaskWhy("Preparing sync", "checking which libraries are missing")

	// --dev-deps and --project-deps together sync nothing (P1-02):
	// every gate on both sides is false in that combination, yet
	// the run still printed "Sync complete." and exited 0. Reject
	// the combination loudly instead of silently doing nothing.
	if onlyDev && onlyProject {
		dc.lgr.StopTask(false)
		dc.lgr.Err("--dev-deps and --project-deps together sync nothing: drop one of them (or run a plain `aixfy sync` for both)")
		return 1
	}
	// --gradle and --maven together (P2-04, resolver half): Gradle
	// used to win silently wherever the choice was an if/else.
	// Reject the combination loudly instead.
	if useGradle && useMaven {
		dc.lgr.StopTask(false)
		dc.lgr.Err("--gradle and --maven cannot be combined: pick one resolver")
		return 1
	}

	// Tell the resolver the JDK version before it parses any POM
	// (probing allowed here — a sync is about to spawn JVMs
	// anyway): otherwise every <jdk> profile warns "no JDK
	// version known" whenever the env/probe chain comes up empty,
	// which on the phone is always.
	publishKnownJDKVersion(dc.fs, dc.lgr, true)

	cfg, err := config.LoadConfig(dc.fs.ConfigFile())
	if err != nil {
		// A config that exists but does not parse is always a loud
		// failure — --self is not a way past a broken aixfy.yml.
		if _, statErr := os.Stat(dc.fs.ConfigFile()); statErr == nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err("Invalid aixfy.yml: " + err.Error())
			return 1
		}
		// No config file at all: outside a project. Only --self
		// may run here, syncing just the tool's own jars.
		if !opts.Self {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("aixfy.yml is missing at %s: run `aixfy sync` inside an extension project, or pass --self to sync only the tool's own jars (no project needed)", dc.fs.ConfigFile()))
			return 1
		}
		dc.lgr.Warn("Not in an AIXFY project. Syncing only the tool's own jars (--self).")
		cfg = nil
	}

	// Outside a project (--self is the only way to get here) the
	// only thing a sync can do is fetch the tool's own jars:
	// --project-deps needs a project, so combining it with --self
	// here syncs nothing yet used to print "Sync complete." and
	// exit 0 (P1-01, same class as the fixed --dev-deps +
	// --project-deps hole). Inside a project the combination is
	// fine — the project section runs — so the rejection is
	// scoped to the no-project case.
	if cfg == nil && onlyProject {
		dc.lgr.StopTask(false)
		dc.lgr.Err("--self and --project-deps contradict each other outside a project: --self syncs only the tool's own jars, --project-deps needs a project — run inside an extension project, or drop --project-deps")
		return 1
	}
	// Same shape (P2-02): --manifest merges the project's
	// manifests, so outside a project there is nothing to merge
	// and the flag used to be silently dropped by the early
	// return below. Reject it the way --del-remote/--del-local
	// already are.
	if cfg == nil && opts.Manifest {
		dc.lgr.StopTask(false)
		dc.lgr.Err("--self and --manifest contradict each other outside a project: --manifest merges this project's manifests — run inside an extension project, or drop --manifest")
		return 1
	}
	if cfg != nil {
		dc.fs.SetJavaHome(cfg.JavaHome)
		// Fail fast on a bad `java_home` instead of silently falling
		// back to the system JDK and building with the wrong one.
		if _, err := dc.fs.JavaHomeDir(); err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(dc.fs.JavaHomeErrorText(err))
			return 1
		}
	}

	// B2-L1: serialize with a running build/clean/test of this
	// project. A sync writes the same per-project state a locked
	// build reads — the ExtensionDepsBox, last_sync.json, IDE
	// files, re-extracted AARs — and the box index's own merge
	// lock does not cover the files (a concurrent `deps clean`
	// could delete a store jar mid-copy, a re-extraction could
	// pull an AAR out from under a build). The build's and test's
	// internal syncs already run under their lock (opts.LockHeld),
	// so only the standalone paths take it here. Outside a
	// project (--self, cfg == nil) there is no project state to
	// protect, so no lock is taken — taking one would also create
	// a stray .AIXFY dir in the cwd.
	if cfg != nil && !opts.LockHeld {
		unlock, err := acquireBuildLock(dc.fs)
		if err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(err.Error())
			return 1
		}
		defer unlock()
	}

	// Android: Gradle runs in-process. The Gradle daemon spawns
	// <java.home>/bin/java, and on the phone that is the bundled
	// JDK's files-dir binary, which Android refuses to exec (the
	// same EACCES the JVM runner exists to avoid), and there is no
	// exec-able JDK home to point a daemon at. So in the app
	// environment the launcher runs Gradle embedded in its own
	// JVM (gradleEmbeddedMode) — no second java exec, no Maven
	// fallback, the same resolution as desktop. An explicit
	// --gradle and a `resolver: gradle` in aixfy.yml both take
	// that path on the phone exactly as on desktop.

	// The cache-clearing flags are terminal: deleting the cache and
	// then syncing would immediately re-download everything that
	// was just deleted. They need a project (the cache they clear
	// is the project's), so --self outside a project cannot combine
	// with them.
	if opts.DelRemote || opts.DelLocal {
		if cfg == nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err("--del-remote and --del-local clear the current project's cache — run them inside an extension project, not with --self outside one")
			return 1
		}
		// P2-02: the delete returns before --force, --dev-deps /
		// --project-deps, --manifest, --no-sources, --self and the
		// resolver choice are ever consulted, so combining them
		// used to silently discard the user's intent.
		if conflicts := delTerminalConflicts(onlyDev, onlyProject, force, useGradle, useMaven, opts); len(conflicts) > 0 {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("--del-remote/--del-local cannot be combined with %s: the delete runs alone and the other flags would be silently ignored", strings.Join(conflicts, ", ")))
			return 1
		}
		if opts.DelRemote {
			if code := dc.deleteRemoteDeps(cfg); code != 0 {
				dc.lgr.StopTask(false)
				return code
			}
		}
		if opts.DelLocal {
			if code := dc.deleteLocalAars(cfg); code != 0 {
				dc.lgr.StopTask(false)
				return code
			}
		}
		dc.lgr.StopTask(true)
		return 0
	}
	// (A-IMP-2: the java_home validation above is the only one —
	// the old second copy here ran the same check again, and
	// nothing between the two could change the result.)
	// B4-L1: capture the yml resolver BEFORE the flag mutation
	// below overwrites it — saveSyncMetadata records the effective
	// resolver in Resolver, and the yml value alongside it in
	// YmlResolver, so the drift check can compare like with like.
	ymlResolver := ""
	if cfg != nil {
		ymlResolver = cfg.Resolver
	}
	if cfg != nil {
		if useGradle {
			cfg.Resolver = "gradle"
		} else if useMaven {
			cfg.Resolver = "maven"
		}
	}

	// Inside a project, plain --self means the tool's own jars only
	// (dev-deps): the in-project path never consulted opts.Self, so
	// a --self run synced the project dependencies too,
	// contradicting its own help text (P1-01). --self --project-deps
	// keeps its blessed meaning (the project section runs) and
	// --self --dev-deps is already dev-only, so only plain --self
	// is scoped here — it behaves exactly like --dev-deps.
	if cfg != nil && opts.Self && !onlyDev && !onlyProject {
		onlyDev = true
	}

	// NOTE (P1-14): --force used to clear the caches up front, so a
	// failed sync destroyed the previously-good cache. Caches are
	// now pruned to the freshly resolved set only AFTER a successful
	// sync (see the Retain calls below); a failed sync leaves the
	// old cache untouched.

	ktVer := utils.DefaultKtVersion
	if cfg != nil && cfg.Kotlin.CompilerVersion != "" {
		ktVer = cfg.Kotlin.CompilerVersion
	}

	// Dev coordinates
	ai2RuntimeCoord := "io.github.RiadDeveloper.AIXFY:runtime:" + utils.Ai2RuntimeVersion
	ai2AnnotationCoord := "io.github.RiadDeveloper.AIXFY:annotations:" + utils.Ai2AnnotationVersion

	toolsCoord := []string{
		services.AIXFYApCoord,
		services.R8Coord,
		services.PgCoord,
		services.DesugarCoord,
	}
	if cfg != nil && cfg.Kotlin.Enabled && !dc.lib.HasLocalKotlin(ktVer) {
		toolsCoord = append(toolsCoord,
			services.KotlinGroupId+":kotlin-compiler-embeddable:"+ktVer,
			services.KotlinGroupId+":kotlin-annotation-processing-embeddable:"+ktVer,
		)
	}
	// Same for Xtend: without local tools the compiler has to come
	// from the resolver, so it joins the dev coordinates. The
	// bundled AixfyXtend driver jar counts as local: with it
	// present there is nothing to fetch.
	if cfg != nil && cfg.Xtend {
		if _, err := dc.lib.AixfyXtendJar(); err != nil {
			toolsCoord = append(toolsCoord, services.XtendCoreCoord)
		}
	}

	// Scan missing files to fetch
	ai2ProvidedToFetch := make(map[resolver.Scope][]string)
	toolsToFetch := make(map[resolver.Scope][]string)

	providedList, err := dc.lib.ProvidedDependencies(nil)
	if err != nil {
		dc.lgr.StopTask(false)
		dc.lgr.Err(fmt.Sprintf("Failed to resolve provided dependencies: %v", err))
		return 1
	}
	buildList, err := dc.lib.BuildLibArtifacts()
	if err != nil {
		dc.lgr.StopTask(false)
		dc.lgr.Err(fmt.Sprintf("Failed to list build libraries: %v", err))
		return 1
	}

	hasLocalTools := false
	if _, err1 := dc.lib.ProcessorJar(); err1 == nil {
		if _, err2 := dc.lib.DesugarJar(); err2 == nil {
			hasLocalTools = true
		}
	}

	if !hasLocalTools {
		// A bundled own jar that exists but fails its manifest
		// check must fail loudly here with the verification
		// error. Falling through to the fetch path hides the
		// tamper behind a confusing Maven 404 (the runtime
		// coordinate is not published), and the build then dies
		// far from the cause. A genuinely missing jar still
		// falls through to fetching.
		for _, jarName := range []string{"aixfy-processor.jar", "aixfy-desugar.jar"} {
			if _, statErr := dc.fs.ResolveFilePath("tools", jarName); statErr == nil {
				var resolveErr error
				if jarName == "aixfy-processor.jar" {
					_, resolveErr = dc.lib.ProcessorJar()
				} else {
					_, resolveErr = dc.lib.DesugarJar()
				}
				if resolveErr != nil {
					dc.lgr.StopTask(false)
					dc.lgr.Err(fmt.Sprintf("Failed to sync provided dev deps: %v", resolveErr))
					return 1
				}
			}
		}
	}

	if !hasLocalTools {
		hasRuntime := false
		for _, art := range providedList {
			if art.Coordinate == ai2RuntimeCoord {
				hasRuntime = true
				break
			}
		}
		if !hasRuntime {
			ai2ProvidedToFetch[resolver.ScopeCompile] = append(ai2ProvidedToFetch[resolver.ScopeCompile], ai2RuntimeCoord)
		}

		hasAnnotation := false
		for _, art := range providedList {
			if art.Coordinate == ai2AnnotationCoord {
				hasAnnotation = true
				break
			}
		}
		if !hasAnnotation {
			ai2ProvidedToFetch[resolver.ScopeCompile] = append(ai2ProvidedToFetch[resolver.ScopeCompile], ai2AnnotationCoord)
		}

		for _, coord := range toolsCoord {
			found := false
			for _, art := range buildList {
				if art.Coordinate == coord {
					found = true
					break
				}
			}
			if !found {
				toolsToFetch[resolver.ScopeCompile] = append(toolsToFetch[resolver.ScopeCompile], coord)
			}
		}
	}

	// Verify existing cached files on disk. This used to live
	// inside the !hasLocalTools block above, so on any install
	// with local tools (the normal case) a box-referenced jar
	// that was deleted — `deps clean` pruning a file whose box
	// path had gone stale is the proven case (M-1) — was never
	// noticed: the sync reported success and the next build
	// failed on the missing file instead. The check runs always
	// now: a missing file is queued for fetch under its recorded
	// scope, and the fetch gate below fires on it. The tool's own
	// coordinates are skipped — they are not published Maven
	// artifacts, so a missing one must fail loudly at the jar
	// resolution that needs it (a Maven 404 here would hide a
	// broken local tree), and the local tree is their source
	// anyway when hasLocalTools is true.
	for _, art := range providedList {
		if _, err := os.Stat(art.ArtifactFile); os.IsNotExist(err) && art.Coordinate != "" {
			if !strings.Contains(art.Coordinate, ":") {
				continue
			}
			if art.Coordinate == ai2RuntimeCoord || art.Coordinate == ai2AnnotationCoord {
				continue
			}
			ai2ProvidedToFetch[art.Scope] = append(ai2ProvidedToFetch[art.Scope], art.Coordinate)
		}
	}
	for _, art := range buildList {
		if _, err := os.Stat(art.ArtifactFile); os.IsNotExist(err) && art.Coordinate != "" {
			if !strings.Contains(art.Coordinate, ":") {
				continue
			}
			if art.Coordinate == services.AIXFYApCoord || art.Coordinate == services.DesugarCoord {
				continue
			}
			toolsToFetch[art.Scope] = append(toolsToFetch[art.Scope], art.Coordinate)
		}
	}

	// Ensure R8/D8 dependency is synced if local tools are not used.
	// d8.jar lives under optimizers/r8/ in the new layout (tools/
	// in the old one); ResolveFilePath translates the new name to
	// the old one, so the optimizers/ lookup covers both, and the
	// tools/ lookup is the fallback for an old tree whose shape
	// the translation misses. A tools/-only lookup used to be here,
	// which resolved to nothing on a new-layout install, so every
	// fresh install re-downloaded com.android.tools:r8 from Maven
	// even though d8.jar is bundled.
	hasLocalR8 := false
	if _, err := dc.fs.ResolveFilePath("optimizers", "r8", "d8.jar"); err == nil {
		hasLocalR8 = true
	} else if _, err := dc.fs.ResolveFilePath("optimizers", "r8", "r8.jar"); err == nil {
		hasLocalR8 = true
	} else if _, err := dc.fs.ResolveFilePath("tools", "d8.jar"); err == nil {
		hasLocalR8 = true
	} else if _, err := dc.fs.ResolveFilePath("tools", "r8.jar"); err == nil {
		hasLocalR8 = true
	}

	if !hasLocalR8 {
		r8Coord := services.R8Coord
		found := false
		var r8Art *resolver.Artifact
		for i := range buildList {
			if buildList[i].Coordinate == r8Coord {
				found = true
				r8Art = &buildList[i]
				break
			}
		}
		if !found {
			toolsToFetch[resolver.ScopeCompile] = append(toolsToFetch[resolver.ScopeCompile], r8Coord)
		} else if r8Art != nil {
			if _, err := os.Stat(r8Art.ArtifactFile); os.IsNotExist(err) {
				toolsToFetch[resolver.ScopeCompile] = append(toolsToFetch[resolver.ScopeCompile], r8Coord)
			}
		}
	}

	// Kotlin compiler, kapt, stdlib and reflect are synced whenever
	// Kotlin is enabled, whether or not the own tool jars are local
	// (see ensureKotlinDevDeps).
	dc.ensureKotlinDevDeps(cfg, ktVer, buildList, providedList, ai2ProvidedToFetch, toolsToFetch)

	// Same deal for Xtend: with `xtend: true` the build needs the
	// Xtend batch compiler, a build tool like kotlinc — fetch it
	// into the build-libs box. (The two small runtime libraries
	// are project dependencies instead; they sync with the
	// project deps below, not here.) The bundled AixfyXtend
	// driver jar counts as local: with it present there is
	// nothing to fetch (see ensureXtendDevDeps). The fetch runs
	// whether or not the own tool jars are local (NEW-10).
	dc.ensureXtendDevDeps(cfg, buildList, toolsToFetch)

	// Zero-download fresh setup (2026-12-14): a plain sync/build
	// must never silently download the bundled toolchain. On a
	// correct install the fetch lists above hold no toolchain
	// coordinate at all; one appearing there means a bundled jar
	// is missing — a broken or partial install — and the old
	// behaviour fetched hundreds of MB from Maven instead of
	// saying so. Fail loudly with the reinstall fix, before any
	// download starts. The explicit repair paths keep fetching:
	// `aixfy sync --self` (the tool's own jars, asked for by
	// name) and a standalone `aixfy sync --dev-deps` (onlyDev
	// without the build lock — the build's internal auto-sync
	// always runs under its lock, so it can never pose as the
	// explicit command). A Kotlin version the user pinned away
	// from the bundled default is a real requested dependency,
	// not the bundled toolchain, so its coordinates are not in
	// the gated set (see bundledToolchainFetchCoords); previously
	// cached non-toolchain artifacts whose store file vanished
	// likewise re-fetch as before.
	explicitDevSync := opts.Self || (onlyDev && !opts.LockHeld)
	if !onlyProject && !explicitDevSync {
		queued := bundledToolchainFetchCoords(ai2ProvidedToFetch, toolsToFetch)
		missing := append([]string(nil), queued...)
		// The !hasLocalTools scan queues every tool coordinate
		// when the processor/desugar jar is gone, including ones
		// whose bundled jar is present — do not name those as
		// missing in the error below.
		if hasLocalR8 {
			missing = dropCoord(missing, services.R8Coord)
		}
		if _, err := dc.fs.ResolveFilePath("optimizers", "proguard", "proguard-7.10.0.jar"); err == nil {
			missing = dropCoord(missing, services.PgCoord)
		}
		if len(missing) == 0 {
			missing = queued
		}
		if len(queued) > 0 {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("Aixfy install is incomplete: bundled tool jar(s) are missing (%s). A plain sync/build does not download the toolchain — reinstall Aixfy, or run `aixfy sync --self` inside the project to fetch the tool's own jars explicitly. Nothing was downloaded.", strings.Join(missing, ", ")))
			return 1
		}
	}

	dc.lgr.StopTask(true)

	// Fetch dev dependencies. The gate must count EVERY scope, not
	// just ScopeCompile: a missing provided jar is recorded under
	// ScopeProvided (see the verify loop above), so the old
	// ScopeCompile-only gate never fired for it — the sync reported
	// success and the build then failed on the missing jar.
	if !onlyProject && (anyScopeToFetch(ai2ProvidedToFetch) || anyScopeToFetch(toolsToFetch)) {
		dc.lgr.StartTaskWhy("Tool libraries", "downloading the libraries Aixfy itself builds with")

		var userRepos []string
		if cfg != nil {
			userRepos = cfg.Repositories
		}
		res := resolver.NewArtifactResolver(userRepos)
		wireResolverWarn(res, dc.lgr)
		// A forced sync re-probes sources jars a previous sync
		// recorded as absent (item 9); a plain sync trusts the
		// record and never pays the round-trips again.
		res.IgnoreMissingSourcesMarkers = force
		defer res.CloseHttpConn()

		// Dev/tool dependencies never fetch -sources.jars:
		// sources feed only the editor's source attachment for
		// PROJECT dependencies, and the dev boxes (Kotlin
		// compiler, R8, Xtend closure) are build machinery
		// whose sources nobody attaches. Fetching them was
		// pure download weight on every fresh sync.
		providedSynced, err := dc.syncArtifacts(res, dc.lib.Ai2ProvidedDepsBox, ai2ProvidedToFetch, nil, true, false)
		if err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("Failed to sync provided dev deps: %v", err))
			return 1
		}

		toolsSynced, err := dc.syncArtifacts(res, dc.lib.BuildLibsBox, toolsToFetch, nil, true, false)
		if err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("Failed to sync build tool deps: %v", err))
			return 1
		}

		// --force semantics, applied only after the new resolution
		// succeeded: prune the shared dev boxes of versions this
		// sync superseded, and nothing else (F1). The dev boxes
		// are per-machine and shared by every project, while the
		// fetched set is per-sync — Retain(fetched) here used to
		// delete every other project's cached tools (one missing
		// entry wiped the other 49: a Kotlin sync deleted the
		// whole Xtend toolchain, and a plain re-sync never
		// restored it, because a Kotlin project never fetches
		// Xtend). Pruning only on an explicit version change is
		// the only safe shape for a shared box: an entry goes
		// only when this sync fetched a different version of
		// the same group:artifact:packaging[:classifier].
		if force {
			// Only prune a box that actually fetched something: an
			// empty resolved set means "nothing to fetch", not
			// "nothing is needed". Same all-scopes rule as the
			// fetch gate above — a provided-scope fetch prunes too.
			if anyScopeToFetch(ai2ProvidedToFetch) {
				if err := dc.pruneSupersededDevVersions(dc.lib.Ai2ProvidedDepsBox, providedSynced); err != nil {
					dc.lgr.Warn(fmt.Sprintf("Could not prune provided dev deps cache: %v", err))
				}
			}
			if anyScopeToFetch(toolsToFetch) {
				if err := dc.pruneSupersededDevVersions(dc.lib.BuildLibsBox, toolsSynced); err != nil {
					dc.lgr.Warn(fmt.Sprintf("Could not prune build tools cache: %v", err))
				}
			}
		}

		dc.lgr.StopTask(true)
	}
	// Nothing to fetch: no task line at all. The old else branch
	// printed "Syncing dev-dependencies" and immediately closed it,
	// so every fresh build showed a sync step that synced nothing.

	// Extract standard AARs
	providedList, err = dc.lib.ProvidedDependencies(nil)
	if err != nil {
		dc.lgr.StopTask(false)
		dc.lgr.Err(fmt.Sprintf("Failed to resolve provided dependencies: %v", err))
		return 1
	}
	var aarFiles []string
	for _, art := range providedList {
		if services.HasExtFold(art.ArtifactFile, ".aar") {
			aarFiles = append(aarFiles, art.ArtifactFile)
		}
	}
	if len(aarFiles) > 0 {
		if _, err := dc.lib.ExtractAars(aarFiles); err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("Failed to extract provided AARs: %v", err))
			return 1
		}
	}

	if cfg == nil {
		dc.lgr.Info("Libraries are ready.")
		return 0
	}

	// Local deps/ files vs aixfy.yml (C4): a listed-but-missing
	// local file fails the sync here, and an unlisted deps/*.jar
	// /.aar is warned about loudly — the build ignores it. The
	// build runs the same check up front, so a project that never
	// syncs separately still hears about it.
	if !onlyDev && !opts.SkipLocalDepsCheck {
		if err := checkLocalDeps(dc.fs, cfg, func(msg string) { dc.lgr.Warn(msg) }); err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(err.Error())
			return 1
		}
	}

	// Project Dependencies Sync
	extDeps, err := dc.lib.ExtensionDependencies(cfg, false, true, true)
	if err != nil {
		dc.lgr.StopTask(false)
		dc.lgr.Err(fmt.Sprintf("Failed to resolve project dependencies: %v", err))
		return 1
	}
	needProjectSync := dc.doProjectDepsNeedSync(cfg, extDeps)

	if force || (!onlyDev && needProjectSync) {
		// No up-front Clear() here: the post-success Retain(keep)
		// at the end of syncArtifactsWithMaven / the Gradle
		// equivalent is the only prune. Clearing first destroyed
		// the last good cache when the sync then failed, forcing
		// a full re-download (and breaking offline builds).
		extCoords, extProvidedCoords := projectSyncCoords(cfg)

		if len(extCoords) == 0 && len(extProvidedCoords) == 0 {
			// No remote roots: nothing to resolve, so neither
			// resolver runs — in particular the Gradle path never
			// spawns its launcher JVM + daemon for a project with
			// zero dependencies (that cold start was the minutes
			// of silence on a fresh build: distribution extract,
			// first daemon, repository metadata fetches, all for
			// an empty dependency list). The box may still hold
			// artifacts a removed dependency left behind, so
			// prune it to the (empty) declared set, exactly as
			// the resolver paths do with Retain — local work only,
			// no network, and no task line: there was nothing to
			// sync. One Info line says so out loud, so the user
			// sees the sync did not silently download anything.
			// last_sync.json is still saved below, so the
			// next build knows the empty set is current — and a
			// later aixfy.yml edit that ADDS a dependency changes
			// the recorded lists, so doProjectDepsNeedSync fires
			// again and the sync runs.
			dc.lgr.Info("No dependencies declared — nothing to download.")
			if dc.lib.ExtensionDepsBox != nil {
				if err := dc.lib.ExtensionDepsBox.Retain(nil); err != nil {
					dc.lgr.Warn(fmt.Sprintf("Could not prune the project dependency cache: %v", err))
				}
			}
		} else {
			dc.lgr.StartTaskWhy("Project libraries", "downloading the libraries your extension uses")
			if err := dc.syncProjectDeps(cfg, extProvidedCoords, extCoords, opts.NoSources, force); err != nil {
				dc.lgr.StopTask(false)
				dc.lgr.Err(err.Error())
				return 1
			}
			dc.lgr.StopTask(true)
		}
	}
	// No sync needed: no task line at all. The old else branch
	// printed "Syncing project dependencies" and immediately closed
	// it, so every up-to-date build showed a sync step that synced
	// nothing.

	// A bad `override:` (unknown provided library, unresolvable
	// replacement) must fail the sync, not the build that runs
	// after it — the replacement was just downloaded (or not), so
	// this is the first moment the check can pass. A --force run
	// syncs the project deps even under --dev-deps (the force
	// branch above), so it validates them too: skipping the check
	// here used to save last_sync.json as a full sync while a bad
	// override sat unvalidated until build time.
	if !onlyDev || force {
		if err := dc.lib.ValidateOverrides(cfg); err != nil {
			dc.lgr.Err(err.Error())
			return 1
		}
	}

	// A dev-only sync (--dev-deps, or --self in a project, which
	// scopes to dev-deps) skips this whole refresh: every file
	// it writes describes the project's compile classpath,
	// which a dev-only sync does not change — and refreshing it
	// resolves and extracts project artifacts this run never
	// downloaded, failing loudly on the first missing file (a
	// project whose project deps were never synced). The
	// project sync that owns those artifacts refreshes the IDE
	// files when it runs; the build regenerates them too. A
	// --force run is not dev-only in that sense — it just synced
	// the project deps above — so it refreshes as well.
	if !onlyDev || force {
		// Update IDE Configuration. Resolve the dependency lists first and
		// abort on any resolution failure BEFORE touching the IDE files:
		// updateIntellijLibIndex prunes stale library files and rewrites
		// provided-deps.xml, and updateEclipseClasspath rewrites
		// .classpath, so a half-resolved list would wipe good files and
		// only fail afterwards.
		dc.lgr.StartTaskWhy("Editor files", "telling your editor where the libraries are")

		extDeps, err = dc.lib.ExtensionDependencies(cfg, false, true, true)
		if err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("Failed to resolve project dependencies: %v", err))
			return 1
		}
		var projectAars []string
		for _, art := range extDeps {
			if services.HasExtFold(art.ArtifactFile, ".aar") {
				projectAars = append(projectAars, art.ArtifactFile)
			}
		}
		if len(projectAars) > 0 {
			// A warm sync extracts nothing — the validity check
			// reuses every complete, fresh extraction — so the
			// count is announced only when something was actually
			// extracted. Announcing "Extracting 34 AARs..." on
			// every warm sync claimed work that never happened.
			extracted, err := dc.lib.ExtractAars(projectAars)
			if err != nil {
				dc.lgr.StopTask(false)
				dc.lgr.Err(fmt.Sprintf("Failed to extract project AARs: %v", err))
				return 1
			}
			if extracted > 0 {
				dc.lgr.Info(fmt.Sprintf("Extracted %d AARs", extracted))
			}
		}

		providedList, err = dc.lib.ProvidedDependencies(cfg)
		if err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("Failed to resolve provided dependencies: %v", err))
			return 1
		}
		// Resolve the closure and the IDE dependency set here,
		// on the sync goroutine, before any writer runs: the
		// collapse below and refreshIDEFiles both need the
		// closure, and a build that defers the refresh
		// (DeferIDERefresh) must hand the goroutine snapshots —
		// resolving dependencies concurrently with the compile
		// would race its box reads and local-AAR extraction.
		// A closure resolution failure is not fatal (the
		// collapse just does not happen, as before); an IDE-set
		// failure fails here, before touching the IDE files,
		// with the same message the refresh used to produce
		// after the IntelliJ/Eclipse writers had already run.
		closure, closureErr := dc.lib.ExtensionDependencies(cfg, false, false, true)
		ideDeps, err := dc.lib.ExtensionDependencies(cfg, true, true, true)
		if err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(fmt.Sprintf("Failed to update VS Code configuration: %v", err))
			return 1
		}
		// Stdlib version collapse (F6), same as the compile classpath:
		// the editor lists must never show a provided stdlib version
		// the build does not compile against.
		providedList = collapseProvidedStdlibWithClosure(closure, closureErr, providedList, dc.warnOnce)

		if opts.DeferIDERefresh {
			// Hand the writers to the build to overlap with
			// the compile (see ide_overlap.go). The category
			// check jar resolves here too, so the goroutine
			// never resolves (or warns) through the lib.
			dc.resolveCategoryCheckJar()
			dc.deferredIDE = dc.prepareDeferredIDERefresh(cfg, providedList, extDeps, ideDeps, closure, closureErr)
			dc.lgr.StopTask(true)
			dc.lgr.Dbg("IDE file refresh deferred: it overlaps the compile and is joined before packaging")
		} else if err := dc.runIDERefresh(cfg, providedList, extDeps, ideDeps, closure, closureErr); err != nil {
			dc.lgr.StopTask(false)
			dc.lgr.Err(err.Error())
			return 1
		} else {
			dc.lgr.StopTask(true)
		}
	}

	// Save sync metadata to .AIXFY/last_sync.json — only when the
	// project sync actually ran (or was verified current by one):
	// the same `!onlyDev || force` gate as the IDE refresh above.
	// A dev-only sync (--dev-deps, or --self inside a project,
	// which scopes to dev-only) never syncs the project
	// dependencies, so it has no project-sync outcome to record —
	// stamping the current aixfy.yml lists here used to claim
	// they were synced, and the next plain sync then skipped the
	// project sync (doProjectDepsNeedSync trusts the stamp), so
	// a dependency removed from the yml kept shipping in the
	// .aix forever (E8-01). A --force run is not dev-only in
	// that sense — it just synced the project deps — so it
	// stamps as well.
	if !onlyDev || force {
		meta := SyncMetadata{
			Dependencies:         cfg.Dependencies,
			SharedDeps:           cfg.SharedDeps,
			ProvidedDependencies: cfg.ProvidedDependencies,
			CompileTime:          cfg.CompileTime,
			Overrides:            cfg.Override,
			Excludes:             cfg.Excludes,
			KotlinEnabled:        cfg.Kotlin.Enabled,
			KotlinVersion:        cfg.Kotlin.CompilerVersion,
			XtendEnabled:         cfg.Xtend,
			Resolver:             cfg.Resolver,
			YmlResolver:          ymlResolver,
			Repositories:         cfg.Repositories,
		}
		if err := dc.saveSyncMetadata(meta); err != nil {
			dc.lgr.Warn(fmt.Sprintf("Could not record sync metadata: %v — the next run will sync again.", err))
		}
	}

	// --manifest merges after the sync: the merge reads the
	// dependency manifests out of the just-synced cache, so it
	// must run after the sync, not before it.
	if opts.Manifest {
		if err := mergeProjectManifests(dc.fs, dc.lib, cfg, func(msg string) { dc.lgr.Dbg(msg) }, func(msg string) { dc.lgr.Warn(msg) }); err != nil {
			dc.lgr.Err("Manifest merge failed: " + err.Error())
			return 1
		}
		dc.lgr.Info("Manifest merged to .AIXFY/build/files/AndroidManifest.xml.")
	}

	// The run used to end with the last task line ("Adding
	// resolved dependencies…") and no closing line, so a sync
	// that finished and one that died quietly looked the same.
	// The line sits after the --manifest merge on purpose: it
	// used to print before the merge, so a failed merge exited 1
	// after the log already claimed success (P2-05).
	dc.lgr.Info("Libraries are ready.")

	return 0
}

// pruneSupersededDevVersions drops, from a shared dev box, only the
// entries this sync superseded: same conflict key
// (group:artifact:packaging[:classifier]) as a freshly synced
// artifact, but a different version. Everything else in the box
// stays — the box is shared by every project on the machine, so a
// prune keyed on what this one sync fetched would delete other
// projects' tools (F1). Keys that do not parse as coordinates are
// left alone, as CacheBox.Retain does.
// ensureKotlinDevDeps adds the Kotlin compiler, kapt, stdlib and
// reflect coordinates to the dev-deps fetch lists when Kotlin is
// enabled and the local Kotlin toolchain is absent. It runs whether
// or not the own tool jars are local (A-P2-10): the old call site
// gated the whole block on hasLocalTools, so on a fresh install
// without the processor/desugar jars the stdlib and reflect were
// never fetched — the sync reported complete and the build failed
// later on the missing stdlib. (The compiler and kapt are also in
// toolsCoord, so they may be listed twice; syncArtifacts collapses
// duplicates by coordinate.)
func (dc *DepsCommand) ensureKotlinDevDeps(cfg *config.Config, ktVer string, buildList, providedList []resolver.Artifact, ai2ProvidedToFetch, toolsToFetch map[resolver.Scope][]string) {
	if cfg == nil || !cfg.Kotlin.Enabled {
		return
	}
	ktCompilerCoord := services.KotlinGroupId + ":kotlin-compiler-embeddable:" + ktVer
	ktKaptCoord := services.KotlinGroupId + ":kotlin-annotation-processing-embeddable:" + ktVer
	ktRuntimeCoord := "org.jetbrains.kotlin:kotlin-stdlib:" + ktVer
	ktReflectCoord := services.KotlinGroupId + ":kotlin-reflect:" + ktVer

	if !dc.lib.HasLocalKotlin(ktVer) {
		// Check if Kotlin compiler is available in cache.
		found := false
		var compilerArt *resolver.Artifact
		for i := range buildList {
			if buildList[i].Coordinate == ktCompilerCoord {
				found = true
				compilerArt = &buildList[i]
				break
			}
		}
		if !found {
			toolsToFetch[resolver.ScopeCompile] = append(toolsToFetch[resolver.ScopeCompile], ktCompilerCoord)
		} else if compilerArt != nil {
			if _, err := os.Stat(compilerArt.ArtifactFile); os.IsNotExist(err) {
				toolsToFetch[resolver.ScopeCompile] = append(toolsToFetch[resolver.ScopeCompile], ktCompilerCoord)
			}
		}

		// Check if Kapt is available in cache.
		foundKapt := false
		var kaptArt *resolver.Artifact
		for i := range buildList {
			if buildList[i].Coordinate == ktKaptCoord {
				foundKapt = true
				kaptArt = &buildList[i]
				break
			}
		}
		if !foundKapt {
			toolsToFetch[resolver.ScopeCompile] = append(toolsToFetch[resolver.ScopeCompile], ktKaptCoord)
		} else if kaptArt != nil {
			if _, err := os.Stat(kaptArt.ArtifactFile); os.IsNotExist(err) {
				toolsToFetch[resolver.ScopeCompile] = append(toolsToFetch[resolver.ScopeCompile], ktKaptCoord)
			}
		}

		// Check if Kotlin runtime is available in cache.
		foundRuntime := false
		var runtimeArt *resolver.Artifact
		for i := range providedList {
			if providedList[i].Coordinate == ktRuntimeCoord {
				foundRuntime = true
				runtimeArt = &providedList[i]
				break
			}
		}
		if !foundRuntime {
			ai2ProvidedToFetch[resolver.ScopeCompile] = append(ai2ProvidedToFetch[resolver.ScopeCompile], ktRuntimeCoord)
		} else if runtimeArt != nil {
			if _, err := os.Stat(runtimeArt.ArtifactFile); os.IsNotExist(err) {
				ai2ProvidedToFetch[resolver.ScopeCompile] = append(ai2ProvidedToFetch[resolver.ScopeCompile], ktRuntimeCoord)
			}
		}

		// Check if Kotlin reflect is available in cache.
		foundReflect := false
		var reflectArt *resolver.Artifact
		for i := range buildList {
			if buildList[i].Coordinate == ktReflectCoord {
				foundReflect = true
				reflectArt = &buildList[i]
				break
			}
		}
		if !foundReflect {
			toolsToFetch[resolver.ScopeCompile] = append(toolsToFetch[resolver.ScopeCompile], ktReflectCoord)
		} else if reflectArt != nil {
			if _, err := os.Stat(reflectArt.ArtifactFile); os.IsNotExist(err) {
				toolsToFetch[resolver.ScopeCompile] = append(toolsToFetch[resolver.ScopeCompile], ktReflectCoord)
			}
		}
	}
}

// ensureXtendDevDeps adds the Xtend batch-compiler coordinate to
// the dev-deps fetch list when Xtend is enabled and the bundled
// AixfyXtend driver jar is absent. It runs whether or not the own
// tool jars are local (NEW-10): the old call site gated the whole
// block on hasLocalTools, so the fetch decision depended on the
// processor/desugar jars being present — the same gate A-P2-10
// removed from the Kotlin block. (The coordinate is also in
// toolsCoord, which the !hasLocalTools scan queues on a fresh
// install; syncArtifacts collapses duplicates by coordinate, so
// listing it twice is harmless — same shape as the Kotlin
// compiler/kapt pair.)
func (dc *DepsCommand) ensureXtendDevDeps(cfg *config.Config, buildList []resolver.Artifact, toolsToFetch map[resolver.Scope][]string) {
	if cfg == nil || !cfg.Xtend {
		return
	}
	if _, err := dc.lib.AixfyXtendJar(); err == nil {
		return // bundled driver jar: nothing to fetch
	}
	xtendCoord := services.XtendCoreCoord
	found := false
	var xtendArt *resolver.Artifact
	for i := range buildList {
		if buildList[i].Coordinate == xtendCoord {
			found = true
			xtendArt = &buildList[i]
			break
		}
	}
	if !found {
		toolsToFetch[resolver.ScopeCompile] = append(toolsToFetch[resolver.ScopeCompile], xtendCoord)
	} else if xtendArt != nil {
		if _, err := os.Stat(xtendArt.ArtifactFile); os.IsNotExist(err) {
			toolsToFetch[resolver.ScopeCompile] = append(toolsToFetch[resolver.ScopeCompile], xtendCoord)
		}
	}
}

func (dc *DepsCommand) pruneSupersededDevVersions(box *resolver.CacheBox, synced map[string]resolver.Artifact) error {
	if box == nil || len(synced) == 0 {
		return nil
	}
	fetched := make(map[string]string, len(synced))
	for coord := range synced {
		c, err := resolver.ParseArtifactCoordinate(coord)
		if err != nil {
			continue
		}
		fetched[c.ConflictKey()] = c.Version
	}
	if len(fetched) == 0 {
		return nil
	}
	keys := box.Keys()
	keep := make(map[string]bool, len(keys))
	var removed []string
	for _, k := range keys {
		c, err := resolver.ParseArtifactCoordinate(k)
		if err != nil {
			keep[k] = true
			continue
		}
		if v, ok := fetched[c.ConflictKey()]; ok && c.Version != v {
			removed = append(removed, k)
			continue
		}
		keep[k] = true
	}
	if len(removed) == 0 {
		return nil
	}
	sort.Strings(removed)
	dc.lgr.Warn(fmt.Sprintf("--force: removing %d superseded dev %s from the cache: %s", len(removed), pluralize(len(removed), "dependency", "dependencies"), strings.Join(removed, ", ")))
	return box.Retain(keep)
}

// delTerminalConflicts names the sync-affecting flags combined with a
// terminal --del-remote/--del-local (P2-02): the delete returns
// before any of them are consulted, so combining them used to
// silently discard the user's intent.
func delTerminalConflicts(onlyDev, onlyProject, force, useGradle, useMaven bool, opts SyncOptions) []string {
	var conflicts []string
	if onlyDev {
		conflicts = append(conflicts, "--dev-deps")
	}
	if onlyProject {
		conflicts = append(conflicts, "--project-deps")
	}
	if force {
		conflicts = append(conflicts, "--force")
	}
	if useGradle {
		conflicts = append(conflicts, "--gradle")
	}
	if useMaven {
		conflicts = append(conflicts, "--maven")
	}
	if opts.Manifest {
		conflicts = append(conflicts, "--manifest")
	}
	if opts.NoSources {
		conflicts = append(conflicts, "--no-sources")
	}
	if opts.Self {
		conflicts = append(conflicts, "--self")
	}
	return conflicts
}

// remoteConfigRoots lists the remote (non-local-file) dependency
// roots a sync resolves for this project: dependencies, shared_deps,
// provided_dependencies, compile_time and override replacements —
// plus the Xtend runtime libraries the sync injects when xtend is
// on. Local .jar/.aar entries are not coordinates and never resolve,
// so they are skipped here as in the sync.
func remoteConfigRoots(cfg *config.Config) []string {
	var roots []string
	add := func(deps []string) {
		for _, dep := range deps {
			if services.HasExtFold(dep, ".jar") || services.HasExtFold(dep, ".aar") {
				continue
			}
			roots = append(roots, dep)
		}
	}
	add(cfg.Dependencies)
	add(cfg.SharedDeps)
	add(cfg.ProvidedDependencies)
	add(cfg.CompileTime)
	add(cfg.Override)
	if cfg.Xtend {
		roots = append(roots, services.XtendRuntimeLibCoords()...)
	}
	return roots
}

// deleteRemoteDeps removes the project's remote dependencies from the
// resolver cache (the per-project ExtensionDepsBox in .AIXFY/deps.json).
// The deletion set is computed from the config roots + the box keys
// directly (F8), the same rule for both resolvers: the roots
// themselves (matched by group:artifact:version, so a Gradle-stored
// g:a:aar:v key matches a plain g:a:v root) plus whatever the box
// records as reachable from them via Dependencies edges. It used to
// delete whatever ExtensionDependencies returned — under Gradle that
// was the whole box (Gradle-box artifacts carry no Dependencies edges
// to walk), so the same flag removed a different set depending on
// `resolver:`. Only the box index entries are dropped (the same as
// Retain after a sync); the artifact files stay in the shared
// dependencies cache, where other projects may still use them, and
// the next sync re-indexes what it needs. Local files
// (deps/*.jar/.aar) are never coordinates, so they are untouched.
func (dc *DepsCommand) deleteRemoteDeps(cfg *config.Config) int {
	if dc.lib.ExtensionDepsBox == nil {
		dc.lgr.Info("No project dependency cache to clear.")
		return 0
	}
	keys := dc.lib.ExtensionDepsBox.Keys()
	byKey := make(map[string]resolver.Artifact, len(keys))
	for _, k := range keys {
		if art, err := dc.lib.ExtensionDepsBox.Get(k); err == nil && art != nil {
			byKey[k] = *art
		}
	}
	// Index the box keys by exact coordinate and by
	// group:artifact:version triple, so a root spelled g:a:v finds
	// a Gradle-stored g:a:aar:v key and vice versa.
	byTriple := make(map[string][]string)
	for _, k := range keys {
		if c, err := resolver.ParseArtifactCoordinate(k); err == nil {
			triple := c.GroupID + ":" + c.ArtifactID + ":" + c.Version
			byTriple[triple] = append(byTriple[triple], k)
		}
	}
	resolve := func(coord string) []string {
		if _, ok := byKey[coord]; ok {
			return []string{coord}
		}
		if c, err := resolver.ParseArtifactCoordinate(coord); err == nil {
			return byTriple[c.GroupID+":"+c.ArtifactID+":"+c.Version]
		}
		return nil
	}

	toDelete := make(map[string]bool)
	var queue []string
	enqueue := func(coord string) {
		for _, k := range resolve(coord) {
			if !toDelete[k] {
				toDelete[k] = true
				queue = append(queue, k)
			}
		}
	}
	for _, root := range remoteConfigRoots(cfg) {
		enqueue(root)
	}
	// Walk the Dependencies edges the box records, so transitive
	// deps go too — not just the coordinates written in aixfy.yml.
	for len(queue) > 0 {
		k := queue[0]
		queue = queue[1:]
		for _, dep := range byKey[k].Dependencies {
			enqueue(dep)
		}
	}

	keep := make(map[string]bool, len(keys))
	removed := 0
	for _, k := range keys {
		if toDelete[k] {
			removed++
			continue
		}
		keep[k] = true
	}
	if removed == 0 {
		dc.lgr.Info("No remote project dependencies in the resolver cache — nothing to remove.")
		return 0
	}
	if err := dc.lib.ExtensionDepsBox.Retain(keep); err != nil {
		dc.lgr.Err("Failed to remove remote dependencies from the cache: " + err.Error())
		return 1
	}
	dc.lgr.Info(fmt.Sprintf("Removed %d remote project %s from the resolver cache. Run `aixfy sync` to download them again.", removed, pluralize(removed, "dependency", "dependencies")))
	return 0
}

// deleteLocalAars removes the project's locally parsed AARs from the
// cache: the extracted copies under .AIXFY/build/extracted-aars/.
// The original AAR files in deps/ are never touched, and a changed
// AAR is re-parsed on the next sync (aarExtractionValid compares
// timestamps). Remote AAR extractions live next to their cached
// artifacts, not here, so --del-remote is the flag for those.
func (dc *DepsCommand) deleteLocalAars(cfg *config.Config) int {
	_ = cfg
	localDir := dc.fs.LocalDepsDir()
	var aars []string
	_ = filepath.WalkDir(localDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if services.HasExtFold(path, ".aar") {
			aars = append(aars, path)
		}
		return nil
	})
	if len(aars) == 0 {
		dc.lgr.Info("No local AARs in deps/ — nothing to remove.")
		return 0
	}
	aarsDir := dc.fs.BuildAarsDir()
	removed := 0
	for _, aar := range aars {
		rel, err := filepath.Rel(localDir, aar)
		if err != nil {
			continue
		}
		dest := filepath.Join(aarsDir, resolver.LocalAarExtractName(rel))
		if _, err := os.Stat(dest); err != nil {
			continue
		}
		if err := os.RemoveAll(dest); err != nil {
			dc.lgr.Err(fmt.Sprintf("Failed to remove parsed AAR cache %s: %v", dest, err))
			return 1
		}
		removed++
	}
	if removed == 0 {
		dc.lgr.Info("No parsed local AARs in the cache — nothing to remove.")
		return 0
	}
	dc.lgr.Info(fmt.Sprintf("Removed %d parsed local %s from the cache. The next sync re-parses them from deps/.", removed, pluralize(removed, "AAR", "AARs")))
	return 0
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

// saveSyncMetadata records the sync in .AIXFY/last_sync.json, so the
// next run can tell whether anything changed. A failed write used
// to be ignored silently, leaving stale metadata behind.
// B5-L5: written through replaceFileAtomic (temp + fsync +
// rename), like every other state file in this area — a plain
// WriteFile torn by a kill mid-write left a corrupt last_sync.json
// that `ide` then read as "no drift" with no warning.
func (dc *DepsCommand) saveSyncMetadata(meta SyncMetadata) error {
	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dc.fs.DotAIXFYDir(), 0755); err != nil {
		return err
	}
	return replaceFileAtomic(filepath.Join(dc.fs.DotAIXFYDir(), "last_sync.json"), metaBytes)
}

// parseGradleDepLine splits one dependencies.txt line — the format
// the Gradle printDependencyPaths task writes — into its
// coordinate (group:artifact:version), file path, extension and
// classifier. The line is
// "g:a:v:extension:classifier>path" (classifier empty when the
// artifact has none — F6: without the classifier column two
// classified variants of one artifact collapsed to a single box
// entry). Only the FIRST ">" separates the two halves: a file path
// may itself contain ">" (legal on Linux/macOS), and splitting on
// every one truncated the path at the first of them.
func parseGradleDepLine(line string) (coord, filePath, extension, classifier string, ok bool) {
	coordStr, path, found := strings.Cut(line, ">")
	if !found || coordStr == "" || path == "" {
		return "", "", "", "", false
	}
	coordParts := strings.Split(coordStr, ":")
	if len(coordParts) < 4 {
		return "", "", "", "", false
	}
	classifier = ""
	if len(coordParts) > 4 {
		classifier = coordParts[4]
	}
	return coordParts[0] + ":" + coordParts[1] + ":" + coordParts[2], path, coordParts[3], classifier, true
}

// parseGradleDepFile reads one dependencies.txt-style file the
// Gradle printDependencyPaths task writes and returns its artifacts
// keyed by box key, all with the given scope. A missing file is an
// error: the task always writes both files, so a missing one means
// the resolver build changed shape.
//
// Two phases. Phase 1 parses every line with NO network. Phase 2
// downloads the missing -sources jars in PARALLEL (8 workers, the
// same pool shape as downloadArtifactsParallel) behind one
// throttled progress line. The old shape fetched each sources jar
// sequentially inside the parse loop: one HTTP round-trip per
// repository per artifact, 48 artifacts x 2 repos on a slow
// connection — the 4m30s+ silent stall after BUILD SUCCESSFUL on
// the 2026-12-09 PC log, with the "Caching N resolved artifacts"
// line never reached. Sources are still fetched (they feed the
// IDE files), and a missing sources jar still never fails the
// sync: per-artifact errors are swallowed exactly as before.
func parseGradleDepFile(path string, scope resolver.Scope, cfg *config.Config, noSources, force bool, lgr *services.Logger) (map[string]resolver.Artifact, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("gradle did not produce %s: %v", filepath.Base(path), err)
	}

	// A resolver for the -sources jars (same repositories as the
	// project); the Gradle output only lists the artifacts Gradle
	// itself downloaded, not their sources.
	srcRes := resolver.NewArtifactResolver(cfg.Repositories)
	wireResolverWarn(srcRes, lgr)
	// A forced sync re-probes sources jars a previous sync
	// recorded as absent (item 9); a plain sync trusts the
	// record and never pays the round-trips again.
	srcRes.IgnoreMissingSourcesMarkers = force
	defer srcRes.CloseHttpConn()

	// Phase 1: parse only. The Coordinate stays plain g:a:v until
	// the sources phase is done: DownloadSourcesJar parses it,
	// and the box key (g:a:packaging:v) does not parse back to
	// the same coordinate.
	type parsedArt struct {
		key      string
		art      resolver.Artifact
		needsSrc bool
	}
	var parsed []parsedArt
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		coordStr, filePath, ext, classifier, ok := parseGradleDepLine(line)
		if !ok {
			continue
		}
		coordParts := strings.Split(coordStr, ":")
		groupId := coordParts[0]
		artifactId := coordParts[1]
		version := coordParts[2]
		extension := ext

		art := resolver.Artifact{
			Coordinate:   groupId + ":" + artifactId + ":" + version,
			Scope:        scope,
			ArtifactFile: filePath,
			Packaging:    extension,
		}

		p := parsedArt{art: art}
		sourcesFile := strings.TrimSuffix(filePath, "."+extension) + "-sources.jar"
		if _, err := os.Stat(sourcesFile); err == nil {
			// A sources jar already on disk stays attached even
			// with --no-sources: the flag skips DOWNLOADING, it
			// does not delete what is already there.
			p.art.SourcesJar = sourcesFile
		} else if !noSources {
			p.needsSrc = true
		}

		// Key by the canonical coordinate (F3/F6): g:a:v for a plain
		// jar, g:a:packaging:v otherwise, g:a:packaging:classifier:v
		// when classified — the form ParseArtifactCoordinate
		// understands, so VersionStr/ConflictKey come out right.
		// The old key (g:a:v:aar) parsed as version "aar" with
		// conflict key g:a:1.7.0, so Gradle+AAR projects re-synced
		// on every build and cross-resolver dedup broke; and two
		// classified variants used to collapse to one entry.
		p.key = gradleBoxKey(groupId, artifactId, version, ext, classifier)
		parsed = append(parsed, p)
	}

	// Phase 2: fetch the missing sources jars in parallel. Two
	// box keys can share one g:a:v coordinate (jar + aar of the
	// same artifact), and the sources path derives from the
	// coordinate alone — fetch once per coordinate and attach
	// the result to every entry that shares it.
	if !noSources {
		byCoord := make(map[string][]int)
		bundledSkipped := make(map[string]bool)
		for i := range parsed {
			// Bundled artifacts never fetch sources, on the
			// Gradle path exactly as on the Maven path (see
			// resolver.IsBundledArtifact).
			if parsed[i].needsSrc && srcRes.IsBundledArtifact(parsed[i].art) {
				bundledSkipped[parsed[i].art.Coordinate] = true
				continue
			}
			// A sources jar already recorded as absent is not
			// counted among the jars to fetch: the totals line
			// must promise only files that can arrive, and the
			// tracker must not wait on one that never will.
			if parsed[i].needsSrc && !srcRes.SourcesJarKnownMissing(parsed[i].art) {
				byCoord[parsed[i].art.Coordinate] = append(byCoord[parsed[i].art.Coordinate], i)
			}
		}
		if len(byCoord) > 0 {
			// All three numbers share one unit — distinct
			// coordinates, not box keys: two keys (jar + aar)
			// can share one g:a:v, and the sources jar derives
			// from the coordinate alone, so counting keys made
			// the cached figure wrong (2 keys, 1 coord, both
			// needing sources printed "1 sources cached").
			total := 0
			seen := make(map[string]bool)
			needSrcCoords := make(map[string]bool)
			for _, p := range parsed {
				if !seen[p.art.Coordinate] {
					seen[p.art.Coordinate] = true
					total++
				}
				if p.needsSrc {
					needSrcCoords[p.art.Coordinate] = true
				}
			}
			// Sources jars recorded as absent are neither cached
			// nor to fetch: name them, so the cached count stays
			// honest instead of absorbing them.
			knownMissing := len(needSrcCoords) - len(byCoord) - len(bundledSkipped)
			totals := fmt.Sprintf("%d artifacts: %d sources cached, %d to fetch", total, total-len(needSrcCoords), len(byCoord))
			if knownMissing > 0 {
				totals += fmt.Sprintf(", %d known absent", knownMissing)
			}
			if len(bundledSkipped) > 0 {
				totals += fmt.Sprintf(", %d bundled (sources skipped)", len(bundledSkipped))
			}
			lgr.Info(totals)

			tracker := newDownloadTracker(lgr, len(byCoord), true)
			srcRes.OnDownloadProgress = tracker.progress
			srcRes.OnDownload = tracker.downloaded

			type fetchResult struct {
				coord   string
				srcPath string
			}
			coords := make([]string, 0, len(byCoord))
			for coord := range byCoord {
				coords = append(coords, coord)
			}
			sort.Strings(coords)
			jobs := make(chan string)
			results := make(chan fetchResult, len(coords))
			var wg sync.WaitGroup
			for i := 0; i < parallelDownloadWorkers; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for coord := range jobs {
						art := parsed[byCoord[coord][0]].art
						// Same as the Maven path: fetch the
						// -sources jar from the repositories
						// when it is not next to the artifact.
						// A missing sources jar is swallowed:
						// it must never fail the sync.
						srcPath, err := srcRes.DownloadSourcesJar(art)
						if err != nil || srcPath == "" {
							continue
						}
						results <- fetchResult{coord: coord, srcPath: srcPath}
					}
				}()
			}
			for _, coord := range coords {
				jobs <- coord
			}
			close(jobs)
			wg.Wait()
			close(results)
			srcRes.OnDownloadProgress = nil
			srcRes.OnDownload = nil

			for r := range results {
				for _, i := range byCoord[r.coord] {
					parsed[i].art.SourcesJar = r.srcPath
				}
			}
			tracker.finish()
		}
	}

	out := make(map[string]resolver.Artifact, len(parsed))
	for _, p := range parsed {
		art := p.art
		art.Coordinate = p.key
		out[p.key] = art
	}
	return out, nil
}

// parseGradleDepGraph reads the parent>child edge file the
// printDependencyGraph Gradle task writes: one edge per line, both
// ends in the canonical box-key form (see gradleBoxKey). A missing
// file is an error: the task always writes it, so a missing file
// means the task did not run — and silently storing an edgeless box
// would bring the flat `deps tree` straight back. Duplicate edges
// collapse; children come out sorted, so the stored order is
// deterministic across runs.
func parseGradleDepGraph(path string) (map[string][]string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("gradle did not produce %s: %v", filepath.Base(path), err)
	}
	edges := make(map[string][]string)
	seen := make(map[string]bool)
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || seen[line] {
			continue
		}
		seen[line] = true
		parent, child, ok := strings.Cut(line, ">")
		if !ok || parent == "" || child == "" {
			continue
		}
		edges[parent] = append(edges[parent], child)
	}
	for parent := range edges {
		sort.Strings(edges[parent])
	}
	return edges, nil
}

// attachGradleDepGraph sets Dependencies on each artifact in arts
// from the parsed graph edges. An edge naming an artifact the flat
// list never produced (a pom-packaged module, which has no file) is
// skipped: the tree prints file artifacts only, and a dangling edge
// would miss the tree's child lookup anyway. A parent whose children
// all dangle keeps no Dependencies — same as a leaf.
func attachGradleDepGraph(path string, arts map[string]resolver.Artifact) error {
	edges, err := parseGradleDepGraph(path)
	if err != nil {
		return err
	}
	for parent, children := range edges {
		art, ok := arts[parent]
		if !ok {
			continue
		}
		var kept []string
		for _, child := range children {
			if _, ok := arts[child]; ok {
				kept = append(kept, child)
			}
		}
		if len(kept) > 0 {
			art.Dependencies = kept
			arts[parent] = art
		}
	}
	return nil
}

// collapseGradleDepScopes merges the compile and provided closures
// of one Gradle sync into a single box map: one version per
// conflict key (group:artifact[:classifier]), the highest version
// winning, and on equal versions compile winning over provided —
// the same rule resolver.DeduplicateVersions applies across the
// Maven path's two scopes. A module reachable from both closures
// therefore ships once, at the version the compile closure
// resolved; a module only in the provided closure (a provided
// root's transitive, e.g. okio via okhttp) stays provided and is
// never merged.
//
// FP1-1: the winner's scope is re-derived from reachability, not
// taken from the winning version alone. When any version of a
// conflict key sits in the compile closure, the compile closure
// needs that library at runtime, so the winner ships: a below-
// compile winner is promoted to compile. A compile/runtime winner
// keeps its own scope (a runtime winner never becomes compile, so
// the javac classpath never gains an entry), and a provided-only
// module keeps provided scope.
func collapseGradleDepScopes(compileArts, providedArts map[string]resolver.Artifact) map[string]resolver.Artifact {
	out := make(map[string]resolver.Artifact, len(compileArts)+len(providedArts))
	bestKey := make(map[string]string)
	// Strongest scope rank seen per conflict key, across both
	// closures: 2 when some version of the key is compile/runtime
	// scoped (i.e. in the compile closure), 1 when only provided
	// versions exist.
	bestRank := make(map[string]int)
	consider := func(art resolver.Artifact) {
		ck := gradleConflictKey(art.Coordinate)
		if r := gradleScopeRank(art.Scope); r > bestRank[ck] {
			bestRank[ck] = r
		}
		if curKey, ok := bestKey[ck]; ok {
			cur := out[curKey]
			if !gradleArtifactWins(art, cur) {
				return
			}
			delete(out, curKey)
		}
		bestKey[ck] = art.Coordinate
		out[art.Coordinate] = art
	}
	for _, art := range compileArts {
		consider(art)
	}
	for _, art := range providedArts {
		consider(art)
	}
	for coord, art := range out {
		// Promote to compile (not to the parent's scope): the
		// winner was provided, hence on the javac classpath, and
		// a promotion to runtime would drop it from that
		// classpath. A winner already compile/runtime scoped
		// keeps its scope.
		if bestRank[gradleConflictKey(coord)] >= gradleScopeRank(resolver.ScopeCompile) && gradleScopeRank(art.Scope) < gradleScopeRank(resolver.ScopeCompile) {
			art.Scope = resolver.ScopeCompile
			out[coord] = art
		}
	}
	return out
}

// gradleConflictKey returns the group:artifact[:classifier] of a
// box coordinate, or the raw coordinate when it does not parse.
func gradleConflictKey(coord string) string {
	c, err := resolver.ParseArtifactCoordinate(coord)
	if err != nil {
		return coord
	}
	return c.ConflictKey()
}

// gradleArtifactWins reports whether cand should replace cur as the
// single kept version of its conflict key: the higher version
// wins; on equal versions compile/runtime outranks provided, so the
// shipped copy wins the tie.
func gradleArtifactWins(cand, cur resolver.Artifact) bool {
	candCoord, err := resolver.ParseArtifactCoordinate(cand.Coordinate)
	if err != nil {
		return false
	}
	curCoord, err := resolver.ParseArtifactCoordinate(cur.Coordinate)
	if err != nil {
		return true
	}
	candVer := resolver.ParseMavenVersion(candCoord.Version)
	curVer := resolver.ParseMavenVersion(curCoord.Version)
	if candVer.GreaterThan(curVer) {
		return true
	}
	if curVer.GreaterThan(candVer) {
		return false
	}
	return gradleScopeRank(cand.Scope) > gradleScopeRank(cur.Scope)
}

func gradleScopeRank(s resolver.Scope) int {
	switch s {
	case resolver.ScopeCompile, resolver.ScopeRuntime:
		return 2
	case resolver.ScopeProvided:
		return 1
	default:
		return 0
	}
}

// gradleBoxKey builds the cache-box key for one Gradle-resolved
// artifact: the canonical coordinate — g:a:v for a plain jar,
// g:a:packaging:v otherwise, g:a:packaging:classifier:v when
// classified (F3/F6). It is the form ParseArtifactCoordinate
// understands, so the stored key parses with the right version and
// conflict key instead of the old mangled g:a:v:aar.
func gradleBoxKey(groupID, artifactID, version, extension, classifier string) string {
	if extension == "" {
		extension = "jar"
	}
	return resolver.ArtifactCoordinate{
		GroupID:    groupID,
		ArtifactID: artifactID,
		Version:    version,
		Packaging:  extension,
		Classifier: classifier,
	}.String()
}

// syncArtifacts resolves every coordinate in coords, downloads the
// artifacts and stores them in cacheBox. exclude lists artifacts to skip
// (full "g:a:v" or short "g:a" form); it is only honoured for project
// dependencies — dev dependencies pass nil. It returns the artifacts it
// stored, so callers can prune the box to exactly that set.
//
// deferPut (FIMP-6) skips the store: the caller takes the resolved
// set and stores it itself. syncArtifactsWithMaven defers BOTH of its
// calls and stores once at the end — storing after the first call
// used to leave the box half-updated when the second call failed
// (freshly resolved provided closure next to a stale compile
// closure). A failed sync now leaves the previously-good cache
// intact, like a failed single call already did.
func (dc *DepsCommand) syncArtifacts(res *resolver.ArtifactResolver, cacheBox *resolver.CacheBox, coords map[resolver.Scope][]string, exclude []string, noSources bool, deferPut bool) (map[string]resolver.Artifact, error) {
	// Two phases, in order. Phase 1 resolves every root
	// sequentially: the POM graph walk keeps shared
	// alreadyResolved/inProgress state that is not safe to run in
	// parallel, and resolving first also means the download phase
	// knows the full file list before it starts — so it can print
	// the totals up front. Phase 2 downloads the files in
	// parallel (8 workers): each download is an independent HTTP
	// fetch into the local store, whose Save is atomic (temp file
	// + rename), so concurrent downloads of different files are
	// safe. The old shape interleaved resolve and download per
	// root, which downloaded sequentially — one slow file stalled
	// the whole sync — and never knew the totals until it was
	// done.
	//
	// Live progress for the Maven path (the Gradle path streams
	// the launcher's own output instead — see
	// syncArtifactsWithGradle). One line per declared root as its
	// resolution starts, then one throttled line while the
	// transitive POM walk runs inside the root ("Resolving
	// dependencies · N resolved · <coord>", plus "Resolved N
	// dependencies in Xs" when the walk made the user wait), then
	// the totals ("N artifacts: M cached, K to download"), then a
	// live per-file summary while the downloads run. A warm sync
	// stays quiet and fast: every file cached means the download
	// phase is a no-op pass that just fills in the paths, and a
	// sub-2s resolution prints no summary at all.
	all := make(map[string]resolver.Artifact)
	// Live resolution progress (item 9): the transitive POM walk
	// inside one root used to run for minutes with only the
	// "Resolving 1/3 <root>" line and the heartbeat to show for
	// it. The resolver reports every POM it resolves; the tracker
	// turns those events into one throttled summary line and a
	// final "Resolved N dependencies in Xs" when the phase made
	// the user wait. Cleared on the way out so a reused resolver
	// never reports into a finished phase.
	resolveTrk := newResolveTracker(dc.lgr)
	res.OnPomResolved = resolveTrk.resolved
	defer func() { res.OnPomResolved = nil }()
	// Count the roots first so each line says where the sync is
	// ("Resolving 2/3 ...") instead of only naming the root —
	// a sync of several roots used to print bare names with no
	// sense of how many were left.
	totalRoots := 0
	for _, cList := range coords {
		totalRoots += len(cList)
	}
	rootIdx := 0
	for sc, cList := range coords {
		for _, coord := range cList {
			rootIdx++
			dc.lgr.Info(fmt.Sprintf("Resolving %d/%d %s", rootIdx, totalRoots, coord))
			resolved, err := res.ResolveArtifact(coord, sc, exclude)
			if err != nil {
				// Clear the live "Resolving dependencies" line
				// before the error prints: the loop's early
				// return used to skip finish(), leaving the
				// live line lingering above the error. (A
				// defer would mistime it — finish belongs
				// here, before the download phase starts.)
				resolveTrk.finish()
				return nil, err
			}
			for _, art := range resolved {
				all[art.Coordinate] = art
			}
		}
	}
	resolveTrk.finish()

	// Collapse to one version per artifact BEFORE downloading:
	// the resolver returns every version any branch declared, and
	// the App Inventor build server then picks one by hash-order
	// lottery. The old order downloaded every losing version (and
	// its -sources.jar) first and collapsed after — pure wasted
	// bandwidth on a slow link, for files that land in the local
	// cache and are never used. Roots are the coordinates this
	// sync was asked for.
	if len(all) > 0 {
		var roots []string
		for _, cList := range coords {
			roots = append(roots, cList...)
		}
		flat := make([]resolver.Artifact, 0, len(all))
		for _, art := range all {
			flat = append(flat, art)
		}
		all = make(map[string]resolver.Artifact, len(flat))
		for _, art := range resolver.DeduplicateVersions(flat, roots, coords[resolver.ScopeCompile]) {
			all[art.Coordinate] = art
		}
	}
	if len(all) > 0 {
		if err := dc.downloadArtifactsParallel(res, all, noSources); err != nil {
			return nil, err
		}
	}
	if len(all) > 0 && !deferPut {
		if err := cacheBox.PutAll(all); err != nil {
			return nil, err
		}
	}
	return all, nil
}

// wireResolverWarn routes a resolver's warnings through the
// command's Logger (lgr.Warn) instead of raw stderr — see
// ArtifactResolver.OnWarn. Call it on every resolver a command
// creates, right after NewArtifactResolver: without it, warnings
// raised mid-build or mid-sync (a missing checksum, the
// kotlinx-atomicfu fallback) print as bare "Warning: ..." lines
// with no prefix, even in --format=json mode.
func wireResolverWarn(res *resolver.ArtifactResolver, lgr *services.Logger) {
	res.OnWarn = func(msg string) { lgr.Warn(msg) }
}

// downloadArtifactsParallel downloads every artifact in all in
// parallel and fills in each ArtifactFile (and SourcesJar, unless
// noSources). The resolver is created fresh at each call site and
// never reused after this call, so setting its hooks here is
// local to this sync.
//
// It prints the totals up front — how many artifacts there are,
// how many are already cached, how many still need downloading —
// then a live per-file summary while the downloads run (see
// downloadTracker). Sources jars are best-effort editor extras,
// exactly as before: a missing sources jar is swallowed — but
// they ARE counted in the totals, separately, so the line
// never promises less network work than the sync will do.
//
// A failed download does not abort the others: every file is
// attempted, then the error lists every coordinate that failed.
// The box is only written by the caller after this returns nil,
// so a failed sync leaves the previously-good cache intact.
func (dc *DepsCommand) downloadArtifactsParallel(res *resolver.ArtifactResolver, all map[string]resolver.Artifact, noSources bool) error {
	// Deterministic order: the map above is keyed by coordinate
	// and Go iterates maps in random order, so sort once — the
	// download list, the totals and the progress lines then read
	// the same way on every run.
	list := make([]resolver.Artifact, 0, len(all))
	for _, art := range all {
		list = append(list, art)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Coordinate < list[j].Coordinate })

	cached := 0
	for _, art := range list {
		if res.IsCached(art) {
			cached++
		}
	}
	toDownload := len(list) - cached
	totals := fmt.Sprintf("%d artifact%s: %d cached, %d to download", len(list), plural(len(list)), cached, toDownload)
	if !noSources {
		// Sources jars are downloads too: the totals used to
		// hide them entirely, so a sync promising "0 to
		// download" still fetched (or 404-probed) a
		// -sources.jar per artifact. Count them separately —
		// cached (with the size already on disk; a to-fetch
		// jar's size is unknowable before the fetch), to
		// fetch, known absent, and bundled-skipped — so the
		// line promises exactly the network work ahead.
		srcCached, srcToFetch, srcKnownMissing, srcBundled := 0, 0, 0, 0
		var srcCachedBytes int64
		for _, art := range list {
			if art.Packaging == "pom" {
				continue
			}
			switch {
			case res.IsSourcesCached(art):
				srcCached++
				if fi, err := os.Stat(art.SourcesJar); err == nil {
					srcCachedBytes += fi.Size()
				}
			case res.IsBundledArtifact(art):
				srcBundled++
			case res.SourcesJarKnownMissing(art):
				srcKnownMissing++
			default:
				srcToFetch++
			}
		}
		totals += fmt.Sprintf("; sources: %d cached (%s), %d to fetch", srcCached, formatBytes(srcCachedBytes), srcToFetch)
		if srcKnownMissing > 0 {
			totals += fmt.Sprintf(", %d known absent", srcKnownMissing)
		}
		if srcBundled > 0 {
			totals += fmt.Sprintf(", %d bundled (sources skipped)", srcBundled)
		}
	}
	dc.lgr.Info(totals)

	// The tracker counts the files that will actually download,
	// not the resolved list: cached artifacts never report
	// progress, so a denominator of len(list) reads "1/105 files"
	// for a 5-file download and can never reach its own total.
	// Sources jars ride along as bonus detail (shown in flight,
	// named if slow, "+ N sources jars" in the finish line) but
	// never move the headline — see downloadTracker. The entry
	// cap is the full list, not toDownload: a cached artifact
	// whose checksum fails is re-downloaded, and its progress
	// must still get an entry (see withEntryCap).
	tracker := newDownloadTracker(dc.lgr, toDownload, false).withEntryCap(len(list))
	res.OnDownloadProgress = tracker.progress
	res.OnDownload = tracker.downloaded
	defer func() {
		res.OnDownloadProgress = nil
		res.OnDownload = nil
	}()

	type result struct {
		coord string
		art   resolver.Artifact
		err   error
	}
	jobs := make(chan resolver.Artifact)
	results := make(chan result, len(list))
	var wg sync.WaitGroup
	for i := 0; i < parallelDownloadWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for art := range jobs {
				cachedPath, err := res.DownloadArtifact(art)
				if err != nil {
					results <- result{coord: art.Coordinate, err: err}
					continue
				}
				art.ArtifactFile = cachedPath

				// Download sources as well — unless --no-sources
				// asked to skip them (they only feed the editor's
				// source attachment; the build never needs them).
				if !noSources && art.Packaging != "pom" {
					if srcPath, err := res.DownloadSourcesJar(art); err == nil && srcPath != "" {
						art.SourcesJar = srcPath
					} else if err != nil && resolver.IsDownloadStall(err) {
						// A sources jar that simply is not
						// published is normal and stays silent
						// (the missing marker records it). A
						// stalled download is not: name the
						// file loudly — but the build never
						// needs sources jars, so it proceeds
						// without this one.
						dc.lgr.Warn(fmt.Sprintf("Sources jar download stalled for %s (%v) — continuing without it; the build does not need sources jars.", art.Coordinate, err))
					}
				}
				// A SourcesJar that names a file that is not on
				// disk is a lie the box would keep telling: the
				// resolver sets it by convention at resolve time
				// (resolver.go), and a failed — or skipped —
				// download leaves it pointing at a file that was
				// never fetched. The editor-file writers then
				// warn about every such entry on every sync (7
				// identical lines per AdMob sync) with advice —
				// "run `aixfy sync`" — that can never fix it,
				// because sync never produces that file (Google
				// publishes no -sources.jar for play-services
				// artifacts). Clear it, so the writers skip the
				// attachment silently; a sources jar that IS on
				// disk stays attached.
				if art.SourcesJar != "" {
					if _, err := os.Stat(art.SourcesJar); err != nil {
						art.SourcesJar = ""
					}
				}
				results <- result{coord: art.Coordinate, art: art}
			}
		}()
	}
	for _, art := range list {
		jobs <- art
	}
	close(jobs)
	wg.Wait()
	close(results)

	var failures []string
	for r := range results {
		if r.err != nil {
			failures = append(failures, r.coord+": "+r.err.Error())
			continue
		}
		all[r.coord] = r.art
	}
	tracker.finish()
	if len(failures) > 0 {
		sort.Strings(failures)
		return fmt.Errorf("failed to download %d artifact%s: %s", len(failures), plural(len(failures)), strings.Join(failures, "; "))
	}
	return nil
}

// parallelDownloadWorkers is the number of concurrent artifact
// downloads in a sync. Eight keeps eight slow files in flight
// without opening an unreasonable number of connections to one
// host; the HTTP client has no per-host connection cap, so the
// pool is the limit.
const parallelDownloadWorkers = 8

func (dc *DepsCommand) doProjectDepsNeedSync(cfg *config.Config, projectDeps []resolver.Artifact) bool {
	if cfg == nil {
		return false
	}

	// No remote roots and every resolved file on disk: there is
	// nothing a project sync could fetch, whatever the metadata
	// says. A fresh dependency-free project has no last_sync.json
	// yet, and `aixfy sync build --dev-deps` used to fail it with
	// "project dependencies still need syncing" although the
	// project has none.
	if len(remoteConfigRoots(cfg)) == 0 {
		for _, art := range projectDeps {
			if !strings.HasSuffix(art.ArtifactFile, ".pom") {
				if _, err := os.Stat(art.ArtifactFile); os.IsNotExist(err) {
					return true
				}
			}
		}
		return false
	}

	// 1. Check if metadata of the last sync matches the current config
	metaPath := filepath.Join(dc.fs.DotAIXFYDir(), "last_sync.json")
	metaBytes, err := os.ReadFile(metaPath)
	if err == nil {
		var lastMeta SyncMetadata
		if err := json.Unmarshal(metaBytes, &lastMeta); err == nil {
			if !slicesEqual(cfg.Dependencies, lastMeta.Dependencies) ||
				!slicesEqual(cfg.SharedDeps, lastMeta.SharedDeps) ||
				!slicesEqual(cfg.ProvidedDependencies, lastMeta.ProvidedDependencies) ||
				!slicesEqual(cfg.CompileTime, lastMeta.CompileTime) ||
				!slicesEqual(cfg.Override, lastMeta.Overrides) ||
				!slicesEqual(cfg.Excludes, lastMeta.Excludes) ||
				!slicesEqual(cfg.Repositories, lastMeta.Repositories) ||
				cfg.Kotlin.Enabled != lastMeta.KotlinEnabled ||
				cfg.Kotlin.CompilerVersion != lastMeta.KotlinVersion ||
				cfg.Xtend != lastMeta.XtendEnabled ||
				cfg.Resolver != lastMeta.Resolver {
				return true // Something changed!
			}
		} else {
			return true
		}
	} else {
		return true // No last sync metadata, sync is needed
	}

	// Check if any remote dependency in config is missing from ExtensionDepsBox cache.
	// remoteConfigRoots is the same set deleteRemoteDeps deletes:
	// the five config lists plus the Xtend runtime libs the sync
	// injects when xtend is on. Checking only the config lists
	// used to miss the injected libs, so after `sync --del-remote`
	// an Xtend project skipped its re-sync (last_sync.json still
	// matched) and failed in javac with a misleading
	// missing-package error. Local .jar/.aar entries are already
	// skipped inside remoteConfigRoots.
	if dc.lib.ExtensionDepsBox != nil {
		// The box keys are parsed once into a triple set (S15):
		// boxHasCoord used to re-scan and re-parse every key for
		// every config root, O(roots x keys) with a coordinate
		// parse per key per root.
		triples := dc.boxCoordTriples(dc.lib.ExtensionDepsBox)
		for _, coord := range remoteConfigRoots(cfg) {
			if !dc.boxHasCoordWithTriples(dc.lib.ExtensionDepsBox, coord, triples) {
				return true // missing from cache!
			}
		}
	} else {
		if len(remoteConfigRoots(cfg)) > 0 {
			return true
		}
	}

	// Simple check: check if any required dependency file is missing on disk
	for _, art := range projectDeps {
		if !strings.HasSuffix(art.ArtifactFile, ".pom") {
			if _, err := os.Stat(art.ArtifactFile); os.IsNotExist(err) {
				return true
			}
		}
	}
	return false
}

// boxHasCoord reports whether the cache box holds coord. CacheBox.Get
// does a raw key lookup, but the box is keyed by the canonical
// coordinate the resolver produced (g:a:v) while aixfy.yml may spell
// the same artifact with packaging/classifier (g:a:v:aar) or extra
// whitespace — so try the raw string first, then the canonical form.
// Gradle-synced artifacts are keyed g:a:packaging:v (F3: g:a:aar:v),
// which neither lookup matches for a plain g:a:v spelling, so also
// match on the group:artifact:version triple. Legacy mangled keys
// (g:a:v:aar) parse with version "aar", so they deliberately do NOT
// match here: the next sync re-resolves and migrates them.
// Without this, doProjectDepsNeedSync re-synced on every run.
// boxCoordTriples parses every box key once into a set of
// "group:artifact:version" triples (S15): doProjectDepsNeedSync
// checks ~10 config roots against the box, and parsing every key
// per root was O(roots x keys). Legacy mangled keys (g:a:v:aar)
// parse with version "aar", so they deliberately do NOT match
// here — same rule as boxHasCoord.
func (dc *DepsCommand) boxCoordTriples(box *resolver.CacheBox) map[string]struct{} {
	triples := make(map[string]struct{}, len(box.Keys()))
	for _, k := range box.Keys() {
		if kp, err := resolver.ParseArtifactCoordinate(k); err == nil {
			triples[kp.GroupID+":"+kp.ArtifactID+":"+kp.Version] = struct{}{}
		}
	}
	return triples
}

// boxHasCoordWithTriples is boxHasCoord against a prebuilt triple
// set (S15): the set is built once per doProjectDepsNeedSync call
// instead of once per config root.
func (dc *DepsCommand) boxHasCoordWithTriples(box *resolver.CacheBox, coord string, triples map[string]struct{}) bool {
	coord = strings.TrimSpace(coord)
	if art, err := box.Get(coord); err == nil && art != nil {
		return true
	}
	if parsed, err := resolver.ParseArtifactCoordinate(coord); err == nil {
		canonical := parsed.GroupID + ":" + parsed.ArtifactID + ":" + parsed.Version
		if art, err := box.Get(canonical); err == nil && art != nil {
			return true
		}
		if _, ok := triples[canonical]; ok {
			return true
		}
	}
	return false
}

func (dc *DepsCommand) boxHasCoord(box *resolver.CacheBox, coord string) bool {
	return dc.boxHasCoordWithTriples(box, coord, dc.boxCoordTriples(box))
}

func (dc *DepsCommand) updateEclipseClasspath(provided []resolver.Artifact, extension []resolver.Artifact) error {
	// The annotation-processing strip runs BEFORE the .classpath
	// check below: .factorypath lives at the project root and does
	// not depend on .classpath existing, so a sync on a project
	// whose .classpath was deleted (or a VS Code-only project with
	// a leftover .factorypath) must still strip the refused jar's
	// wiring instead of returning early with it in place (B-R1).
	// The shared helper strips both editor files (and no-ops
	// when the jar resolves fine).
	dc.stripStaleCheckJarWiring()

	dotClasspathFile := filepath.Join(dc.fs.Cwd, ".classpath")
	if _, err := os.Stat(dotClasspathFile); os.IsNotExist(err) {
		return nil // Not an eclipse project
	}

	classes, sources := collectEditorJars(provided, extension, dc.warnOnce)

	// .classpath lib entries are project-relative by format: jars
	// inside the project stay relative, outside ones absolute.
	// (Per-jar roots in IntelliJ .idea/libraries/*.xml deliberately
	// stay absolute: $PROJECT_DIR$-relative roots were not verified
	// against a real IntelliJ import, so they are not guessed at —
	// only the local-deps directory entry uses $PROJECT_DIR$/deps.)
	content := dotClasspath(relativizePaths(dc.fs.Cwd, classes), relativizePathMap(dc.fs.Cwd, sources))
	if err := os.WriteFile(dotClasspathFile, []byte(content), 0644); err != nil {
		return err
	}

	// The annotation-processing files are SHARED with the author's
	// own Eclipse settings: .factorypath also lists their own
	// processors (Lombok, MapStruct, Dagger, ...) and the APT prefs
	// file carries their own options — so both are merged, never
	// rewritten whole: rewriting them would silently drop the
	// author's processors and options on every sync. A missing jar
	// only warns; the classpath above is already written. The
	// refused-jar strip already ran at the top of this function
	// (before the .classpath check), so a failed jar never reaches
	// the merge below — checkJar is "" then.
	checkJar, _ := dc.resolveCategoryCheckJar()
	if checkJar != "" {
		fpPath := filepath.Join(dc.fs.Cwd, ".factorypath")
		existing, _ := os.ReadFile(fpPath)
		merged, err := mergeFactorypath(existing, checkJar)
		if err != nil {
			if dc.lgr != nil {
				dc.warn(fmt.Sprintf("Could not merge the category check into .factorypath (%v) — leaving the file unchanged; the build still enforces the category rule.", err))
			}
		} else if err := os.WriteFile(fpPath, merged, 0644); err != nil {
			return err
		}
		settingsDir := filepath.Join(dc.fs.Cwd, ".settings")
		if err := os.MkdirAll(settingsDir, 0755); err != nil {
			return err
		}
		prefsPath := filepath.Join(settingsDir, "org.eclipse.jdt.apt.core.prefs")
		prefsExisting, _ := os.ReadFile(prefsPath)
		if err := os.WriteFile(prefsPath, mergeAptPrefs(prefsExisting), 0644); err != nil {
			return err
		}
	}
	return nil
}

// checkEditorJar stats a jar that is about to be written into an
// editor file. A missing jar is a stale box entry (B8-03/B8R3-01 —
// a deleted cache, an interrupted sync): it must never land in an
// editor file, and neither must its sources jar, so the caller
// skips the artifact when this returns false. The warning names
// the coordinate and the dead path, in create's wording for
// provided-deps box entries. warn is nil-safe; ClassesJar() itself
// only computes the path, so this is the check that makes a
// "classes-jar-present" branch actually mean the file is there.
func checkEditorJar(coord, jar string, provided bool, warn func(string)) bool {
	if _, err := os.Stat(jar); err == nil {
		return true
	}
	if warn != nil {
		if provided {
			warn(fmt.Sprintf("skipping provided %s: %s does not exist — run `aixfy sync`", coord, jar))
		} else {
			warn(fmt.Sprintf("Skipping dependency %s in editor files: %s does not exist — run `aixfy sync`", coord, jar))
		}
	}
	return false
}

// checkEditorSourcesJar stats a sources jar that is about to be
// attached to a binary jar in an editor file (B8R4-02): the binary
// guard above does not cover it, so a live binary with a dead
// sources jar used to land as a dead <SOURCES> root in IntelliJ
// and a dead sourcepath in Eclipse, with no warning — while
// `create` skipped it with a warning and the VS Code writer
// skipped it silently, so the three editors disagreed after one
// `ide` run. A missing sources jar is skipped with a warning in
// create's wording (B8-03) and attached only when it exists. warn
// is nil-safe.
func checkEditorSourcesJar(coord, sourcesJar string, provided bool, warn func(string)) bool {
	if _, err := os.Stat(sourcesJar); err == nil {
		return true
	}
	if warn != nil {
		if provided {
			warn(fmt.Sprintf("skipping provided %s sources jar: %s does not exist — run `aixfy sync`", coord, sourcesJar))
		} else {
			warn(fmt.Sprintf("Skipping dependency %s sources jar in editor files: %s does not exist — run `aixfy sync`", coord, sourcesJar))
		}
	}
	return false
}

// collectEditorJars gathers the classes jars (deduped, provided first)
// and the binary-jar -> sources-jar map for the IntelliJ/Eclipse
// editor files, from the same artifact lists the update* calls take.
// A "pom" artifact carries no classes and is skipped outright (C1,
// like the IntelliJ sites). Any other ClassesJar() failure is warned
// about through warn (A-P2-11) instead of silently dropping the
// artifact from the editor classpath — a nil warn keeps the old
// silent behaviour for callers that cannot log.
func collectEditorJars(provided, extension []resolver.Artifact, warn func(string)) ([]string, map[string]string) {
	var classes []string
	sources := make(map[string]string)
	seen := make(map[string]bool)
	add := func(arts []resolver.Artifact, provided bool) {
		for _, art := range arts {
			if art.Packaging == "pom" {
				continue // pom marker (C1): no classes of its own
			}
			jar, err := art.ClassesJar()
			if err != nil {
				if warn != nil {
					warn(fmt.Sprintf("Skipping dependency %s in editor files: %v", art.Coordinate, err))
				}
				continue
			}
			// B8R3-01: ClassesJar() succeeding does not mean the
			// file is there — a stale box entry resolves to a
			// dead path. Skip it (warned, naming the dead
			// path) instead of writing it into .classpath,
			// and never attach its sources jar either: the
			// sources attach below runs only when the binary
			// jar survived this check.
			if !checkEditorJar(art.Coordinate, jar, provided, warn) {
				continue
			}
			jar = filepath.ToSlash(jar)
			if seen[jar] {
				continue
			}
			seen[jar] = true
			classes = append(classes, jar)
			// B8R4-02: a sources jar is only attached when it
			// is on disk (same guard as create, B8-03) — a
			// live binary with a dead sources jar used to
			// land as a dead <SOURCES>/sourcepath entry.
			if art.SourcesJar != "" && checkEditorSourcesJar(art.Coordinate, art.SourcesJar, provided, warn) {
				sources[jar] = filepath.ToSlash(art.SourcesJar)
			}
		}
	}
	add(provided, true)
	add(extension, false)
	return classes, sources
}

// editorParamName is the module name for the IntelliJ/Eclipse files:
// an existing .iml file's name wins (renaming it would break the
// modules.xml link), otherwise the project directory's param-case name.
func (dc *DepsCommand) editorParamName() string {
	if entries, err := os.ReadDir(filepath.Join(dc.fs.Cwd, ".idea")); err == nil {
		for _, e := range entries {
			if filepath.Ext(e.Name()) == ".iml" {
				return strings.TrimSuffix(e.Name(), ".iml")
			}
		}
	}
	return toParamCase(filepath.Base(filepath.Clean(dc.fs.Cwd)))
}

// writeEditorFileIfMissing writes content to path only when the file
// does not exist yet; existing files (possibly user-edited) are left
// alone. A write error is returned.
func writeEditorFileIfMissing(path, content string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0644)
}

// ensureEditorFiles creates the IntelliJ/Eclipse editor files a project
// is missing, so `aixfy ide` and `aixfy sync` never silently skip a
// project that never had them (or lost one file). Files that already
// exist are left alone — the update* calls that run right after this
// rewrite their contents from the resolved dependencies. The Kotlin
// facet follows the project config. editor filters which set is
// created (editorIntellij / editorEclipse / editorAll — see ide_cmd.go);
// `aixfy sync` and migrate always pass editorAll.
func (dc *DepsCommand) ensureEditorFiles(provided, extension []resolver.Artifact, editor int) error {
	projectDir := dc.fs.Cwd
	paramName := dc.editorParamName()

	kotlin := false
	var cfg *config.Config
	if c, err := config.LoadConfig(dc.fs.ConfigFile()); err == nil && c != nil {
		kotlin = c.Kotlin.Enabled
		cfg = c
	}

	wantIntellij := editor == editorIntellij || editor == editorAll
	wantEclipse := editor == editorEclipse || editor == editorAll

	// The category check runs at typing time through the editors'
	// annotation-processing config (see apt.go). Resolve the jar
	// once for both editors below; a missing jar only warns (see
	// categoryCheckJar), and the files are then skipped. A
	// refused jar strips the stale wiring from BOTH editor files
	// first (B-R1): migrate calls this function and never calls
	// the update* functions, so without the strip here a migrated
	// project would carry the refused jar's wiring across — and
	// the same holds for a sync on a project without .classpath.
	var checkJar string
	if wantIntellij || wantEclipse {
		dc.stripStaleCheckJarWiring()
		checkJar, _ = dc.resolveCategoryCheckJar()
	}

	if wantIntellij {
		ideaDir := filepath.Join(projectDir, ".idea")
		libsDir := filepath.Join(ideaDir, "libraries")
		if err := os.MkdirAll(libsDir, 0755); err != nil {
			return err
		}

		// Provided jars/sources for provided-deps.xml.
		var providedJars []string
		var providedSources []string
		for _, art := range provided {
			if art.Packaging == "pom" {
				continue // pom marker (C1): no classes of its own
			}
			jar, err := art.ClassesJar()
			if err == nil {
				// B8R3-01: same guard as create (B8-03) — a
				// stale box entry must not land in
				// provided-deps.xml, and its sources jar
				// must not be attached to a skipped binary
				// (the attach below runs only when the
				// binary survived this check).
				if !checkEditorJar(art.Coordinate, jar, true, dc.warnOnce) {
					continue
				}
				providedJars = append(providedJars, filepath.ToSlash(jar))
				// B8R4-02: attach the sources jar only when
				// it exists on disk (same guard as create,
				// B8-03) — a dead sources jar used to land
				// in provided-deps.xml as a dead <SOURCES>
				// root with no warning.
				if art.SourcesJar != "" && checkEditorSourcesJar(art.Coordinate, art.SourcesJar, true, dc.warnOnce) {
					providedSources = append(providedSources, filepath.ToSlash(art.SourcesJar))
				}
			} else if dc.lgr != nil {
				// NEW-11: a ClassesJar failure must be loud, not
				// a silent drop from provided-deps.xml — the same
				// warn pattern A-P2-11 used in collectEditorJars.
				dc.warn(fmt.Sprintf("Skipping dependency %s in editor files: %v", art.Coordinate, err))
			}
		}

		libNames := []string{"provided-deps", "local-deps"}
		for _, lib := range extension {
			if lib.Packaging == "pom" {
				continue // pom marker (C1): no library XML is ever written for it
			}
			libNames = append(libNames, lib.Coordinate)
		}

		// A-IMP-4: the IntelliJ level follows the project's
		// configured java_version (8 when unset), not a hardcoded 8.
		ijLevel := intellijJavaLevel(cfg, dc.fs)
		if err := writeEditorFileIfMissing(filepath.Join(ideaDir, "misc.xml"), ijMiscXml(ijLevel)); err != nil {
			return err
		}
		if err := writeEditorFileIfMissing(filepath.Join(libsDir, "local-deps.xml"), ijLocalDepsXml); err != nil {
			return err
		}
		if err := writeEditorFileIfMissing(filepath.Join(libsDir, "provided-deps.xml"), ijProvidedDepsXml(providedJars, providedSources)); err != nil {
			return err
		}
		if err := writeEditorFileIfMissing(filepath.Join(ideaDir, paramName+".iml"), ijImlXml(libNames, kotlin, ijLevel)); err != nil {
			return err
		}
		if err := writeEditorFileIfMissing(filepath.Join(ideaDir, "modules.xml"), ijModulesXml(paramName)); err != nil {
			return err
		}
		if checkJar != "" {
			if err := writeEditorFileIfMissing(filepath.Join(ideaDir, "compiler.xml"), ijCompilerXml(checkJar, paramName)); err != nil {
				return err
			}
		}
	}

	if wantEclipse {
		// Eclipse files.
		if err := writeEditorFileIfMissing(filepath.Join(projectDir, ".project"), dotProject(paramName)); err != nil {
			return err
		}
		classes, sources := collectEditorJars(provided, extension, dc.warnOnce)
		if err := writeEditorFileIfMissing(filepath.Join(projectDir, ".classpath"), dotClasspath(relativizePaths(projectDir, classes), relativizePathMap(projectDir, sources))); err != nil {
			return err
		}
		if checkJar != "" {
			if err := writeEditorFileIfMissing(filepath.Join(projectDir, ".factorypath"), dotFactorypath(checkJar)); err != nil {
				return err
			}
			if err := writeEditorFileIfMissing(filepath.Join(projectDir, ".settings", "org.eclipse.jdt.apt.core.prefs"), aptPrefsContent); err != nil {
				return err
			}
		}
	}
	return nil
}

func (dc *DepsCommand) updateIntellijLibIndex(provided []resolver.Artifact, extension []resolver.Artifact) error {
	// The refused-jar strip runs before the .idea check, like the
	// Eclipse side: .factorypath does not live under .idea, so a
	// project with no .idea at all can still carry stale
	// .factorypath wiring (B-R1). The helper strips both files
	// (and no-ops when the jar resolves fine).
	dc.stripStaleCheckJarWiring()

	ideaDir := filepath.Join(dc.fs.Cwd, ".idea")
	if _, err := os.Stat(ideaDir); os.IsNotExist(err) {
		return nil // Not an IntelliJ project
	}

	// Create provided-deps.xml
	var providedJars []string
	var providedSources []string
	for _, art := range provided {
		if art.Packaging == "pom" {
			continue // pom marker (C1): no classes of its own
		}
		jar, err := art.ClassesJar()
		if err == nil {
			// B8R3-01: same guard as create (B8-03) — a stale
			// box entry must not land in provided-deps.xml,
			// and its sources jar must not be attached to a
			// skipped binary (the attach below runs only
			// when the binary survived this check).
			if !checkEditorJar(art.Coordinate, jar, true, dc.warnOnce) {
				continue
			}
			providedJars = append(providedJars, filepath.ToSlash(jar))
			// B8R4-02: attach the sources jar only when it
			// exists on disk (same guard as create, B8-03).
			if art.SourcesJar != "" && checkEditorSourcesJar(art.Coordinate, art.SourcesJar, true, dc.warnOnce) {
				providedSources = append(providedSources, filepath.ToSlash(art.SourcesJar))
			}
		} else {
			dc.warn(fmt.Sprintf("Skipping provided dependency %s in IntelliJ lib index: %v", art.Coordinate, err))
		}
	}

	libsDir := filepath.Join(ideaDir, "libraries")
	if err := os.MkdirAll(libsDir, 0755); err != nil {
		return err
	}

	// Library files this run generates; any other *.xml in the folder
	// is stale (e.g. a bumped version's old file) and is pruned below.
	keepLibs := map[string]bool{"provided-deps.xml": true, "local-deps.xml": true}

	// Kotlin facet follows the project config, not the dep list.
	kotlin := false
	var cfg *config.Config
	if c, err := config.LoadConfig(dc.fs.ConfigFile()); err == nil && c != nil {
		kotlin = c.Kotlin.Enabled
		cfg = c
	}

	provFile := filepath.Join(libsDir, "provided-deps.xml")
	if err := os.WriteFile(provFile, []byte(ijProvidedDepsXml(providedJars, providedSources)), 0644); err != nil {
		return err
	}

	// The local-deps library is named "local-deps" (create.go, and
	// the library file itself); "deps" named nothing, so the .iml
	// used to reference a library that did not exist.
	libNames := []string{"provided-deps", "local-deps"}

	// Create XML for each project dependency
	// usedLibFiles tracks which coordinate owns each generated
	// library file name, so a folded-name collision can be
	// disambiguated (B2-L6) instead of overwriting.
	usedLibFiles := make(map[string]string)
	for _, lib := range extension {
		if lib.Packaging == "pom" {
			continue // pom marker (C1): no classes of its own, no library XML
		}

		cJar, err := lib.ClassesJar()
		if err != nil {
			// Do not silently drop it: warn, and do NOT prune its
			// library XML as stale below (keepLibs is only set on
			// success, so the old file survives for the next sync).
			dc.warn(fmt.Sprintf("Skipping dependency %s in IntelliJ lib index: %v", lib.Coordinate, err))
			continue
		}

		// B8R3-01: a stale box entry (dead classes.jar) must
		// not get a library XML, and its sources jar must not
		// be attached to a skipped binary — same guard as
		// create (B8-03), same warn-and-skip shape as the
		// ClassesJar failure above.
		if !checkEditorJar(lib.Coordinate, cJar, false, dc.warnOnce) {
			continue
		}

		sourcesPart := ""
		// B8R4-02: attach the sources jar only when it exists
		// on disk (same guard as create, B8-03) — a dead
		// sources jar used to land in the library XML as a
		// dead <SOURCES> root with no warning.
		if lib.SourcesJar != "" && checkEditorSourcesJar(lib.Coordinate, lib.SourcesJar, false, dc.warnOnce) {
			sourcesPart = `<root url="jar://` + filepath.ToSlash(lib.SourcesJar) + `!/" />`
		}

		content := intellijLibXMLMarker + `<component name="libraryTable">
  <library name="` + xmlEscape(lib.Coordinate) + `">
    <CLASSES>
      <root url="jar://` + filepath.ToSlash(cJar) + `!/" />
    </CLASSES>
    <SOURCES>
      ` + sourcesPart + `
    </SOURCES>
    <JAVADOC />
  </library>
</component>
`
		// The file name folds the coordinate (':' and '.' become
		// '_'), collision-proofed in intellijLibFileName (B2-L6).
		// A local dep in a sub-directory (deps/a/foo.aar) names
		// its library file .idea/libraries/a/foo_aar.xml —
		// create the parent directory first, or the write fails
		// with "no such file or directory".
		fileName := intellijLibFileName(lib.Coordinate, usedLibFiles)
		xmlFile := filepath.Join(libsDir, fileName+".xml")
		if err := os.MkdirAll(filepath.Dir(xmlFile), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(xmlFile, []byte(content), 0644); err != nil {
			return err
		}
		keepLibs[fileName+".xml"] = true
		libNames = append(libNames, lib.Coordinate)
	}

	// Prune library files the tool generated for deps that are gone.
	// Only files the tool itself generated are touched (B2-L7):
	// the name pattern alone cannot tell a generated file from a
	// hand-added (or IntelliJ-UI-added) one, so a file is pruned
	// only when its content carries the aixfy marker — the old
	// regex-only guard deleted hand-added files with no log line,
	// against the comment's own guarantee. Files generated by
	// older aixfy versions carry no marker and are left alone:
	// they linger, but the .iml no longer references them, and
	// deleting user state is worse than leaving a stale file.
	// The walk is recursive: a local dep in a sub-directory names
	// its file .idea/libraries/<sub>/<name>.xml, so a flat listing
	// would never see its stale file.
	if err := filepath.Walk(libsDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(info.Name(), ".xml") {
			return nil
		}
		rel, err := filepath.Rel(libsDir, path)
		if err != nil {
			return nil
		}
		if keepLibs[filepath.ToSlash(rel)] {
			return nil
		}
		if !generatedLibXMLRe.MatchString(info.Name()) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), intellijLibXMLMarker) {
			return nil
		}
		dc.info(fmt.Sprintf("Removing stale IntelliJ library file %s (dependency no longer in the project).", filepath.ToSlash(rel)))
		return os.Remove(path)
	}); err != nil {
		return err
	}

	// Update the .iml file, creating it when the project has .idea but
	// no module file yet (ensureEditorFiles normally creates it first;
	// this covers direct callers too).
	files, err := os.ReadDir(ideaDir)
	if err != nil {
		return err
	}

	var imlFile string
	for _, f := range files {
		if filepath.Ext(f.Name()) == ".iml" {
			imlFile = filepath.Join(ideaDir, f.Name())
			break
		}
	}

	if imlFile == "" {
		imlFile = filepath.Join(ideaDir, dc.editorParamName()+".iml")
	}

	// A-IMP-4: the .iml is rewritten on every sync, so its Kotlin
	// facet platform follows the configured java_version too.
	if err := os.WriteFile(imlFile, []byte(ijImlXml(libNames, kotlin, intellijJavaLevel(cfg, dc.fs))), 0644); err != nil {
		return err
	}

	// Refresh the annotation-processing profile in compiler.xml:
	// the check jar path is machine-specific, so a fresh clone (or
	// a moved install) rewrites it here, and an IntelliJ-generated
	// compiler.xml gains the profile by merge — the file's other
	// settings are preserved. The refresh only warns on failure
	// (see refreshCompilerXml), never fails the sync. The
	// refused-jar strip already ran at the top of this function,
	// so a failed jar never reaches the merge below — checkJar is
	// "" then.
	checkJar, _ := dc.resolveCategoryCheckJar()
	if checkJar != "" {
		refreshCompilerXml(ideaDir, checkJar, dc.editorParamName(), dc.warn)
	}
	return nil
}

// intellijLibXMLMarker marks a library XML file as generated by
// aixfy: it is the first line of every per-dependency library file
// updateIntellijLibIndex writes, and the prune step deletes only
// files carrying it (B2-L7). IntelliJ tolerates the leading comment;
// nothing in the repo re-parses these files.
const intellijLibXMLMarker = "<!-- Generated by aixfy: `aixfy sync` regenerates this file. -->\n"

// intellijLibFileName folds a Maven coordinate into the library XML
// file name (relative to .idea/libraries, subdirectories kept:
// ':' and '.' become '_'). The fold is not injective — ':' and '.'
// both become '_', so com.example:foo:1.0 and com:example.foo:1.0
// fold to the same name — and the second writer used to overwrite
// the first's library definition while the .iml still listed both
// (B2-L6). When the folded name is already owned by another
// coordinate, the file name gains a short hash of the full
// coordinate, so the two files can never collide; the hash is
// lengthened if even that collides. used maps file names to the
// coordinate that owns them. The .iml references libraries by
// their <library name> (the coordinate), not by file name, so the
// renamed file changes nothing IntelliJ sees.
func intellijLibFileName(coord string, used map[string]string) string {
	base := strings.NewReplacer(":", "_", ".", "_").Replace(coord)
	if owner, taken := used[base]; !taken || owner == coord {
		used[base] = coord
		return base
	}
	sum := sha256.Sum256([]byte(coord))
	hash := hex.EncodeToString(sum[:])
	for _, n := range []int{8, 16, 32, 64} {
		cand := base + "-" + hash[:n]
		if owner, taken := used[cand]; !taken || owner == coord {
			used[cand] = coord
			return cand
		}
	}
	// Unreachable in practice (a full-SHA-256 collision): keep the
	// longest form rather than overwriting another library.
	used[base+"-"+hash] = coord
	return base + "-" + hash
}

// generatedLibXMLRe matches the *.xml names updateIntellijLibIndex
// generates from a Maven coordinate (':' and '.' become '_').
// The '+' is part of the alphabet too: a legal Maven version such as
// 1.0.0+build survives cleanName unchanged, and the old pattern never
// matched it, so its stale library XML was never pruned.
var generatedLibXMLRe = regexp.MustCompile(`^[A-Za-z0-9_\-+]+\.xml$`)

// xmlEscape escapes a value for use inside an XML attribute: a
// coordinate from a hand-written aixfy.yml entry can contain '"' or
// '<', which would otherwise produce malformed library XML.
func xmlEscape(s string) string {
	var buf strings.Builder
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// Tree connectors
const (
	ConnectorSibling     = "├─"
	ConnectorLastSibling = "└─"
	ConnectorChildDeps   = "┬"
	ConnectorHorizontal  = "─"
	ConnectorVertical    = "│"
	ConnectorEmpty       = " "
)

// RunTree displays the dependency hierarchy.
func (dc *DepsCommand) RunTree() int {
	cfg, err := config.LoadConfig(dc.fs.ConfigFile())
	if err != nil {
		// Name the reason like RunOutdated does: the bare message
		// left the user guessing whether the file was missing,
		// unreadable or malformed (final CLI audit 2026-11-23).
		dc.lgr.Err(fmt.Sprintf("Failed to load the config file aixfy.yml: %v", err))
		return 1
	}
	dc.fs.SetJavaHome(cfg.JavaHome)

	// Print root directory name
	dc.lgr.Log(color.New(color.FgCyan, color.Bold).Sprint(filepath.Base(dc.fs.Cwd)))

	// Print local deps
	var directLocal []string
	var providedLocal []string
	for _, dep := range append(append([]string(nil), cfg.Dependencies...), cfg.SharedDeps...) {
		if services.HasExtFold(dep, ".jar") || services.HasExtFold(dep, ".aar") {
			directLocal = append(directLocal, dep)
		}
	}
	for _, dep := range cfg.ProvidedDependencies {
		if services.HasExtFold(dep, ".jar") || services.HasExtFold(dep, ".aar") {
			providedLocal = append(providedLocal, dep)
		}
	}

	remoteExtDepIndex, _ := dc.lib.ExtensionDependencies(cfg, false, true, false)
	noRemoteDeps := len(remoteExtDepIndex) == 0

	// A box synced before the Gradle graph fix carries no
	// Dependencies edges at all, so the tree below would print every
	// module as a root. Say so once, instead of showing a flat tree
	// with no explanation — one `aixfy sync` refreshes the box with
	// edges, and the tree then nests transitives under their parents.
	// But an edgeless box is not always stale: a project whose
	// direct dependencies have no transitives of their own (gson is
	// the classic case — it depends on nothing) legitimately has no
	// edges at all, and warning after every fresh sync cried wolf
	// (M-2). Only warn when the box holds an artifact that is not a
	// declared root: such an artifact can only have arrived as a
	// transitive, so transitives present with no edges means the
	// graph really is stale. A leaf-only project has no such
	// artifact, and its flat tree is correct.
	if !noRemoteDeps {
		hasEdges := false
		hasNonRoot := false
		for _, art := range remoteExtDepIndex {
			if len(art.Dependencies) > 0 {
				hasEdges = true
			}
			if !isTreeRoot(art.Coordinate, cfg) {
				hasNonRoot = true
			}
		}
		if !hasEdges && hasNonRoot {
			dc.lgr.Warn("dependency graph has no edges (this box was synced before the Gradle graph fix) — run `aixfy sync` once to refresh it, then the tree shows transitives nested under their parents")
		}
	}

	localGraph := dc.buildLocalDepGraph(directLocal, false, noRemoteDeps && len(providedLocal) == 0)
	if localGraph != "" {
		dc.lgr.Log(localGraph)
	}

	localProvGraph := dc.buildLocalDepGraph(providedLocal, true, noRemoteDeps)
	if localProvGraph != "" {
		dc.lgr.Log(localProvGraph)
	}

	// Print remote deps
	var requiredRemote []resolver.Artifact
	for _, art := range remoteExtDepIndex {
		if isDirectDep(art.Coordinate, cfg) {
			requiredRemote = append(requiredRemote, art)
		}
	}

	alreadyPrinted := make(map[string]bool)

	for i, dep := range requiredRemote {
		isLast := i == len(requiredRemote)-1
		tree := dc.buildRemoteDepsGraph(dep, remoteExtDepIndex, isLast, "", alreadyPrinted)
		dc.lgr.Log(strings.TrimRight(tree, "\n"))
	}

	return 0
}

// isDirectDep reports whether a coordinate is a direct root of the
// project — listed under dependencies, shared_deps,
// provided_dependencies or compile_time. Shared roots used to be
// missing here, so `aixfy deps tree` printed nothing at all for a
// project whose only roots were shared_deps (J15). Coordinates are
// compared by group:artifact, not by full version: conflict
// resolution keeps the highest version, so a root declared as
// 2.10.1 whose transitive branch wants 2.11.0 resolves to 2.11.0 —
// and the old group:artifact:version comparison hid that winner
// from the tree entirely (it appeared nowhere as a root, only
// nested under the transitive parent, if at all). The resolved
// winner of a declared root is still the root. AAR roots are
// covered the same way: the box keys them g:a:aar:v while
// aixfy.yml lists them as g:a:v.
func isDirectDep(coord string, cfg *config.Config) bool {
	c, err := resolver.ParseArtifactCoordinate(coord)
	if err != nil {
		return false
	}
	for _, dep := range append(append(append(append([]string(nil), cfg.Dependencies...), cfg.SharedDeps...), cfg.ProvidedDependencies...), cfg.CompileTime...) {
		if d, err := resolver.ParseArtifactCoordinate(dep); err == nil &&
			d.GroupID == c.GroupID && d.ArtifactID == c.ArtifactID {
			return true
		}
	}
	return false
}

// isTreeRoot reports whether a box artifact is a declared root of
// the project for the stale-graph warning (M-2): a direct
// dependency, or an `override:` replacement. A replacement is a
// sync root too — its group:artifact is the override entry itself
// — so an edgeless box holding only roots and their replacements
// is a genuinely flat graph, not a stale one.
func isTreeRoot(coord string, cfg *config.Config) bool {
	if isDirectDep(coord, cfg) {
		return true
	}
	c, err := resolver.ParseArtifactCoordinate(coord)
	if err != nil {
		return false
	}
	for _, dep := range cfg.Override {
		if d, err := resolver.ParseArtifactCoordinate(dep); err == nil &&
			d.GroupID == c.GroupID && d.ArtifactID == c.ArtifactID {
			return true
		}
	}
	return false
}

func (dc *DepsCommand) buildLocalDepGraph(deps []string, isProvided bool, isLastSection bool) string {
	var sb strings.Builder
	for i, dep := range deps {
		isLast := i == len(deps)-1 && isLastSection
		connector := ConnectorSibling
		if isLast {
			connector = ConnectorLastSibling
		}
		scope := "compile"
		if isProvided {
			scope = "provided"
		}
		fmt.Fprintf(&sb, "%s── %s %s\n", connector, color.BlueString(dep), color.New(color.FgHiBlack).Sprintf("(%s, local)", scope))
	}
	return sb.String()
}

func (dc *DepsCommand) buildRemoteDepsGraph(
	art resolver.Artifact,
	index []resolver.Artifact,
	isLast bool,
	prefix string,
	alreadyPrinted map[string]bool,
) string {
	connector := prefix
	if isLast {
		connector += ConnectorLastSibling
	} else {
		connector += ConnectorSibling
	}
	connector += ConnectorHorizontal

	hasDeps := len(art.Dependencies) > 0
	printKey := art.Coordinate + "@" + string(art.Scope)
	isPrinted := alreadyPrinted[printKey]

	if hasDeps && !isPrinted {
		connector += ConnectorChildDeps
	} else {
		connector += ConnectorHorizontal
	}
	connector += ConnectorEmpty

	var label string
	if art.Scope == resolver.ScopeRuntime {
		label = color.GreenString(art.GroupId()) + color.New(color.FgHiBlack).Sprint(":") +
			color.GreenString(art.ArtifactId()) + color.New(color.FgHiBlack).Sprint(":") +
			color.GreenString(art.VersionStr()) + color.New(color.FgHiBlack).Sprint(" (runtime)")
	} else if art.Scope == resolver.ScopeCompile {
		label = color.BlueString(art.GroupId()) + color.New(color.FgHiBlack).Sprint(":") +
			color.BlueString(art.ArtifactId()) + color.New(color.FgHiBlack).Sprint(":") +
			color.BlueString(art.VersionStr()) + color.New(color.FgHiBlack).Sprint(" (compile)")
	} else {
		label = color.MagentaString(art.GroupId()) + color.New(color.FgHiBlack).Sprint(":") +
			color.MagentaString(art.ArtifactId()) + color.New(color.FgHiBlack).Sprint(":") +
			color.MagentaString(art.VersionStr()) + color.New(color.FgHiBlack).Sprint(" (provided)")
	}

	connector += label

	if isPrinted && hasDeps {
		connector = color.New(color.Italic).Sprint(connector) + " " + color.New(color.Italic, color.FgHiBlack).Sprint("*")
	}
	connector += "\n"

	if isPrinted {
		return connector
	}

	alreadyPrinted[printKey] = true

	for i, childCoord := range art.Dependencies {
		childIsLast := i == len(art.Dependencies)-1

		newPrefix := prefix
		if isLast {
			newPrefix += ConnectorEmpty + "  "
		} else {
			newPrefix += ConnectorVertical + "  "
		}

		// Find child artifact in index
		var childArt *resolver.Artifact
		for idx := range index {
			if index[idx].Coordinate == childCoord {
				childArt = &index[idx]
				break
			}
		}

		if childArt != nil {
			connector += dc.buildRemoteDepsGraph(*childArt, index, childIsLast, newPrefix, alreadyPrinted)
		}
	}

	return connector
}

// syncArtifactsWithMaven resolves project dependencies with the built-in
// Maven. Used directly when resolver is "maven", and as a fallback
// when the Gradle launcher jar is unavailable.
// dropOverriddenSyncRoots removes from the sync root lists every
// root an `override:` entry replaces, so the sync resolves the
// replacement's transitive closure instead of the declared
// version's.
//
// D-P2-11 (decision — (a), the re-walk, at sync time): the
// replacement's POM tree WAS already walked — every override
// coordinate is a sync root — but DeduplicateVersions then kept
// only the highest version per conflict key, so the declared
// version's closure won and the replacement's own transitive deps
// were pruned from the box. When the replacement was nevertheless
// in the box (the Gradle resolver puts it there: compile and
// provided resolve in separate configurations, so the older
// version survives as provided while the declared newer version
// survives as compile — or a stale box held it), the build
// substituted it into the flat list and shipped the declared
// version's closure under the replacement's version: the
// replacement's own transitives missing, the declared version's
// unneeded ones present, silently.
//
// A build-time re-walk was rejected as the fix: it would need
// network POM resolution inside applyOverrides, a deliberately
// lenient helper called from read-only commands too, and the
// replacement's true closure is not recoverable from the box
// anyway (its stored edges were rewritten to the winning — i.e.
// declared — versions at sync time). The sync is the one place
// that walks POM trees, so the fix belongs here: with the
// declared root gone, the override coordinate is the only root
// for its group:artifact, the resolver walks the replacement's
// POM tree, and DeduplicateVersions keeps that closure. The
// override entry itself stays (as a provided-scope root); only
// the declared roots it replaces are dropped, from both lists —
// the declared library may sit under dependencies: (compile) or
// provided_dependencies:/compile_time:/shared_deps: (provided).
// Scope is unaffected: ExtensionDependencies forces compile scope
// for direct compile roots from the config, not from the box.
//
// When the replacement still cannot win — another root (or its
// transitive) requires a newer version of the same library — the
// box holds the winner, not the replacement, and ValidateOverrides
// fails loudly naming it, exactly as before. An override to a
// newer version is unchanged (it already won); a same-version
// override is a no-op. File overrides are untouched: a local jar
// has no POM to walk, so there is no closure to re-walk, and the
// J16 local-file workflow keeps working as before.
func dropOverriddenSyncRoots(cfg *config.Config, coords, providedCoords []string) ([]string, []string) {
	if cfg == nil || len(cfg.Override) == 0 {
		return coords, providedCoords
	}
	overridden := make(map[string]bool)
	// Roots spelled at exactly the override version are the
	// override entries themselves (appended to the provided list
	// above) — they stay; only roots at another version of the
	// same library are dropped.
	keepVersions := make(map[string]bool)
	for _, entry := range cfg.Override {
		if services.HasExtFold(entry, ".jar") || services.HasExtFold(entry, ".aar") {
			continue
		}
		if c, err := resolver.ParseArtifactCoordinate(entry); err == nil {
			overridden[c.GroupID+":"+c.ArtifactID] = true
			keepVersions[c.GroupID+":"+c.ArtifactID+":"+c.Version] = true
		}
	}
	if len(overridden) == 0 {
		return coords, providedCoords
	}
	drop := func(list []string) []string {
		out := list[:0]
		for _, dep := range list {
			if c, err := resolver.ParseArtifactCoordinate(dep); err == nil && overridden[c.GroupID+":"+c.ArtifactID] && !keepVersions[c.GroupID+":"+c.ArtifactID+":"+c.Version] {
				continue
			}
			out = append(out, dep)
		}
		return out
	}
	return drop(coords), drop(providedCoords)
}

// projectSyncCoords collects the remote roots a project sync must
// resolve: compile roots first, provided roots second. Local
// .jar/.aar entries need no download — they resolve from deps/
// directly — so they are left out. A project with no remote roots
// at all (no dependencies, shared_deps, provided_dependencies,
// compile_time or override entries, and no Xtend runtime injection)
// syncs nothing: the caller skips both resolvers entirely. Kept as
// a pure function so the skip decision is unit-testable without
// spawning a resolver.
func projectSyncCoords(cfg *config.Config) (compile, provided []string) {
	for _, dep := range cfg.Dependencies {
		if !services.HasExtFold(dep, ".jar") && !services.HasExtFold(dep, ".aar") {
			compile = append(compile, dep)
		}
	}
	// With `xtend: true` the two runtime libraries the generated
	// code may need resolve as ordinary compile deps, so they land
	// on the compile classpath and merge into AndroidRuntime.jar
	// (MIT's runtime does not provide them). They are injected here
	// — not written into aixfy.yml — so the user never has to list
	// them, and a project that already declares one of them keeps
	// its own version (the sync dedupes by coordinate). An Xtend
	// project therefore always has something to sync, even with an
	// empty `dependencies:` list.
	if cfg.Xtend {
		compile = append(compile, services.XtendRuntimeLibCoords()...)
	}
	// Shared dependencies resolve through the same resolver as
	// `dependencies:` — they are runtime deps, just shipped whole
	// instead of merged — so they sync here too. (A shared dep that
	// is also in `dependencies:` is the same coordinate twice; the
	// sync dedupes by coordinate.)
	for _, dep := range cfg.SharedDeps {
		if !services.HasExtFold(dep, ".jar") && !services.HasExtFold(dep, ".aar") {
			compile = append(compile, dep)
		}
	}
	for _, dep := range cfg.ProvidedDependencies {
		if !services.HasExtFold(dep, ".jar") && !services.HasExtFold(dep, ".aar") {
			provided = append(provided, dep)
		}
	}
	for _, dep := range cfg.CompileTime {
		if !services.HasExtFold(dep, ".jar") && !services.HasExtFold(dep, ".aar") {
			provided = append(provided, dep)
		}
	}
	// Override replacements resolve through the same resolver as
	// provided deps — they are provided-scope roots, so a remote
	// replacement is downloaded here and the box holds it for the
	// build to substitute in. (A local .jar/.aar override needs no
	// download.)
	for _, dep := range cfg.Override {
		if !services.HasExtFold(dep, ".jar") && !services.HasExtFold(dep, ".aar") {
			provided = append(provided, dep)
		}
	}

	// D-P2-11: drop the declared roots an override replaces, so the
	// sync resolves the REPLACEMENT's transitive closure (see
	// dropOverriddenSyncRoots).
	return dropOverriddenSyncRoots(cfg, compile, provided)
}

// syncProjectDeps runs the configured resolver for the project's
// remote roots. Gradle is the default; a Gradle launcher jar that
// is unusable (e.g. an un-pulled Git LFS pointer in a fresh clone)
// falls back to the built-in Maven with a warning, exactly as
// before. A Gradle *resolution* failure is deliberately NOT
// extended to that fallback (C5, audit 2026-11-23): a resolution
// failure may have partially written Gradle-shape artifacts (no
// Dependencies edges) into the shared box, and a mid-sync engine
// switch would leave a mixed box Maven's closure walk cannot
// reason about — plus silently switching resolvers changes which
// versions resolve. So a resolution failure fails loudly with
// Gradle's error; the user retries explicitly with --maven.
func (dc *DepsCommand) syncProjectDeps(cfg *config.Config, providedCoords, compileCoords []string, noSources, force bool) error {
	// Zero-download fresh setup (2026-12-14, widened
	// 2026-12-15): a project whose only roots are bundled
	// coordinates — the Xtend runtime pair the sync injects, or
	// the Kotlin stdlib at the bundled version declared by hand
	// (the old template shape, still in projects created before
	// the build merged the bundled stdlib automatically) — must
	// not spawn Gradle at all. The Gradle launcher extracted
	// its embedded distribution (~149 MB into ~/.aixfy-gradle)
	// and cold-started a daemon purely to resolve libraries
	// that ship inside the install tree (17.9s on a fresh
	// machine, which read as a Gradle/Maven download; a
	// declared stdlib additionally downloaded its POM/jar and
	// sources from Central). The built-in Maven engine resolves
	// the same closure from the bundled trees in ~0.3s,
	// offline: remote repositories are disabled, so a gap in
	// the bundle fails loudly as a broken install instead of
	// silently downloading from Central. The resolved set and
	// its order are the ones the --maven path always produced
	// (ExtensionDependencies sorts by coordinate), so the .aix
	// stays byte-identical. This holds whatever resolver the
	// project names — there is nothing for Gradle to resolve —
	// on Android too: the embedded Gradle path below is only
	// for real user dependencies. A
	// root that is not a bundled coordinate is a real user
	// dependency: the configured resolver runs below and may
	// download it.
	if onlyBundledRoots(compileCoords, providedCoords) {
		dc.lgr.Info("Bundled runtime libraries resolve from the install tree — no download, no Gradle.")
		if err := dc.syncArtifactsWithMaven(cfg, providedCoords, compileCoords, noSources, force, true); err != nil {
			return fmt.Errorf("Failed to sync the bundled runtime libraries offline: %v — the Aixfy install is incomplete (compilers/xtend-runtime, compilers/kotlin-runtime or compilers/common-runtime is missing or damaged); reinstall Aixfy. Nothing was downloaded.", err)
		}
		return nil
	}
	// Mixed project (real dependencies plus bundled roots): the
	// resolver script lists remote repositories after the
	// bundled file repos, so prove the bundles are complete
	// first — otherwise a missing bundled jar would silently
	// download from Central during a sync the user asked for
	// their own dependencies. A gap is a broken install, named
	// loudly before any resolver runs.
	if bundled := bundledRootsAmong(compileCoords, providedCoords); len(bundled) > 0 {
		if err := dc.verifyBundledClosure(bundled); err != nil {
			return fmt.Errorf("the bundled runtime closure is incomplete: %v — the Aixfy install is incomplete (compilers/xtend-runtime, compilers/kotlin-runtime or compilers/common-runtime is missing or damaged); reinstall Aixfy. Nothing was downloaded.", err)
		}
	}
	// Cross-project resolution snapshot (resolution_cache.go):
	// the same roots resolved before on this machine, with every
	// artifact file still cached, populate the box directly —
	// no Gradle launch, no download, exactly the resolution the
	// configured resolver produced last time. --force always
	// re-resolves for real.
	if !force && dc.applyResolutionSnapshot(cfg, providedCoords, compileCoords, noSources) {
		return nil
	}
	// Project-local snapshot restore: the shared snapshot and the
	// store were wiped (app reinstall) but this project already
	// knows its exact resolution — download the missing artifact
	// files directly instead of launching Gradle to re-derive it.
	if !force && dc.restoreProjectResolution(cfg, providedCoords, compileCoords, noSources) {
		return nil
	}
	if cfg.Resolver == "gradle" {
		if err := dc.syncArtifactsWithGradle(cfg, dc.lib.ExtensionDepsBox, providedCoords, compileCoords, noSources, force); err != nil {
			// The jar-unavailable Maven fallback is a desktop
			// fresh-clone rescue (un-pulled Git LFS pointer). In
			// the app the launcher jar ships in the bundle, so
			// an unusable jar there is a broken install — fail
			// loudly instead of silently switching resolvers on
			// the phone.
			if errors.Is(err, errGradleJarUnavailable) && !gradleEmbeddedMode(runtime.GOOS, isAppTermuxEnv()) {
				dc.lgr.Warn("Gradle launcher jar is not usable, falling back to the built-in Maven. Run `git lfs pull` to enable Gradle.")
				if err := dc.syncArtifactsWithMaven(cfg, providedCoords, compileCoords, noSources, force, false); err != nil {
					return fmt.Errorf("Failed to sync project dependencies using Maven fallback: %v", err)
				}
				dc.recordResolutionSnapshot(cfg, providedCoords, compileCoords, noSources)
				return nil
			}
			return fmt.Errorf("Failed to sync project dependencies using Gradle: %v", err)
		}
		dc.recordResolutionSnapshot(cfg, providedCoords, compileCoords, noSources)
		return nil
	}
	if err := dc.syncArtifactsWithMaven(cfg, providedCoords, compileCoords, noSources, force, false); err != nil {
		return fmt.Errorf("Failed to sync project dependencies: %v", err)
	}
	dc.recordResolutionSnapshot(cfg, providedCoords, compileCoords, noSources)
	return nil
}

// bundledRootCoords is the set of sync roots whose whole
// closure ships in the install tree: the Xtend runtime pair
// (compilers/xtend-runtime) and the Kotlin stdlib at the
// bundled Kotlin version plus its one compile dependency,
// org.jetbrains:annotations (compilers/kotlin-runtime). A
// project declaring the stdlib at any other version pinned a
// real dependency and keeps the configured resolver.
func bundledRootCoords() map[string]bool {
	return map[string]bool{
		services.XtendLibCoord: true,
		services.XbaseLibCoord: true,
		"org.jetbrains.kotlin:kotlin-stdlib:" + utils.DefaultKtVersion: true,
		"org.jetbrains:annotations:13.0":                               true,
		// Common libraries (compilers/common-runtime, 2026-12-23):
		// the versions the create templates and most extensions
		// declare. Bundling their whole closure means a fresh
		// Kotlin/Xtend/Java project using them never launches
		// Gradle and never downloads — everything was set up once
		// at install. Any other version is a real dependency and
		// keeps the configured resolver.
		"com.squareup.okhttp3:okhttp:4.12.0": true,
		"com.google.code.gson:gson:2.10.1":   true,
	}
}

// onlyBundledRoots reports whether every sync root is a bundled
// coordinate (see bundledRootCoords), in either scope, with at
// least one root present: a default Xtend project (the injected
// pair), a Kotlin project still declaring the bundled stdlib
// (dependencies: or the old compile_time: shape), or any mix.
// Any other root is a real user dependency and keeps the
// configured resolver.
func onlyBundledRoots(compileCoords, providedCoords []string) bool {
	if len(compileCoords)+len(providedCoords) == 0 {
		return false
	}
	bundled := bundledRootCoords()
	for _, coord := range append(append([]string(nil), compileCoords...), providedCoords...) {
		if !bundled[coord] {
			return false
		}
	}
	return true
}

// bundledRootsAmong returns the bundled coordinates among the
// sync roots, deduped, in first-seen order (an override that
// replaced them all, for example, leaves nothing bundled to
// verify).
func bundledRootsAmong(compileCoords, providedCoords []string) []string {
	bundled := bundledRootCoords()
	seen := make(map[string]bool)
	var out []string
	for _, coord := range append(append([]string(nil), compileCoords...), providedCoords...) {
		if bundled[coord] && !seen[coord] {
			seen[coord] = true
			out = append(out, coord)
		}
	}
	return out
}

// addBundledRepositories points res at the install tree's
// bundled runtime dirs, resolved through the file service —
// the same resolution the Gradle script uses — so an install
// whose dependency store lives elsewhere (the per-user store)
// still resolves against its real bundles instead of the
// store-parent probe missing them. The probe result
// NewArtifactResolver already added is replaced, never
// duplicated.
func (dc *DepsCommand) addBundledRepositories(res *resolver.ArtifactResolver) {
	res.SetBundledRepository("")
	for _, name := range []string{"xtend-runtime", "kotlin-runtime", "common-runtime"} {
		if bundledDir, ok := dc.fs.ResolveLibPath("compilers", name); ok {
			res.AddBundledRepository(bundledDir)
		}
	}
}

// verifyBundledClosure proves the bundled trees alone resolve
// the given bundled roots (see resolver.VerifyBundledClosure).
func (dc *DepsCommand) verifyBundledClosure(roots []string) error {
	res := resolver.NewArtifactResolver(nil)
	defer res.CloseHttpConn()
	dc.addBundledRepositories(res)
	return res.VerifyBundledClosure(roots)
}

// syncArtifactsWithMaven resolves with the built-in Maven engine.
// offline disables every remote repository (bundled/local only):
// the bundled-roots path sets it so a bundle gap fails loudly
// instead of downloading. The bundled dirs are pointed at the
// file service's resolution in that case, for the same
// store-elsewhere reason as verifyBundledClosure.
func (dc *DepsCommand) syncArtifactsWithMaven(cfg *config.Config, providedCoords, compileCoords []string, noSources, force, offline bool) error {
	res := resolver.NewArtifactResolver(cfg.Repositories)
	if offline {
		res.Offline = true
		dc.addBundledRepositories(res)
	}
	wireResolverWarn(res, dc.lgr)
	// A forced sync re-probes sources jars a previous sync
	// recorded as absent (item 9); a plain sync trusts the
	// record and never pays the round-trips again.
	res.IgnoreMissingSourcesMarkers = force
	defer res.CloseHttpConn()

	// Provided first
	providedMap := make(map[resolver.Scope][]string)
	providedMap[resolver.ScopeProvided] = providedCoords
	provided, err := dc.syncArtifacts(res, dc.lib.ExtensionDepsBox, providedMap, cfg.Excludes, noSources, true)
	if err != nil {
		return fmt.Errorf("failed to sync extension provided deps: %w", err)
	}

	// Compile second
	compileMap := make(map[resolver.Scope][]string)
	compileMap[resolver.ScopeCompile] = compileCoords
	compiled, err := dc.syncArtifacts(res, dc.lib.ExtensionDepsBox, compileMap, cfg.Excludes, noSources, true)
	if err != nil {
		return fmt.Errorf("failed to sync extension compile deps: %w", err)
	}

	// Drop artifacts that are no longer in the dependency tree (removed
	// from aixfy.yml, or excluded): PutAll only merges, so without this
	// they would linger in the box and keep getting merged into the
	// build.
	//
	// The keep set is also collapsed to one version per artifact
	// across BOTH scopes: provided and compile share the box, and the
	// same artifact can arrive in each at a different version. The
	// per-call filter in syncArtifacts cannot see across the two
	// calls, so the combined set is filtered here.
	combined := make([]resolver.Artifact, 0, len(provided)+len(compiled))
	for _, art := range provided {
		combined = append(combined, art)
	}
	for _, art := range compiled {
		combined = append(combined, art)
	}
	roots := append(append([]string(nil), providedCoords...), compileCoords...)
	deduped := resolver.DeduplicateVersions(combined, roots, compileCoords)
	keep := make(map[string]bool)
	toPut := make(map[string]resolver.Artifact, len(deduped))
	for _, art := range deduped {
		keep[art.Coordinate] = true
		toPut[art.Coordinate] = art
	}
	// FIMP-6: the single store for the whole sync. Both calls above
	// deferred their PutAll, so a failure in either one leaves the
	// previously-good box untouched — and the store below only ever
	// writes the cross-scope deduped set (exactly the keep set), so
	// the box can never hold a fresh provided closure next to a
	// stale compile one.
	if len(toPut) > 0 {
		if err := dc.lib.ExtensionDepsBox.PutAll(toPut); err != nil {
			return err
		}
	}
	return dc.lib.ExtensionDepsBox.Retain(keep)
}

// gradleRepositoriesBlock renders the repositories block of the
// generated Gradle resolver build script, in the same priority
// order the Maven path resolves in:
//
//  1. the bundled Xtend runtime (compilers/xtend-runtime) as a
//     local Maven repository, when it exists — the Maven path
//     serves the bundled closure before any remote, and the
//     Gradle path used to re-download it from Central on every
//     fresh install, defeating the bundle;
//  2. the shared dependency store (dependencies/, the Maven
//     path's local cache) as a local Maven repository, right
//     after the bundled trees: an artifact the Maven engine
//     already downloaded is reused by Gradle instead of being
//     downloaded a second time into Gradle's own module cache.
//     The Maven path checks this same store before every
//     remote, custom repositories included, so listing it here
//     keeps both resolvers serving the same bytes for the same
//     coordinate. The reverse direction is mirrorGradleArtifacts
//     below: what Gradle downloads is mirrored into the store,
//     so a later Maven sync reuses it too;
//  3. the project's custom repositories — they used to come
//     LAST, shadowed by every public repo, while the Maven
//     path puts them first, so the same aixfy.yml resolved
//     different bytes depending on the resolver;
//  4. Google's Maven Central mirror, then mavenCentral() and
//     google(): the mirror is first among the publics because
//     Central rate-limits the shared GitHub-runner egress IP
//     (HTTP 429), and Gradle retries a rate-limited repo with
//     long backoffs before falling through, which hung the CI
//     AAR repackaging step for 23+ minutes and hit the
//     30-minute job timeout. The mirror serves the same
//     Central content; Gradle falls through on a 404, so
//     nothing is lost if the mirror lacks an artifact;
//  5. mavenLocal() LAST, deliberately: ~/.m2 is a fallback for
//     artifacts installed locally by hand, never a shadow over
//     the published ones — a stale hand-installed jar there
//     must not silently win over the repository version. (The
//     Maven path has no mavenLocal at all; its local store is
//     the dependencies/ repository at step 2.)
func gradleRepositoriesBlock(customRepos []string, bundledDirs []string, storeDir string) string {
	var b strings.Builder
	for _, bundledDir := range bundledDirs {
		if bundledDir != "" {
			b.WriteString(fmt.Sprintf("\tmaven { url = %s }\n", groovyDoubleQuoted(fileRepoURL(bundledDir))))
		}
	}
	if storeDir != "" {
		b.WriteString(fmt.Sprintf("\tmaven { url = %s }\n", groovyDoubleQuoted(fileRepoURL(storeDir))))
	}
	for _, r := range customRepos {
		b.WriteString(fmt.Sprintf("\tmaven { url = %s }\n", groovyDoubleQuoted(r)))
	}
	// Google-Maven-only groups are excluded from the mirror and
	// Central: without content filtering every play-services /
	// androidx file first 404s on the mirror, then on Central,
	// then succeeds on google() — two wasted round trips per
	// file, which on a slow phone connection was most of a
	// 2m23s AdMob download (phone log 2026-12-21: 116 files,
	// 9.33 MB). These groups publish only to Google Maven, so
	// excluding them from Central loses nothing; google()
	// below still serves them, and custom repos above are
	// unfiltered.
	const googleOnlyGroups = `content {
			excludeGroupByRegex "androidx(\\..*)?"
			excludeGroupByRegex "com\\.android(\\..*)?"
			excludeGroupByRegex "com\\.google\\.android\\.(gms|ump|material|play)(\\..*)?"
			excludeGroupByRegex "com\\.google\\.firebase(\\..*)?"
			excludeGroupByRegex "com\\.google\\.mlkit(\\..*)?"
		}`
	b.WriteString("\tmaven {\n\t\turl = \"https://maven-central.storage-download.googleapis.com/maven2\"\n\t\t" + googleOnlyGroups + "\n\t}\n")
	b.WriteString("\tmavenCentral {\n\t\t" + googleOnlyGroups + "\n\t}\n")
	b.WriteString("\tgoogle()\n")
	b.WriteString("\tmavenLocal()\n")
	return b.String()
}

// fileRepoURL renders a local directory as a file:// repository
// URL for the Gradle script: forward slashes on every OS, a
// leading slash for a Windows drive path (file:///C:/...), and
// percent-encoding for spaces and other URL-unsafe characters
// in the install path.
func fileRepoURL(dir string) string {
	// Backslashes become slashes unconditionally: on Windows
	// filepath.ToSlash does it, and a Windows-shaped path must
	// render the same file URL on every OS.
	slash := strings.ReplaceAll(filepath.ToSlash(dir), "\\", "/")
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	return (&url.URL{Scheme: "file", Path: slash}).String()
}

// groovyDoubleQuoted renders s as a Groovy double-quoted string
// literal. Go's %q escapes quotes and backslashes but not "$",
// which Groovy would still interpolate as a GString expression
// (a repository URL carrying a "$" would resolve to the wrong
// URL — or fail on an undefined variable). Escape it too, so the
// value is taken verbatim. Control characters are escaped as
// well: a newline in a `repositories:` entry (a YAML block scalar,
// or a pasted multi-line value) used to land raw inside the
// literal, and Groovy double-quoted strings cannot span lines —
// the Gradle sync then failed with a parse error naming no
// `aixfy.yml` entry. Config validation rejects such entries
// outright; the escaping here is the backstop, so a value that
// slips through still renders a valid script.
func groovyDoubleQuoted(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range s {
		switch c {
		case '\\', '"', '$':
			b.WriteByte('\\')
			b.WriteRune(c)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if c < 0x20 || c == 0x7f {
				fmt.Fprintf(&b, `\u%04x`, c)
			} else {
				b.WriteRune(c)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// gradleExcludeRules renders cfg.Excludes as configuration-level
// exclude rules for the generated Gradle resolver script. Gradle's
// exclude keys are each optional (docs: "the optional group" /
// "the optional module name"), so a group-only entry excludes the
// whole group and a module-only entry excludes that module in any
// group — the old code required two parts and silently dropped a
// group-only exclusion, while the Maven path honoured it
// (exclusionMatches, one segment = group). Surrounding whitespace
// is trimmed, like the Maven path.
//
// A version/classifier/packaging segment has NO Gradle form, so it
// fails loudly here instead of being dropped (B6-M1/B6-L3): Gradle
// exclude rules match group/module exactly, with no version
// dimension — rendering `g:a:1.0` as a bare group+module rule would
// silently exclude every version of the module, while Maven
// excludes only 1.0, and a classifier segment (`g:a:sources`)
// would widen from one variant to the whole module. The error
// names the entry and points at `resolver: maven`, where the same
// entry is a version-scoped exclusion. A `*` version is the one
// exception: it means "any version" on the Maven side, and the
// bare rule already means that in Gradle (B5-L1). An entry with
// an empty segment (`com.example:`, `:foo:1.0`, `com.example::1.0`)
// fails loudly too: under Maven it matches nothing, under Gradle
// the remaining side would exclude a whole group or module —
// Config.Validate rejects the same spellings at load time on both
// resolvers, and this is the backstop for configs built in code.
//
// A `*` segment is a wildcard on the Maven side (exclusionMatches:
// "*" matches any value in that segment), and Gradle has no
// wildcard form — its group/module values match exactly. But the
// two one-sided forms express the same thing: `group:*` excludes
// the whole group, so it renders as a group-only rule, and
// `*:module` excludes that module in any group, so it renders as
// a module-only rule. Only a wildcard in BOTH segments (`*:*`, or
// a bare `*` which Maven reads as "any group") has no Gradle
// form at all, and that fails loudly here naming the entry
// instead of rendering `module: "*"` (or `group: "*"`) and
// silently excluding nothing. A wildcard combined with a version
// segment (`group:*:1.0`) fails loudly too (B4-L2): Gradle has no
// "any module at this version" form, and rendering the remaining
// side bare would over-exclude every version.
// hasRealExtraSegment reports whether an excludes entry carries a
// version, classifier or packaging segment naming a real value —
// anything past group:artifact that is neither empty nor "*".
// Such a segment has no Gradle form (B6-M1/B6-L3).
func hasRealExtraSegment(parts []string) bool {
	if len(parts) < 3 {
		return false
	}
	for _, seg := range parts[2:] {
		if seg != "" && seg != "*" {
			return true
		}
	}
	return false
}

func gradleExcludeRules(excludes []string) (string, error) {
	var b strings.Builder
	for _, ex := range excludes {
		parts := strings.Split(ex, ":")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		group := parts[0]
		module := ""
		if len(parts) >= 2 {
			module = parts[1]
		}
		// B6-L3: an empty segment matches nothing under Maven
		// but would render as a whole-group/module exclusion
		// here (the empty side drops out of the rule), so a
		// typo-shaped entry like `com.example:` or `:foo:1.0`
		// must fail loudly naming the entry, not widen.
		for _, seg := range parts {
			if seg == "" {
				return "", fmt.Errorf("excludes: %q has an empty segment — an exclusion entry is \"group\", \"group:artifact\", or a full coordinate \"group:artifact:version\" with no empty part; under Maven an empty segment matches nothing, while the Gradle resolver would exclude a whole group or module", ex)
			}
		}
		// A version/classifier/packaging segment (anything past
		// group:artifact) that names a real value has no Gradle
		// form: the rule below would drop it and exclude every
		// version (B6-M1) or every variant (B6-L3) of the module.
		// A `*` segment is fine (B5-L1): it means "any version"
		// on the Maven side and the bare rule already means that
		// in Gradle. The wildcard+version check runs before the
		// `*:*` errors below so `*:*:1.0` gets its accurate
		// message instead of "excludes every dependency" (under
		// Maven it excludes every dependency at version 1.0
		// only).
		//
		// B4-L2: that drop is only sound when the entry has no
		// version segment, or when the version segment is "*"
		// (B5-L1): "*" means "any version" on the Maven side, and
		// the remaining side already means "any value here" in
		// Gradle — a group-only rule excludes every version, which
		// is exactly what `group:*:*` means. Only a REAL version
		// is a constraint Gradle cannot express with a wildcard
		// side: rendering the remaining side bare would silently
		// over-exclude every version. Fail loudly then, like
		// `*:*` already does, naming the entry.
		version := ""
		if len(parts) >= 3 {
			version = parts[2]
		}
		if version != "" && version != "*" && (group == "*" || module == "*") {
			return "", fmt.Errorf("excludes: %q combines a wildcard with a version, which the Gradle resolver cannot express (Gradle exclude rules match group/module exactly — the remaining side would exclude every version, not just %s) — drop the version, or switch to `resolver: maven`, where \"*\" matches any value in that segment", ex, version)
		}
		if hasRealExtraSegment(parts) {
			return "", fmt.Errorf("excludes: %q carries a version/classifier segment (%s) which the Gradle resolver cannot express (Gradle exclude rules match group/module exactly, with no version dimension — rendering it as a group/module rule would exclude every version of the module, not just the one named) — drop the version/classifier, or switch to `resolver: maven`, where each segment matches literally", ex, strings.Join(parts[2:], ":"))
		}
		if group == "*" && module == "*" {
			return "", fmt.Errorf("excludes: %q excludes every dependency, which the Gradle resolver cannot express (Gradle exclude rules match group/module exactly, with no wildcard) — use a group or module name, or switch to `resolver: maven`, where \"*\" matches any value in that segment", ex)
		}
		if group == "*" && module == "" {
			return "", fmt.Errorf("excludes: %q excludes every dependency, which the Gradle resolver cannot express (Gradle exclude rules match group/module exactly, with no wildcard) — use a group or module name, or switch to `resolver: maven`, where \"*\" matches any value in that segment", ex)
		}
		// A wildcard in one segment drops that side of the
		// rule: the remaining side already means "any value
		// here" in Gradle (a group-only rule matches every
		// module in the group; a module-only rule matches the
		// module in every group).
		if group == "*" {
			group = ""
		}
		if module == "*" {
			module = ""
		}
		// Both parts go through groovyDoubleQuoted, not Go %q:
		// %q escapes control characters but not "$", and Groovy
		// would interpolate an unescaped "$" as a GString
		// expression (a loud MissingPropertyException at best).
		switch {
		case group != "" && module != "":
			b.WriteString(fmt.Sprintf("\t\texclude group: %s, module: %s\n", groovyDoubleQuoted(group), groovyDoubleQuoted(module)))
		case group != "":
			b.WriteString(fmt.Sprintf("\t\texclude group: %s\n", groovyDoubleQuoted(group)))
		default:
			b.WriteString(fmt.Sprintf("\t\texclude module: %s\n", groovyDoubleQuoted(module)))
		}
	}
	return b.String(), nil
}

// gradleNotation translates a Maven coordinate (g:a:v,
// g:a:packaging:v or g:a:packaging:classifier:v) to the Gradle
// string notation the generated resolver build script needs.
// Writing the raw Maven form made Gradle read a 4-part coordinate
// as version=packaging (com.example:demo:jar:2.0 resolved
// com.example:demo:jar) and reject a 5-part one outright as
// invalid notation.
//
// The translation deliberately avoids the "@extension" form
// (g:a:v@aar, g:a:v:classifier@jar): in Gradle an explicit
// extension makes the dependency artifact-only, silently dropping
// its transitive dependencies (verified live against Gradle
// 9.9.1: "…:annotation-experimental:1.4.1@aar" resolved only the
// AAR, while plain "…:1.4.1" resolved the AAR plus kotlin-stdlib
// and its transitives; same for ":sources@jar" vs ":sources").
// Gradle reads the packaging from the module's POM, so plain
// g:a:v fetches the .aar for an aar-packaged module, with
// transitives intact. The one exception is a classified non-jar
// artifact (g:a:aar:classifier:v): no transitive-preserving
// notation exists for it, so it keeps the @packaging form (right
// file, transitives dropped — rare enough to accept, and loud
// about it in the sync log is out of scope here).
func gradleNotation(coord string) (string, error) {
	c, err := resolver.ParseArtifactCoordinate(coord)
	if err != nil {
		return "", fmt.Errorf("invalid artifact coordinate %q: %w", coord, err)
	}
	if c.Classifier != "" {
		if c.Packaging != "" && c.Packaging != "jar" {
			return fmt.Sprintf("%s:%s:%s:%s@%s", c.GroupID, c.ArtifactID, c.Version, c.Classifier, c.Packaging), nil
		}
		return fmt.Sprintf("%s:%s:%s:%s", c.GroupID, c.ArtifactID, c.Version, c.Classifier), nil
	}
	return fmt.Sprintf("%s:%s:%s", c.GroupID, c.ArtifactID, c.Version), nil
}

// gradleDependenciesBlock renders the dependencies { ... } lines of
// the generated Gradle resolver build script, with every coordinate
// translated to Gradle notation first. Compile and provided roots
// go into SEPARATE configurations (downloadDependencies vs
// downloadProvided): the two closures are resolved independently,
// so a transitive dependency of a provided/compile_time root (e.g.
// okio, via okhttp) lands in the provided closure only and is
// stored with provided scope — never merged into the .aix. The
// single-configuration form resolved one flat closure and scoped
// only the direct roots, so okio shipped as a program class while
// okhttp stayed a library class, and ProGuard refused to run
// ("library classes depending on program classes", J14).
func gradleDependenciesBlock(compileCoords, providedCoords []string) (string, error) {
	var b strings.Builder
	for _, d := range compileCoords {
		notation, err := gradleNotation(d)
		if err != nil {
			return "", err
		}
		// The notation goes through groovyDoubleQuoted, not Go %q
		// (B2-L3): %q does not escape "$", and Groovy interpolates
		// an unescaped "$" as a GString expression — the same hole
		// B-L6 fixed in the repositories block and the exclude
		// rules, which the deps block was missed by.
		b.WriteString("\tdownloadDependencies " + groovyDoubleQuoted(notation) + "\n")
	}
	for _, d := range providedCoords {
		notation, err := gradleNotation(d)
		if err != nil {
			return "", err
		}
		b.WriteString("\tdownloadProvided " + groovyDoubleQuoted(notation) + "\n")
	}
	return b.String(), nil
}

// gradleResolverBuildScript renders the generated Gradle resolver
// build script. The repositories/excludes/dependencies blocks are
// passed in so the template itself is testable without running
// Gradle (a wrong accessor in the graph task once broke every
// real Gradle sync — see TestGradleResolverScriptAccessors).
func gradleResolverBuildScript(reposBlock, excludesBlock, depsBlock string) string {
	return `plugins {
    id 'java'
}

repositories {
` + reposBlock + `}

configurations {
    downloadDependencies {
` + excludesBlock + `    }
    downloadProvided {
` + excludesBlock + `    }
}

dependencies {
` + depsBlock + `}

task printDependencyPaths {
    doLast {
        // Live progress (UX round item 4): the downloads happen
        // inside resolvedConfiguration below, and the Tooling API
        // reports download progress through its own listener, not
        // through the stdout this tool captures — so streaming the
        // launcher's output alone would still leave a cold sync
        // silent between the task header and BUILD SUCCESSFUL. Say
        // which configuration is resolving and how many artifacts
        // it landed, so the run is visibly working while the
        // downloads happen.
        println("Resolving downloadDependencies (${configurations.downloadDependencies.dependencies.size()} direct)...")
        def resolved = configurations.downloadDependencies.resolvedConfiguration.resolvedArtifacts
        println("Resolved ${resolved.size()} artifact${resolved.size() == 1 ? '' : 's'} (downloadDependencies)")
        def outputFile = new File("dependencies.txt")
        outputFile.withWriter { writer ->
            resolved.each { artifact ->
                def group = artifact.moduleVersion.id.group
                def artifactId = artifact.moduleVersion.id.name
                def version = artifact.moduleVersion.id.version
                def extension = artifact.extension
                def classifier = artifact.classifier ?: ""
                def filePath = artifact.file.absolutePath
                writer.println("${group}:${artifactId}:${version}:${extension}:${classifier}>${filePath}")
            }
        }
        println("Resolving downloadProvided (${configurations.downloadProvided.dependencies.size()} direct)...")
        def providedResolved = configurations.downloadProvided.resolvedConfiguration.resolvedArtifacts
        println("Resolved ${providedResolved.size()} artifact${providedResolved.size() == 1 ? '' : 's'} (downloadProvided)")
        def providedFile = new File("provided-dependencies.txt")
        providedFile.withWriter { writer ->
            providedResolved.each { artifact ->
                def group = artifact.moduleVersion.id.group
                def artifactId = artifact.moduleVersion.id.name
                def version = artifact.moduleVersion.id.version
                def extension = artifact.extension
                def classifier = artifact.classifier ?: ""
                def filePath = artifact.file.absolutePath
                writer.println("${group}:${artifactId}:${version}:${extension}:${classifier}>${filePath}")
            }
        }
    }
}

task printDependencyGraph {
    doLast {
        // The flat resolvedArtifacts list above throws the graph away:
        // every artifact lands in the box with no Dependencies edges,
        // so aixfy deps tree printed every module as a root (flat).
        // Walk firstLevelModuleDependencies instead and write one
        // parent>child edge per line, with each key in the same
        // canonical form the Go side stores in the box (g:a:v for a
        // plain jar, g:a:packaging:v otherwise,
        // g:a:packaging:classifier:v when classified — see
        // gradleBoxKey in Go). A module with no file artifact (a
        // pom-packaged parent) has no key in the flat list, so its
        // edges name the plain g:a:v and the Go side skips them as
        // dangling — the tree shows the file artifacts only.
        def writeGraph = { config, fileName ->
            def keys = [:]
            config.resolvedConfiguration.resolvedArtifacts.each { artifact ->
                def id = artifact.moduleVersion.id
                def gav = "${id.group}:${id.name}:${id.version}"
                def key = "${id.group}:${id.name}"
                if (artifact.extension != "jar" || (artifact.classifier ?: "") != "") {
                    key += ":${artifact.extension}"
                    if ((artifact.classifier ?: "") != "") key += ":${artifact.classifier}"
                }
                key += ":${id.version}"
                keys[gav] = key
            }
            def outFile = new File(fileName)
            outFile.text = ""
            def seen = new HashSet()
            def walk
            walk = { dep, parentKey, path ->
                // ResolvedDependency has no moduleVersion.id:
                // getModuleVersion() returns the version STRING
                // itself, so dep.moduleVersion.id died with "No such
                // property: id for class: java.lang.String" on every
                // real Gradle sync. The group/name/version live
                // directly on the dependency.
                def gav = "${dep.moduleGroup}:${dep.moduleName}:${dep.moduleVersion}"
                def key = keys[gav] ?: gav
                if (key in path) return
                if (parentKey != null) {
                    def edge = "${parentKey}>${key}"
                    if (seen.add(edge)) outFile.append(edge + "\n")
                }
                def next = new HashSet(path)
                next.add(key)
                dep.children.each { walk(it, key, next) }
            }
            config.resolvedConfiguration.firstLevelModuleDependencies.each { walk(it, null, new HashSet()) }
        }
        writeGraph(configurations.downloadDependencies, "dependencies-graph.txt")
        writeGraph(configurations.downloadProvided, "provided-dependencies-graph.txt")
    }
}
`
}

// gradleResolverArgs builds the Gradle launcher argv for the
// dependency-resolution run. Kept separate from
// syncArtifactsWithGradle so the flags are unit-testable without
// spawning Gradle. Two things matter here, and both follow from
// what the launcher jar (aixfy-gradle-package, a Tooling API
// client) actually does with them: -q is deliberately ABSENT —
// the launcher accepts it but ignores it, and the old -q looked
// like it quieted Gradle while the silence really came from the
// captured output never being shown — and --console=plain is NOT
// passed either, because the launcher rejects any flag outside its
// small known set (it fails loudly on unknown flags). The live
// progress comes from streaming the launcher's stdout/stderr as
// they arrive (see the LogCallback at the call site), not from a
// console flag.
//
// embedded=true (Android / app environment, gradleEmbeddedMode)
// runs Gradle inside the launcher JVM: --embedded tells the
// launcher, -Xmx sizes that JVM (there is no daemon JVM to size —
// heap comes from gradleEmbeddedHeap), and
// -Dorg.gradle.native=false keeps Gradle off its glibc
// native-platform .so files, which Android's bionic linker
// refuses; the resolver needs no native services. Desktop
// (embedded=false) argv is byte-identical to before.
func gradleResolverArgs(gradleJar, resolverDir, gradleUserHome string, embedded bool, heap string, tmpDir string, verbose bool) []string {
	args := []string{
		// Force IPv4 for the launcher JVM: on hosts where localhost
		// resolves to ::1 first, the Tooling API client cannot talk to
		// its daemon ("Could not receive a message from the daemon").
		// The launcher also passes the same flag to the daemon itself.
		"-Djava.net.preferIPv4Stack=true",
	}
	if tmpDir != "" {
		// Pin java.io.tmpdir to a created, writable, app-owned
		// dir (gradleTempDir): the bundled Termux JDK's default
		// is the real Termux app's tmp path, which does not
		// exist inside the Aixfy app — embedded resolution died
		// on it (phone, 2026-12-17). ProcessRunner also pins
		// JVM tmpdir in the app environment; this explicit pin
		// keeps the launcher correct on every platform and in
		// plain Termux, where the env flag is absent.
		args = append(args, "-Djava.io.tmpdir="+tmpDir)
	}
	if embedded {
		args = append(args, "-Dorg.gradle.native=false", "-Xmx"+heap)
	}
	args = append(args,
		"-jar", gradleJar,
		"-p", resolverDir,
		"printDependencyPaths",
		"printDependencyGraph",
		"--parallel",
		"--no-problems-report",
	)
	if embedded {
		args = append(args, "--embedded")
	}
	if gradleUserHome != "" {
		args = append(args, "--gradle-user-home", gradleUserHome)
	}
	if verbose {
		// -v/--verbose reaches the launcher too: only then may
		// it print the full stack trace on failure (the Go
		// side folds frames out of the stream and the error
		// the same way). Default argv is unchanged.
		args = append(args, "--verbose")
	}
	return args
}

// gradleNoiseLine reports whether a line of the Gradle launcher's
// streamed output is known noise to drop, not something the user
// should ever see. The slf4j-api 2.x inside the Gradle tooling API
// prints six "SLF4J(W): ..." lines on every sync about the stale
// slf4j-simple 1.7 binding bundled in the launcher jar ("No SLF4J
// providers were found", "Defaulting to no-operation (NOP) logger",
// "Ignoring binding found at .../StaticLoggerBinder.class", plus
// the two "See https://www.slf4j.org/codes.html#..." pointers).
// They say nothing about the build: no provider is needed (the
// launcher prints its own progress), and a real Gradle error never
// starts with "SLF4J(" — so the prefix match cannot hide one. The
// root cause (bumping the bundled slf4j-simple to 2.x) is a
// launcher-jar rebuild that cannot be verified in this sandbox
// (Gradle cannot run here), so the filter is the fix that ships;
// the bump stays a follow-up.
func gradleNoiseLine(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "SLF4J(")
}

// parseGradleDownloadEvent splits one launcher download-event
// line — "AIXFY-DL-START <uri>" or "AIXFY-DL-FINISH <uri>
// <bytes>" — into its kind, URI and byte count. Anything else is
// not an event: the line goes through the normal log path. The
// event lines are machine-readable only and must never reach the
// user's output raw.
func parseGradleDownloadEvent(line string) (kind, uri string, bytes int64, ok bool) {
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "AIXFY-DL-START ") {
		uri = strings.TrimSpace(strings.TrimPrefix(line, "AIXFY-DL-START "))
		if uri == "" {
			return "", "", 0, false
		}
		return "start", uri, 0, true
	}
	if strings.HasPrefix(line, "AIXFY-DL-FINISH ") {
		rest := strings.TrimSpace(strings.TrimPrefix(line, "AIXFY-DL-FINISH "))
		uri, num, found := strings.Cut(rest, " ")
		if !found || uri == "" {
			return "", "", 0, false
		}
		n, err := strconv.ParseInt(strings.TrimSpace(num), 10, 64)
		if err != nil || n < 0 {
			return "", "", 0, false
		}
		return "finish", uri, n, true
	}
	return "", "", 0, false
}

// parseLegacyGradleDownloadLine matches the OLD launcher's
// per-file line, "Downloading <file> (#<n>)...": a jar from
// before the event protocol still prints it, and the Go side
// feeds it to the tracker as a start event instead of letting it
// flood the output again. Returns the file name, or "", false.
func parseLegacyGradleDownloadLine(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "Downloading ") || !strings.HasSuffix(line, "...") {
		return "", false
	}
	rest := strings.TrimSuffix(strings.TrimPrefix(line, "Downloading "), "...")
	i := strings.LastIndex(rest, " (#")
	if i < 0 || !strings.HasSuffix(rest, ")") {
		return "", false
	}
	num := rest[i+3 : len(rest)-1]
	if num == "" {
		return "", false
	}
	for _, c := range num {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	return rest[:i], true
}

func (dc *DepsCommand) syncArtifactsWithGradle(cfg *config.Config, cacheBox *resolver.CacheBox, providedCoords, compileCoords []string, noSources, force bool) error {
	resolverDir := filepath.Join(dc.fs.BuildDir(), "gradle-resolver")
	if err := os.MkdirAll(resolverDir, 0755); err != nil {
		return err
	}
	defer os.RemoveAll(resolverDir)

	gradleJar, err := dc.fs.ResolveFilePath("tools", services.GradleLauncherJar)
	if err != nil {
		return fmt.Errorf("%w: %s not found in tools: %v", errGradleJarUnavailable, services.GradleLauncherJar, err)
	}
	// A fresh clone without `git lfs pull` only has the 134-byte LFS pointer
	// here, not the real ~140 MB jar — java would fail with "corrupt jarfile".
	// Detect that (and any other non-jar) up front so the caller can fall
	// back to the built-in Maven instead.
	if isLFSpointerFile(gradleJar) {
		return fmt.Errorf("%w: %s is a Git LFS pointer, not the real jar (run `git lfs pull` to download it)", errGradleJarUnavailable, gradleJar)
	}
	if !isValidJarFile(gradleJar) {
		return fmt.Errorf("%w: %s is not a valid jar file", errGradleJarUnavailable, gradleJar)
	}
	// Hash-check the launcher against the signed manifest. A
	// mismatch or a bad manifest signature fails loudly; the
	// no-manifest cases only warn (see verifyOwnJarFile).
	if err := verifyOwnJarFile(dc.fs, dc.lgr, gradleJar); err != nil {
		return err
	}

	var bundledDirs []string
	for _, name := range []string{"xtend-runtime", "kotlin-runtime", "common-runtime"} {
		if bundledDir, ok := dc.fs.ResolveLibPath("compilers", name); ok {
			bundledDirs = append(bundledDirs, bundledDir)
		}
	}
	// The shared dependency store as a file repository (step 2
	// in gradleRepositoriesBlock): whatever the Maven engine
	// already downloaded, Gradle reuses instead of downloading
	// again. Create it first — a file repository pointing at a
	// directory that does not exist yet is at best an empty
	// repo, and the mirror step after the sync writes into it.
	storeDir := dependencyStoreDir()
	if storeDir != "" {
		_ = os.MkdirAll(storeDir, 0755)
	}
	reposBlock := gradleRepositoriesBlock(cfg.Repositories, bundledDirs, storeDir)

	excludesBlock, err := gradleExcludeRules(cfg.Excludes)
	if err != nil {
		return err
	}

	depsBlock, err := gradleDependenciesBlock(compileCoords, providedCoords)
	if err != nil {
		return err
	}

	buildGradle := gradleResolverBuildScript(reposBlock, excludesBlock, depsBlock)

	if err := os.WriteFile(filepath.Join(resolverDir, "build.gradle"), []byte(buildGradle), 0644); err != nil {
		return err
	}

	settingsGradle := `rootProject.name = 'gradle-resolver'`
	if err := os.WriteFile(filepath.Join(resolverDir, "settings.gradle"), []byte(settingsGradle), 0644); err != nil {
		return err
	}

	// The launcher (and, on desktop, its Gradle daemon) always runs
	// on the system JDK, even when the project pins its own
	// `java_home`: Gradle needs JDK 17+, and resolving dependencies
	// does not depend on the project's compile JDK. The project's
	// JDK is used for javac/kotlinc instead. On Android the system
	// java is the jvm-runner, and Gradle runs embedded in that
	// JVM — no daemon process, no second java exec.
	javaExe := dc.fs.SystemJavaExe()

	embedded := gradleEmbeddedMode(runtime.GOOS, isAppTermuxEnv())
	gradleUserHome := ""
	if userHome, err := os.UserHomeDir(); err == nil {
		gradleUserHome = gradleUserHomeDir(userHome, embedded)
	}
	heap, heapOK := gradleEmbeddedHeap(os.Getenv("AIXFY_GRADLE_MAX_HEAP"))
	if embedded && !heapOK {
		dc.lgr.Warn(fmt.Sprintf("ignoring invalid Gradle heap %q (from AIXFY_GRADLE_MAX_HEAP; expected a size like 512m or 2g) - using 2g.", os.Getenv("AIXFY_GRADLE_MAX_HEAP")))
	}
	tmpDir, err := gradleTempDir(dc.fs)
	if err != nil {
		return err
	}
	args := gradleResolverArgs(gradleJar, resolverDir, gradleUserHome, embedded, heap, tmpDir, verboseFlag)

	// Token "gradle-package": the Gradle launcher jar validates it
	// on startup. This site used to drive exec.Command directly
	// (it needs CombinedOutput); it now goes through
	// ProcessRunner's capture form, which mints the token and owns
	// the token channel, the timeout and the working directory —
	// the same funnel every other JVM spawn uses, so on Android
	// the call reaches the JVM bridge like all the rest.
	//
	// The output is streamed live through LogCallback (see
	// captureOutput) instead of surfacing only on failure: an
	// early Gradle sync used to sit silent for minutes while
	// the daemon started and artifacts downloaded, indistinguishable
	// from a hang. On failure the whole captured output is still
	// returned below, so the error keeps everything the user needs.
	// Name the roots first, like the Maven path does ("Resolving
	// <coord>"): the Gradle script only ever names the count of
	// direct dependencies, so without this a sync of three roots
	// never says which ones it is fetching.
	for i, coord := range compileCoords {
		dc.lgr.Info(fmt.Sprintf("Resolving %d/%d %s", i+1, len(compileCoords)+len(providedCoords), coord))
	}
	for i, coord := range providedCoords {
		dc.lgr.Info(fmt.Sprintf("Resolving %d/%d %s (provided)", len(compileCoords)+i+1, len(compileCoords)+len(providedCoords), coord))
	}
	dlTracker := newGradleDownloadTracker(dc.lgr)
	pr := &utils.ProcessRunner{Dir: resolverDir, LogCallback: func(line string) {
		if gradleNoiseLine(line) {
			return
		}
		// Gradle's "* Try:" advice names flags the user cannot
		// pass through Aixfy; fold it outside -v (the cause
		// block above it still prints, and ParseAndLog folds
		// any stack-trace frames the same way).
		if !verboseFlag && gradleTryLine(line) {
			dc.lgr.MarkActivity()
			return
		}
		// Launcher download events feed the single-line tracker
		// and never reach the output raw; the old jar's
		// per-file "Downloading ... (#n)..." line is caught the
		// same way, so a stale jar cannot flood the terminal
		// again either.
		if kind, uri, nbytes, ok := parseGradleDownloadEvent(line); ok {
			if kind == "start" {
				dlTracker.start(uri)
			} else {
				dlTracker.finish(uri, nbytes)
			}
			return
		}
		if fileName, ok := parseLegacyGradleDownloadLine(line); ok {
			dlTracker.startFile(fileName)
			return
		}
		// Outside -v only progress lines stream live; the
		// failure block is captured and shown once in the
		// clean summary (gradleFailureError), not streamed
		// in full and then repeated as a tail.
		if verboseFlag || gradleStreamLine(line) {
			dc.lgr.ParseAndLog(line)
		} else {
			dc.lgr.MarkActivity()
		}
	}, SlowNote: "Resolving dependencies with Gradle"}
	dc.lgr.Info("Resolving dependencies with Gradle...")
	output, err := pr.RunExecutableWithTokenOutput(javaExe, args, nil, jarsecurity.JarIDGradlePackage)
	dlTracker.finishPhase()
	if err != nil {
		return gradleFailureError(err, output)
	}

	// The compile and provided closures are resolved separately
	// (two configurations): an artifact's scope comes from which
	// file lists it, so a transitive of a provided/compile_time
	// root (okio, via okhttp) is stored provided and never merged
	// — the single-file form scoped only the direct roots and
	// shipped such transitives as program classes (J14).
	compileArts, err := parseGradleDepFile(filepath.Join(resolverDir, "dependencies.txt"), resolver.ScopeCompile, cfg, noSources, force, dc.lgr)
	if err != nil {
		return err
	}
	providedArts, err := parseGradleDepFile(filepath.Join(resolverDir, "provided-dependencies.txt"), resolver.ScopeProvided, cfg, noSources, force, dc.lgr)
	if err != nil {
		return err
	}
	// The graph files carry the parent>child edges the flat artifact
	// lists threw away (see the printDependencyGraph task above):
	// attach them before the collapse, so the stored artifacts feed
	// `aixfy deps tree` and the edge-walking consumers
	// (collectRequiredDeps, DeduplicateVersions) like Maven-synced
	// boxes do. Without this the tree printed every module as a root.
	if err := attachGradleDepGraph(filepath.Join(resolverDir, "dependencies-graph.txt"), compileArts); err != nil {
		return err
	}
	if err := attachGradleDepGraph(filepath.Join(resolverDir, "provided-dependencies-graph.txt"), providedArts); err != nil {
		return err
	}
	toPut := collapseGradleDepScopes(compileArts, providedArts)

	// Totals for the resolved set, from the box: how many of
	// these artifacts were already cached, how many are new.
	cached := 0
	for k := range toPut {
		if art, err := cacheBox.Get(k); err == nil && art != nil {
			cached++
		}
	}
	dc.lgr.Info(fmt.Sprintf("Resolved %d artifacts (%d already cached, %d new)", len(toPut), cached, len(toPut)-cached))

	// Say what is happening: the parse above is silent, and on a
	// cold sync this is the first line after Gradle's BUILD
	// SUCCESSFUL — without it the run looks stuck between the
	// Gradle output and the next task.
	dc.lgr.Info(fmt.Sprintf("Caching %d resolved artifacts...", len(toPut)))
	if err := cacheBox.PutAll(toPut); err != nil {
		return err
	}
	// Mirror what Gradle resolved into the shared dependency
	// store, so a later Maven sync (or a Gradle sync after its
	// own module cache was cleared) reuses these files instead
	// of downloading them again. Best effort and box-neutral:
	// the box keeps pointing at the exact files Gradle named,
	// so build inputs, the fingerprint and phase caches see no
	// change at all — only the store gains copies.
	mirrorGradleArtifacts(toPut, storeDir)
	// Drop artifacts that are no longer in the dependency tree (removed
	// from aixfy.yml, or excluded): PutAll only merges, so without this
	// they would linger in the box and keep getting merged into the
	// build. Gradle itself already applies cfg.Excludes while resolving.
	keep := make(map[string]bool, len(toPut))
	for k := range toPut {
		keep[k] = true
	}
	return cacheBox.Retain(keep)
}
