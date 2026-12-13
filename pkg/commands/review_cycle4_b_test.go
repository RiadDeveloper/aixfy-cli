package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Review loop 2026-12-03, cycle 4, area B (create / sync / deps /
// IDE / NDK / locks): one targeted test per finding, each failing
// before its fix and passing after.

// cycle4BProjectFS makes a project dir with its own AIXFY home dir
// (so build markers and global locks land in a temp dir, never in
// the real ~/.aixfy) and returns both plus the FileService.
func cycle4BProjectFS(t *testing.T) (string, string, *services.FileService) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	return dir, home, fs
}

// cycle4BLiveMarker plants a build marker for a live foreign process
// (a sleep child) in homeDir, returning a cleanup function. It
// simulates a build running in another project on this machine.
func cycle4BLiveMarker(t *testing.T, homeDir string) func() {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	pid := cmd.Process.Pid
	content := fmt.Sprintf("%d\n%s\n", pid, time.Now().UTC().Format(time.RFC3339))
	path := filepath.Join(homeDir, buildMarkerPrefix+strconv.Itoa(pid)+buildMarkerSuffix)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("write foreign marker: %v", err)
	}
	return func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}
}

// B4-L2: the B3-L1 wildcard fix over-excluded version-qualified
// wildcard entries under Gradle: `com.example:*:1.0` rendered as a
// group-only rule (every version) while Maven excludes only 1.0.
// Gradle has no "any module at this version" form, so these must
// fail loudly, naming the entry.
func TestCycle4B_GradleExcludeRulesWildcardVersion(t *testing.T) {
	for _, bad := range []string{"com.example:*:1.0", "*:foo:2.0", "com.example:*:1.0:jar"} {
		if _, err := gradleExcludeRules([]string{bad}); err == nil {
			t.Fatalf("gradleExcludeRules(%q) succeeded, want a loud error (Gradle cannot express a wildcard at one version)", bad)
		} else if !strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "maven") {
			t.Fatalf("gradleExcludeRules(%q) error = %v, want it to name the entry and the Maven-only behaviour", bad, err)
		}
	}

	// The version-free wildcard forms are unchanged.
	rules, err := gradleExcludeRules([]string{"com.example:*"})
	if err != nil {
		t.Fatalf("gradleExcludeRules(com.example:*) = error %v", err)
	}
	if !strings.Contains(rules, `exclude group: "com.example"`) {
		t.Fatalf("group:* must render as a group-only rule, got:\n%s", rules)
	}
	rules, err = gradleExcludeRules([]string{"*:lib"})
	if err != nil {
		t.Fatalf("gradleExcludeRules(*:lib) = error %v", err)
	}
	if !strings.Contains(rules, `exclude module: "lib"`) {
		t.Fatalf("*:module must render as a module-only rule, got:\n%s", rules)
	}

	// B6-M1 supersedes the old rule below: a plain version-qualified
	// entry used to drop the version silently (rendering a bare
	// group+module rule that excluded every version), but that is
	// exactly the over-exclusion B4-L2 already forbids for the
	// wildcard spelling — the template's own example form. It fails
	// loudly now, naming the entry and pointing at `resolver: maven`.
	if _, err := gradleExcludeRules([]string{"com.example:lib:1.0"}); err == nil {
		t.Fatal("gradleExcludeRules(plain versioned) succeeded, want a loud error (Gradle cannot express a version-scoped exclusion)")
	} else if !strings.Contains(err.Error(), "com.example:lib:1.0") || !strings.Contains(err.Error(), "maven") {
		t.Fatalf("gradleExcludeRules(plain versioned) error = %v, want it to name the entry and the Maven-only behaviour", err)
	}
}

