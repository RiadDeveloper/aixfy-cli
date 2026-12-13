package commands

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// Review loop 2026-12-03, cycle 3, area B (create / sync / deps /
// IDE / NDK / locks): one targeted test per finding, each failing
// before its fix and passing after.

// B3-L1: a `*` wildcard in an `excludes:` entry must honour the
// Maven meaning under Gradle too. Gradle has no wildcard exclude
// (docs: exclude rules are exact group/module key/value pairs),
// but the one-sided forms express the same thing: `group:*` is a
// group-only rule and `*:module` is a module-only rule. Only a
// wildcard on BOTH sides (`*:*`, or a bare `*`) has no Gradle
// form and must fail loudly instead of rendering `module: "*"`
// (which matches nothing) and silently shipping the library.
func TestCycle3B_GradleExcludeRulesWildcard(t *testing.T) {
	rules, err := gradleExcludeRules([]string{"com.example:*"})
	if err != nil {
		t.Fatalf("gradleExcludeRules(com.example:*) = error %v", err)
	}
	if !strings.Contains(rules, `exclude group: "com.example"`) {
		t.Fatalf("group:* must render as a group-only rule, got:\n%s", rules)
	}
	if strings.Contains(rules, `"*"`) {
		t.Fatalf("a literal \"*\" must never reach the Gradle script, got:\n%s", rules)
	}

	rules, err = gradleExcludeRules([]string{"*:lib"})
	if err != nil {
		t.Fatalf("gradleExcludeRules(*:lib) = error %v", err)
	}
	if !strings.Contains(rules, `exclude module: "lib"`) {
		t.Fatalf("*:module must render as a module-only rule, got:\n%s", rules)
	}
	if strings.Contains(rules, `group:`) {
		t.Fatalf("*:module must not render a group, got:\n%s", rules)
	}

	// B4-L2 supersedes the cycle-3 assertion below it: a wildcard
	// combined with a version segment now fails loudly instead of
	// rendering group-only (Gradle has no "any module at this
	// version" form, and the bare group rule would over-exclude
	// every version while Maven excludes only 1.0).
	for _, bad := range []string{"com.example:*:1.0", "*:lib:2.0"} {
		if _, err := gradleExcludeRules([]string{bad}); err == nil {
			t.Fatalf("gradleExcludeRules(%q) succeeded, want a loud error (Gradle cannot express a wildcard at one version)", bad)
		} else if !strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "maven") {
			t.Fatalf("gradleExcludeRules(%q) error = %v, want it to name the entry and the Maven-only behaviour", bad, err)
		}
	}

	for _, bad := range []string{"*:*", "*"} {
		if _, err := gradleExcludeRules([]string{bad}); err == nil {
			t.Fatalf("gradleExcludeRules(%q) succeeded, want a loud error (Gradle cannot exclude everything)", bad)
		} else if !strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "maven") {
			t.Fatalf("gradleExcludeRules(%q) error = %v, want it to name the entry and the Maven-only behaviour", bad, err)
		}
	}

	// Plain entries are unchanged.
	rules, err = gradleExcludeRules([]string{"com.example:lib"})
	if err != nil {
		t.Fatalf("gradleExcludeRules(plain) = error %v", err)
	}
	if !strings.Contains(rules, `exclude group: "com.example", module: "lib"`) {
		t.Fatalf("plain exclusion changed, got:\n%s", rules)
	}
}

// cycle3BOutdatedServer serves maven-metadata listing 2.0 for
// com.example:demo, so `deps outdated` finds an update without
// touching the network. The POM for 2.0 is a 404, so the --update
// sync fails — the state this helper's callers assert on.
func cycle3BOutdatedServer(t *testing.T) *httptest.Server {
	t.Helper()
	const metadata = `<metadata><groupId>com.example</groupId><artifactId>demo</artifactId>` +
		`<versioning><versions><version>1.0</version><version>2.0</version></versions></versioning></metadata>`
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/com/example/demo/maven-metadata.xml" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(metadata))
			return
		}
		http.NotFound(w, r)
	}))
}

// cycle3BOutdatedProject writes a one-dependency project whose
// newer version the metadata server lists, wired to the real tool
// tree like TestRunOutdatedUpdateRestoresYmlWhenSyncFails.
func cycle3BOutdatedProject(t *testing.T, srv *httptest.Server, ymlMode os.FileMode) (string, *services.FileService, *services.LibService) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("AIXFY_HOME", dir)
	symlinkRepoToolTree(t, ideRepoRoot(t), dir)
	// resolver: maven — the default (Gradle) resolver cannot reach
	// the network in this sandbox and hangs for minutes.
	yml := "author: Test\nversion: '1.0'\nresolver: maven\nrepositories:\n  - '" + srv.URL + "'\ndependencies:\n  - 'com.example:demo:1.0'\n"
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte(yml), ymlMode); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	return dir, fs, lib
}

// B3-L2: `deps outdated --update` still takes the build lock —
// but only at the rewrite, after the listing phase. With the lock
// held by another build it must refuse loudly and leave
// aixfy.yml untouched (still 1.0: the rewrite never ran).
func TestCycle3B_OutdatedUpdateRefusesWhenBuildLockHeld(t *testing.T) {
	srv := cycle3BOutdatedServer(t)
	defer srv.Close()
	dir, fs, lib := cycle3BOutdatedProject(t, srv, 0644)
	unlock, before := cycle2BHoldLock(t, fs)
	defer unlock()
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	var code int
	captureStdout(t, func() { code = dc.RunOutdated(true) })
	if code == 0 {
		t.Fatal("deps outdated --update succeeded while a build held the lock, want a loud refusal")
	}
	cycle2BAssertLockIntact(t, fs, before)
	after, err := os.ReadFile(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), "2.0") || !strings.Contains(string(after), "com.example:demo:1.0") {
		t.Fatalf("aixfy.yml was rewritten while the lock was held:\n%s", after)
	}
}

// B3-L3: `deps outdated --update` rewrites aixfy.yml atomically
// (replaceFileAtomic), so a 0600 config keeps its mode through
// the rewrite and the FIMP-8 restore after the failed sync —
// the old truncate-in-place WriteFile forced 0644 on both.
// On Windows the exact-bits half cannot apply (Go reports any
// writable file as 0666 there), so the Windows half asserts the
// file stayed writable instead.
func TestCycle3B_OutdatedUpdatePreservesYmlMode(t *testing.T) {
	srv := cycle3BOutdatedServer(t)
	defer srv.Close()
	dir, fs, lib := cycle3BOutdatedProject(t, srv, 0600)
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	var code int
	captureStdout(t, func() { code = dc.RunOutdated(true) })
	if code == 0 {
		t.Fatal("RunOutdated(true) = 0, want non-zero (the demo:2.0 POM is a 404, so the sync must fail)")
	}
	after, err := os.ReadFile(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), "2.0") || !strings.Contains(string(after), "com.example:demo:1.0") {
		t.Fatalf("aixfy.yml was not restored after the failed sync:\n%s", after)
	}
	if fi, err := os.Stat(filepath.Join(dir, "aixfy.yml")); err != nil {
		t.Fatal(err)
	} else if runtime.GOOS == "windows" {
		// Windows has no 0600/0644 distinction: Go reports any
		// writable file as 0666 and any read-only file as 0444, so
		// an exact-bits assertion can never pass there (same
		// lesson as the cycle-1 0555-vs-0444 directory modes).
		// All the OS can say is whether the file stayed writable.
		if fi.Mode().Perm()&0200 == 0 {
			t.Fatalf("aixfy.yml became read-only on Windows (mode %o), want it still writable", fi.Mode().Perm())
		}
	} else if fi.Mode().Perm() != 0600 {
		t.Fatalf("aixfy.yml mode = %o, want 0600 (the atomic rewrite must preserve the file's mode)", fi.Mode().Perm())
	}
}

// B3-L4: an in-place migration takes the build lock on the live
// project, so it refuses while a build holds it — and performs
// no migration at all (no Rush-LegacySource backup dir).
func TestCycle3B_InPlaceMigrateRefusesWhenBuildLockHeld(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rush.yml"), []byte("name: RushTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lgr := services.NewLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, lgr)
	if err != nil {
		t.Fatal(err)
	}
	unlock, before := cycle2BHoldLock(t, fs)
	defer unlock()
	m := NewMigrateCommand(fs, lgr, lib)
	var code int
	captureStdout(t, func() { code = m.RunRush(dir, true, 0) })
	if code == 0 {
		t.Fatal("in-place migrate succeeded while a build held the lock, want a loud refusal")
	}
	cycle2BAssertLockIntact(t, fs, before)
	if _, err := os.Stat(filepath.Join(dir, "Rush-LegacySource")); !os.IsNotExist(err) {
		t.Fatal("in-place migrate created Rush-LegacySource while the lock was held — the refusal must happen before any file is written")
	}
}