// B4-L3: checkLocalDeps must reject a `..`-escaping local file even
// for a config built in code (which bypasses Config.Validate): the
// stat below would otherwise resolve deps/../escape.jar to the
// project root and use it.
func TestCycle4B_CheckLocalDepsRejectsEscape(t *testing.T) {
	dir, _, fs := cycle4BProjectFS(t)
	if err := os.MkdirAll(filepath.Join(dir, "deps"), 0755); err != nil {
		t.Fatal(err)
	}
	// The escaping jar exists in the project root, exactly like
	// the review's repro — the check must refuse it anyway.
	if err := os.WriteFile(filepath.Join(dir, "escape.jar"), []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, list := range []struct {
		name string
		cfg  *config.Config
	}{
		{"dependencies", &config.Config{Dependencies: []string{"../escape.jar"}}},
		{"shared_deps", &config.Config{SharedDeps: []string{"../escape.jar"}}},
		{"provided", &config.Config{ProvidedDependencies: []string{"../escape.jar"}}},
		{"compile_time", &config.Config{CompileTime: []string{"../escape.jar"}}},
		{"override", &config.Config{Override: []string{"../escape.jar"}}},
		{"absolute", &config.Config{Dependencies: []string{"/tmp/evil.jar"}}},
	} {
		if err := checkLocalDeps(fs, list.cfg, nil); err == nil {
			t.Errorf("checkLocalDeps(%s ../escape.jar) = nil, want a loud error", list.name)
		} else if !strings.Contains(err.Error(), "inside deps/") {
			t.Errorf("checkLocalDeps(%s) error = %v, want it to name the deps/ rule", list.name, err)
		}
	}

	// A legitimate in-deps file still passes.
	if err := os.WriteFile(filepath.Join(dir, "deps", "lib.jar"), []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := checkLocalDeps(fs, &config.Config{Dependencies: []string{"lib.jar"}}, nil); err != nil {
		t.Fatalf("checkLocalDeps(lib.jar in deps/) = %v, want nil", err)
	}
}

// B4-L4: menuLibraryCount double-counted a library listed in two
// sections, or twice in one list — the base was the raw length sum
// of the four lists, not the deduped declared set.
func TestCycle4B_MenuLibraryCountDedupesLists(t *testing.T) {
	gson := "com.google.code.gson:gson:2.10.1"
	cases := []struct {
		name string
		cfg  *config.Config
		want int
	}{
		{"duplicate line + shared", &config.Config{Dependencies: []string{gson, gson}, SharedDeps: []string{gson}}, 1},
		{"deps + shared", &config.Config{Dependencies: []string{gson}, SharedDeps: []string{gson}}, 1},
		{"deps + provided", &config.Config{Dependencies: []string{gson}, ProvidedDependencies: []string{gson}}, 1},
		{"deps + compile_time", &config.Config{Dependencies: []string{gson}, CompileTime: []string{gson}}, 1},
		{"duplicate local file", &config.Config{Dependencies: []string{"x.jar", "x.jar"}}, 1},
		{"duplicate unparseable", &config.Config{Dependencies: []string{"not-a-coord", "not-a-coord"}}, 1},
		{"four distinct", &config.Config{Dependencies: []string{"a:1"}, ProvidedDependencies: []string{"b:1"}, CompileTime: []string{"c:1"}, SharedDeps: []string{"d:1"}}, 4},
	}
	for _, tc := range cases {
		if got := menuLibraryCount(tc.cfg); got != tc.want {
			t.Errorf("menuLibraryCount(%s) = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// B4-L5: `create --all` omitted shadow_blocks although it claims
// "every supported key, live with its default" — and the starter
// template never mentioned it either.
func TestCycle4B_CreateAllIncludesShadowBlocks(t *testing.T) {
	dir := createTestProject(t, "AllShadow", "com.example", "java", false, true)
	data, err := os.ReadFile(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "shadow_blocks: false") {
		t.Fatalf("--all aixfy.yml is missing shadow_blocks:\\n%s", data)
	}
	cfg, err := config.LoadConfig(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatalf("--all aixfy.yml does not parse: %v", err)
	}
	if cfg.ShadowBlocks {
		t.Fatalf("--all shadow_blocks round-tripped as true, want the false default")
	}

	// The starter template (no --all) documents it as a comment.
	starter := createTestProject(t, "StarterShadow", "com.example", "java", false, false)
	sdata, err := os.ReadFile(filepath.Join(starter, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sdata), "# shadow_blocks: false") {
		t.Fatalf("starter aixfy.yml never mentions shadow_blocks:\\n%s", sdata)
	}
}

// B4-L1: an explicitly-set `resolver:` plus a CLI flag still warned
// "resolver changed" on every `aixfy ide` run. The drift check must
// compare the yml value against the yml value recorded at the last
// sync (YmlResolver), not against the effective resolver — and a
// real yml edit must still warn.
func TestCycle4B_IdeSyncDriftFlaggedSync(t *testing.T) {
	dir, _, fs := cycle4BProjectFS(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("resolver: gradle\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ResolverSet || cfg.Resolver != "gradle" {
		t.Fatalf("test setup: ResolverSet=%v Resolver=%q, want true/gradle", cfg.ResolverSet, cfg.Resolver)
	}
	writeMeta := func(t *testing.T, ymlResolver, effective string) {
		t.Helper()
		meta := SyncMetadata{
			Dependencies: cfg.Dependencies, SharedDeps: cfg.SharedDeps,
			ProvidedDependencies: cfg.ProvidedDependencies, CompileTime: cfg.CompileTime,
			Overrides: cfg.Override, Excludes: cfg.Excludes,
			KotlinEnabled: cfg.Kotlin.Enabled, KotlinVersion: cfg.Kotlin.CompilerVersion,
			XtendEnabled: cfg.Xtend, Resolver: effective, YmlResolver: ymlResolver,
			Repositories: cfg.Repositories,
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
	}

	// yml gradle + last sync --maven: no drift — the flag is not a
	// yml edit.
	writeMeta(t, "gradle", "maven")
	if got := ideSyncDrift(fs, cfg); got != "" {
		t.Errorf("ideSyncDrift(yml gradle, last sync --maven) = %q, want empty", got)
	}
	// A real yml edit still warns: yml gradle, last sync's yml maven.
	writeMeta(t, "maven", "maven")
	if got := ideSyncDrift(fs, cfg); !strings.Contains(got, "resolver changed") {
		t.Errorf("ideSyncDrift(yml gradle, last sync yml maven) = %q, want a resolver-changed warning", got)
	}
	// Legacy metadata (no YmlResolver) keeps the old comparison:
	// effective maven vs yml gradle warns, effective gradle does not.
	writeMeta(t, "", "maven")
	if got := ideSyncDrift(fs, cfg); !strings.Contains(got, "resolver changed") {
		t.Errorf("ideSyncDrift(legacy meta, effective maven) = %q, want a resolver-changed warning", got)
	}
	writeMeta(t, "", "gradle")
	if got := ideSyncDrift(fs, cfg); got != "" {
		t.Errorf("ideSyncDrift(legacy meta, effective gradle) = %q, want empty", got)
	}
}

// B4-L8: `aixfy add` wrote a new source file with no build lock, so
// a concurrent build could read it half-written. It must refuse
// loudly while a build holds the lock, like `ide` does.
func TestCycle4B_AddRefusesWhenBuildLockHeld(t *testing.T) {
	dir, _, fs := cycle4BProjectFS(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("min_sdk: 7\n"), 0644); err != nil {
		t.Fatal(err)
	}
	srcDir := filepath.Join(dir, "src", "com", "example", "test")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	src := "package com.example.test;\n\nimport com.google.appinventor.components.annotations.DesignerComponent;\n\n@DesignerComponent(version = 1, description = \"Test\")\npublic class Test extends AndroidNonvisibleComponent {\n}\n"
	if err := os.WriteFile(filepath.Join(srcDir, "Test.java"), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	add := NewAddCommand(fs, services.NewLogger())

	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire build lock: %v", err)
	}
	if code := add.Run("Helper"); code == 0 {
		unlock()
		t.Fatal("add succeeded while a build held the lock, want a loud refusal")
	}
	if _, err := os.Stat(filepath.Join(srcDir, "Helper.java")); err == nil {
		unlock()
		t.Fatal("add wrote Helper.java while a build held the lock")
	}
	unlock()

	if code := add.Run("Helper"); code != 0 {
		t.Fatalf("add returned %d with no lock held, want 0", code)
	}
	if _, err := os.Stat(filepath.Join(srcDir, "Helper.java")); err != nil {
		t.Fatalf("add did not write Helper.java: %v", err)
	}
}

// B4-L7 (build side): a build must refuse while an upgrade holds
// the upgrade lock, instead of compiling against a tool tree the
// upgrade is swapping file by file.
func TestCycle4B_BuildLockRefusesDuringUpgrade(t *testing.T) {
	_, home, fs := cycle4BProjectFS(t)
	release, err := acquirePidLock(filepath.Join(home, upgradeLockFileName), "upgrade")
	if err != nil {
		t.Fatalf("pre-hold the upgrade lock: %v", err)
	}
	defer release()
	if _, err := acquireBuildLock(fs); err == nil {
		t.Fatal("build lock acquired while an upgrade held the upgrade lock, want a loud refusal")
	} else if !strings.Contains(err.Error(), "upgrade") {
		t.Fatalf("build lock error = %v, want it to name the upgrade", err)
	}
	// After the upgrade lock releases, the build lock works again.
	release()
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire after upgrade lock released: %v", err)
	}
	unlock()
}

// B4-L6 (build side): a build must refuse while a `deps clean`
// holds the store-clean lock.
func TestCycle4B_BuildLockRefusesDuringStoreClean(t *testing.T) {
	_, home, fs := cycle4BProjectFS(t)
	release, err := acquireStoreCleanLock(home)
	if err != nil {
		t.Fatalf("pre-hold the store-clean lock: %v", err)
	}
	defer release()
	if _, err := acquireBuildLock(fs); err == nil {
		t.Fatal("build lock acquired while a deps clean held the store-clean lock, want a loud refusal")
	} else if !strings.Contains(err.Error(), "deps clean") {
		t.Fatalf("build lock error = %v, want it to name the deps clean", err)
	}
	release()
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire after store-clean lock released: %v", err)
	}
	unlock()
}

// B4-L6/L7 (marker mechanics): acquiring the build lock registers
// a marker file in the home dir, and releasing it removes the
// marker again. A stale marker (dead owner) is ignored by the scan,
// so a crashed build never blocks a later clean or upgrade.
func TestCycle4B_BuildMarkerLifecycle(t *testing.T) {
	_, home, fs := cycle4BProjectFS(t)
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire build lock: %v", err)
	}
	marker := filepath.Join(home, buildMarkerPrefix+strconv.Itoa(os.Getpid())+buildMarkerSuffix)
	if _, err := os.Stat(marker); err != nil {
		unlock()
		t.Fatalf("no build marker at %s while the lock is held: %v", marker, err)
	}
	unlock()
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("build marker %s survived release", marker)
	}

	// A stale marker for a dead PID is not a live build.
	stale := filepath.Join(home, buildMarkerPrefix+"999999"+buildMarkerSuffix)
	if err := os.WriteFile(stale, []byte("999999\n2000-01-01T00:00:00Z\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if live := liveBuildMarkers(home); len(live) != 0 {
		t.Fatalf("liveBuildMarkers with only a stale marker = %v, want none", live)
	}
	if err := checkNoLiveBuildMarkers(home, "pruning the dependency store"); err != nil {
		t.Fatalf("checkNoLiveBuildMarkers with only a stale marker = %v, want nil", err)
	}
}

// B4-L6 (clean side): a real `deps clean` refuses loudly while a
// build runs in another project (a live foreign marker), and runs
// once that build is gone.
func TestCycle4B_DepsCleanRefusesWhileBuildRunning(t *testing.T) {
	dir, home, fs := cycle4BProjectFS(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: CleanTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	if lib.ExtensionDepsBox == nil {
		t.Fatal("test setup: ExtensionDepsBox should be open when aixfy.yml exists")
	}
	store := resolver.DefaultLocalRepository().RepositoryPath
	if store == "" {
		t.Fatal("test setup: no dependency store path")
	}
	if err := os.MkdirAll(store, 0755); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}
	// B6-L2: an existing-but-empty store is a no-op clean that
	// takes no lock at all, so the refusal below only applies to
	// a store with something to delete. The planted jar is the
	// newest version of its artifact, so the clean keeps it and
	// removes nothing.
	writeStoreFile(t, filepath.Join(store, "com/example/foo/1.0/foo-1.0.jar"), "fake")
	dc := NewDepsCommand(fs, services.NewLogger(), lib)

	cleanup := cycle4BLiveMarker(t, home)
	if code := dc.RunDepsClean(false); code == 0 {
		cleanup()
		t.Fatal("deps clean succeeded while a build ran in another project, want a loud refusal")
	}
	cleanup()

	if code := dc.RunDepsClean(false); code != 0 {
		t.Fatalf("deps clean returned %d after the foreign build ended, want 0", code)
	}
}

// B4-L7 (upgrade side): an upgrade refuses loudly — before any
// network call — while a build runs in any project.
func TestCycle4B_UpgradeRefusesWhileBuildRunning(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["v9.9.9"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
	u := newUpgradeTestCommand(t, api)
	home := os.Getenv("AIXFY_HOME")

	cleanup := cycle4BLiveMarker(t, home)
	var code int
	_, errOut := captureStdoutStderr(t, func() { code = u.Run(false, "", "9.9.9") })
	cleanup()
	if code == 0 {
		t.Fatal("upgrade succeeded while a build was running, want a loud refusal")
	}
	if !strings.Contains(errOut, "build is already running") {
		t.Errorf("locked upgrade did not say a build is running: %q", errOut)
	}
	if len(api.pathsSnapshot()) != 0 {
		t.Errorf("locked upgrade made API calls; paths seen: %v", api.pathsSnapshot())
	}
}

// B4-L6/B4-L7 constraint: the global probes must not turn a
// previously non-blocking read-only command into a blocking one.
// `deps outdated` takes no lock, so it must still succeed while an
// upgrade holds the upgrade lock.
func TestCycle4B_ReadOnlyOutdatedIgnoresUpgradeLock(t *testing.T) {
	_, fs, lib := cycle2BLockTestProject(t)
	home := os.Getenv("AIXFY_HOME")
	release, err := acquirePidLock(filepath.Join(home, upgradeLockFileName), "upgrade")
	if err != nil {
		t.Fatalf("pre-hold the upgrade lock: %v", err)
	}
	defer release()
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.RunOutdated(false); code != 0 {
		t.Fatalf("read-only deps outdated failed with %d while an upgrade held the upgrade lock, want 0 (it takes no lock)", code)
	}
}