// B3-L4, other side: a fresh-directory migration writes a
// directory no build can be running in, so it must NOT take (or
// need) the source project's lock — a held lock there must not
// stop it, and no lock file appears in the source project.
func TestCycle3B_NonInPlaceMigrateTakesNoLock(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rush.yml"), []byte("name: RushTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lgr := services.NewLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, lgr)
	if err != nil {
		t.Fatal(err)
	}
	unlock, before := cycle2BHoldLock(t, fs)
	defer unlock()
	m := NewMigrateCommand(fs, lgr, lib)
	var code int
	out := captureStdout(t, func() { code = m.RunRush(dir, false, 0) })
	if strings.Contains(out, "another aixfy build") || strings.Contains(out, "build lock") {
		t.Fatalf("non-in-place migrate refused on the source lock, want it to proceed (output was:\n%s)", out)
	}
	_ = code // The migration itself may fail on the minimal fixture; only the lock behaviour is asserted here.
	cycle2BAssertLockIntact(t, fs, before)
}

// B3-L5: refreshIDEFiles marks a pure editor-file write failure
// with errIDEFileWrite, so the sync can tell it apart from a
// resolution failure. A regular file in place of .vscode/ makes
// updateVSCodeSettings fail at MkdirAll — after the (empty)
// resolution succeeded.
func TestCycle3B_RefreshIDEFilesWriteErrorIsSentinel(t *testing.T) {
	jdk17 := os.Getenv("HOME") + "/workspace/tools/jdk-17"
	if _, err := os.Stat(jdk17); err != nil {
		t.Skip("no JDK 17 at ~/workspace/tools/jdk-17")
	}
	t.Setenv("JAVA_HOME", jdk17)
	t.Setenv("AIXFY_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: IdeWriteTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// A file where the .vscode/ directory should be: the write
	// phase fails, the resolution phase (no deps) succeeds.
	if err := os.WriteFile(filepath.Join(dir, ".vscode"), []byte("not a directory"), 0644); err != nil {
		t.Fatal(err)
	}
	lib := realRepoLib(t, dir)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	cfg, err := config.LoadConfig(fs.ConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	err = refreshIDEFiles(fs, lib, cfg, func(string) {})
	if err == nil {
		t.Fatal("refreshIDEFiles succeeded with .vscode as a regular file, want a write error")
	}
	if !errors.Is(err, errIDEFileWrite) {
		t.Fatalf("refreshIDEFiles error = %v, want it wrapped in errIDEFileWrite", err)
	}
}

// B3-L5: at the sync level, a VS Code-only write failure warns
// and the sync still completes — exit 0, and last_sync.json is
// saved, so the next build does not re-sync from scratch.
func TestCycle3B_SyncWarnsWhenVSCodeWriteFails(t *testing.T) {
	jdk17 := os.Getenv("HOME") + "/workspace/tools/jdk-17"
	if _, err := os.Stat(jdk17); err != nil {
		t.Skip("no JDK 17 at ~/workspace/tools/jdk-17")
	}
	t.Setenv("JAVA_HOME", jdk17)
	t.Setenv("AIXFY_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: IdeWriteTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".vscode"), []byte("not a directory"), 0644); err != nil {
		t.Fatal(err)
	}
	lib := realRepoLib(t, dir)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	var code int
	out := captureStdout(t, func() {
		code = dc.RunSyncWithOptions(false, false, false, false, false, SyncOptions{})
	})
	if code != 0 {
		t.Fatalf("sync failed with %d on a VS Code-only write failure, want 0 (output was:\n%s)", code, out)
	}
	if _, err := os.Stat(filepath.Join(fs.DotAIXFYDir(), "last_sync.json")); err != nil {
		t.Fatalf("sync wrote no last_sync.json after the VS Code failure: %v", err)
	}
	if !strings.Contains(out, "VS Code") {
		t.Fatalf("sync warned nowhere about the VS Code failure; output was:\n%s", out)
	}
}

// B3-L6: a build that already runs under the lock (the `sync
// build` sequence holds one lock across sync+build) must not
// take it again — the lock is not re-entrant. With no aixfy.yml
// it fails, but past the lock: the error must be about the
// missing config, never about another build running.
func TestCycle3B_BuildWithLockHeldDoesNotRetakeLock(t *testing.T) {
	dir := t.TempDir()
	lgr := services.NewLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	unlock, before := cycle2BHoldLock(t, fs)
	defer unlock()
	bc := NewBuildCommand(fs, lgr, nil)
	bc.lockHeld = true
	var code int
	out, errOut := captureStdoutStderr(t, func() {
		code = bc.Run(false, false, false, false, false, false, false, false, false, 0, false, false, false)
	})
	if code == 0 {
		t.Fatal("build with lockHeld succeeded with no aixfy.yml, want a failure")
	}
	if strings.Contains(out+errOut, "another aixfy build") {
		t.Fatalf("build with lockHeld refused on the lock it already holds; stdout:\n%s\nstderr:\n%s", out, errOut)
	}
	if !strings.Contains(errOut, "no aixfy.yml") {
		t.Fatalf("build with lockHeld failed with stderr %q, want it to get past the lock and fail on the missing aixfy.yml", errOut)
	}
	cycle2BAssertLockIntact(t, fs, before)
}

// B3-L6, control: without lockHeld the same build under a held
// lock still refuses loudly, as before.
func TestCycle3B_BuildWithoutLockHeldRefuses(t *testing.T) {
	dir := t.TempDir()
	lgr := services.NewLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	unlock, before := cycle2BHoldLock(t, fs)
	defer unlock()
	bc := NewBuildCommand(fs, lgr, nil)
	var code int
	_, errOut := captureStdoutStderr(t, func() {
		code = bc.Run(false, false, false, false, false, false, false, false, false, 0, false, false, false)
	})
	if code == 0 {
		t.Fatal("build succeeded while a build held the lock, want a loud refusal")
	}
	if !strings.Contains(errOut, "another aixfy build") {
		t.Fatalf("build refusal did not name the held lock; stderr was:\n%s", errOut)
	}
	cycle2BAssertLockIntact(t, fs, before)
}

// B3-L7: the menu Libraries count must count an overridden
// library once. A provided gson 2.10.1 replaced by an override
// gson 2.11.0 is one library on the classpath, not two — and an
// Xtend runtime lib the user already lists explicitly is not
// counted twice either. An override with no declared target (a
// bundled runtime jar) still adds one, as before.
func TestCycle3B_MenuLibraryCountDedupesOverrides(t *testing.T) {
	cfg := &config.Config{
		Dependencies:         []string{"com.google.code.gson:gson:2.10.1", "com.example:other:1.0"},
		ProvidedDependencies: []string{"com.google.code.gson:gson:2.10.1"},
		Override:             []string{"com.google.code.gson:gson:2.11.0"},
	}
	if got := menuLibraryCount(cfg); got != 2 {
		t.Fatalf("menuLibraryCount = %d, want 2 (gson + other: the gson in provided_dependencies is the same artifact as the one in dependencies:, and the override replaces it — B4-L4)", got)
	}
	cfg = &config.Config{
		Dependencies: []string{"org.eclipse.xtend:org.eclipse.xtend.lib:2.38.0", "com.example:other:1.0"},
		Xtend:        true,
	}
	if got := menuLibraryCount(cfg); got != 3 {
		t.Fatalf("menuLibraryCount = %d, want 3 (2 deps + 1 Xtend runtime lib: the listed xtend.lib is not counted twice)", got)
	}
	cfg = &config.Config{
		Dependencies: []string{"com.example:other:1.0"},
		Override:     []string{"com.google.code.gson:gson:2.11.0"},
	}
	if got := menuLibraryCount(cfg); got != 2 {
		t.Fatalf("menuLibraryCount = %d, want 2 (1 dep + 1 override with no declared target)", got)
	}
	// A local-file override replacing a declared local file
	// counts once too; replacing a bundled jar still adds one.
	cfg = &config.Config{
		Dependencies: []string{"my-lib.jar"},
		Override:     []string{"my-lib.jar"},
	}
	if got := menuLibraryCount(cfg); got != 1 {
		t.Fatalf("menuLibraryCount = %d, want 1 (local-file override replaces the declared file)", got)
	}
}

// B3-L8: listDiff is count-sensitive, like slicesEqual — a
// duplicate-only change is a real difference.
func TestCycle3B_ListDiffCountsDuplicates(t *testing.T) {
	added, removed := listDiff([]string{"a", "a"}, []string{"a"})
	if len(added) != 1 || added[0] != "a" || len(removed) != 0 {
		t.Fatalf("listDiff([a a], [a]) = added %v, removed %v, want added [a], removed []", added, removed)
	}
	added, removed = listDiff([]string{"a"}, []string{"a", "a"})
	if len(removed) != 1 || removed[0] != "a" || len(added) != 0 {
		t.Fatalf("listDiff([a], [a a]) = added %v, removed %v, want added [], removed [a]", added, removed)
	}
	// Order still does not matter, and equal lists still diff empty.
	added, removed = listDiff([]string{"b", "a", "a"}, []string{"a", "a", "b"})
	if len(added) != 0 || len(removed) != 0 {
		t.Fatalf("listDiff(reordered equal) = added %v, removed %v, want both empty", added, removed)
	}
}

// B3-L8, drift level: a duplicated coordinate line in aixfy.yml
// since the last sync must warn, the way doProjectDepsNeedSync
// (count-sensitive slicesEqual) already re-syncs for it.
func TestCycle3B_IdeSyncDriftDuplicateOnly(t *testing.T) {
	projectDir := t.TempDir()
	yml := "dependencies:\n  - 'com.google.code.gson:gson:2.10.1'\n  - 'com.google.code.gson:gson:2.10.1'\n"
	if err := os.WriteFile(filepath.Join(projectDir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(projectDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(filepath.Join(projectDir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	meta := SyncMetadata{Dependencies: []string{"com.google.code.gson:gson:2.10.1"}}
	b, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fs.DotAIXFYDir(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fs.DotAIXFYDir(), "last_sync.json"), b, 0644); err != nil {
		t.Fatal(err)
	}
	got := ideSyncDrift(fs, cfg)
	if !strings.Contains(got, "dependencies added") || !strings.Contains(got, "com.google.code.gson:gson:2.10.1") {
		t.Fatalf("ideSyncDrift for a duplicate-only change = %q, want it to name the duplicated coordinate", got)
	}
}

// M-1 (matrix, cycle 3): `aixfy ide` warned "resolver changed"
// on every run for a project built with CLI --maven while
// aixfy.yml leaves `resolver:` unset — the recorded resolver is
// the EFFECTIVE one of the last sync (the flag), while the loaded
// value is the platform default. Re-syncing never cleared it.
// With the key unset the drift check must not compare resolvers
// at all; with the key set explicitly, a real change still warns.
func TestCycle3B_IdeSyncDriftUnsetResolverMatchesRecorded(t *testing.T) {
	writeDriftProject := func(t *testing.T, yml string, resolver string) (*services.FileService, *config.Config) {
		t.Helper()
		projectDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projectDir, "aixfy.yml"), []byte(yml), 0644); err != nil {
			t.Fatal(err)
		}
		fs, err := services.NewFileService(projectDir, services.NewLogger())
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadConfig(filepath.Join(projectDir, "aixfy.yml"))
		if err != nil {
			t.Fatal(err)
		}
		// The recorded sync matches the loaded config on every
		// field except the resolver, which is the EFFECTIVE one
		// of the last sync (a CLI flag). Build the meta from the
		// loaded config so unrelated defaults (e.g. the Kotlin
		// version pin LoadConfig fills in) do not read as drift.
		meta := SyncMetadata{
			Dependencies: cfg.Dependencies, SharedDeps: cfg.SharedDeps,
			ProvidedDependencies: cfg.ProvidedDependencies, CompileTime: cfg.CompileTime,
			Overrides: cfg.Override, Excludes: cfg.Excludes,
			KotlinEnabled: cfg.Kotlin.Enabled, KotlinVersion: cfg.Kotlin.CompilerVersion,
			XtendEnabled: cfg.Xtend, Resolver: resolver, Repositories: cfg.Repositories,
		}
		b, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(fs.DotAIXFYDir(), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fs.DotAIXFYDir(), "last_sync.json"), b, 0644); err != nil {
			t.Fatal(err)
		}
		return fs, cfg
	}
	// Unset key, last sync with --maven: the exact M-1 repro.
	// The yml never changed, so there must be no drift at all.
	fs, cfg := writeDriftProject(t, "dependencies:\n  - 'com.google.code.gson:gson:2.10.1'\n", "maven")
	if got := ideSyncDrift(fs, cfg); got != "" {
		t.Fatalf("ideSyncDrift (unset resolver, last sync --maven) = %q, want empty", got)
	}
	// Unset key, last sync with the default: still no drift.
	fs, cfg = writeDriftProject(t, "dependencies:\n  - 'com.google.code.gson:gson:2.10.1'\n", "gradle")
	if got := ideSyncDrift(fs, cfg); got != "" {
		t.Fatalf("ideSyncDrift (unset resolver, last sync gradle) = %q, want empty", got)
	}
	// Explicit key, last sync with the other resolver: a real
	// yml change (or a flagged sync the yml disagrees with),
	// and the warning must still fire.
	fs, cfg = writeDriftProject(t, "resolver: gradle\ndependencies:\n  - 'com.google.code.gson:gson:2.10.1'\n", "maven")
	if got := ideSyncDrift(fs, cfg); !strings.Contains(got, "resolver changed") {
		t.Fatalf("ideSyncDrift (explicit gradle, last sync maven) = %q, want it to warn 'resolver changed'", got)
	}
}

// B3-L10: checkNoUnlistedStagedLibs follows symlinked
// directories under an ABI dir, like walkCppDir does — a .so
// reachable only through one must be reported, not silently
// dropped.
func TestCycle3B_CheckNoUnlistedStagedLibsFollowsSymlinkedDir(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	if err := os.MkdirAll(realDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "libfoo.so"), []byte("fake-so"), 0644); err != nil {
		t.Fatal(err)
	}
	abiDir := filepath.Join(dir, "jni", "arm64-v8a")
	if err := os.MkdirAll(abiDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, filepath.Join(abiDir, "linkdir")); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	cfg := &config.NativeConfig{}
	err := checkNoUnlistedStagedLibs(dir, cfg, map[string]string{})
	if err == nil {
		t.Fatal("unlisted jni/arm64-v8a/linkdir/libfoo.so was not reported")
	}
	if !strings.Contains(err.Error(), "jni/arm64-v8a/linkdir/libfoo.so") {
		t.Fatalf("error = %q, want it to name jni/arm64-v8a/linkdir/libfoo.so", err.Error())
	}
}

// B3-L10, walker shape: the scan must keep walking past a
// listed .so — the first implementation returned from the whole
// walk on a listed entry (the old WalkDir callback's nil meant
// "continue"), so an unlisted nested .so sorting after it was
// never seen.
func TestCycle3B_CheckNoUnlistedStagedLibsContinuesPastListed(t *testing.T) {
	dir := t.TempDir()
	abiDir := filepath.Join(dir, "jni", "arm64-v8a")
	for _, p := range []string{"libfoo.so", filepath.Join("sub", "libextra.so")} {
		abs := filepath.Join(abiDir, p)
		if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte("fake-so"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.NativeConfig{JniLibs: []string{"jni/arm64-v8a/libfoo.so"}}
	listed := map[string]string{"arm64-v8a/libfoo.so": "jni/arm64-v8a/libfoo.so"}
	err := checkNoUnlistedStagedLibs(dir, cfg, listed)
	if err == nil {
		t.Fatal("unlisted jni/arm64-v8a/sub/libextra.so was not reported")
	}
	if !strings.Contains(err.Error(), "jni/arm64-v8a/sub/libextra.so") {
		t.Fatalf("error = %q, want it to name jni/arm64-v8a/sub/libextra.so", err.Error())
	}
}

// B3-L10: a symlink loop under an ABI dir fails loudly instead
// of recursing forever.
func TestCycle3B_CheckNoUnlistedStagedLibsSymlinkLoop(t *testing.T) {
	dir := t.TempDir()
	abiDir := filepath.Join(dir, "jni", "arm64-v8a")
	if err := os.MkdirAll(abiDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(abiDir, filepath.Join(abiDir, "loop")); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	cfg := &config.NativeConfig{}
	err := checkNoUnlistedStagedLibs(dir, cfg, map[string]string{})
	if err == nil {
		t.Fatal("symlink loop under the ABI dir reported no error")
	}
	if !strings.Contains(err.Error(), "symlink loop") {
		t.Fatalf("error = %q, want it to name the symlink loop", err.Error())
	}
}
