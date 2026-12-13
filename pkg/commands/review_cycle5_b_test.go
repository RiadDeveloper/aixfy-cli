package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Review loop 2026-12-03, cycle 5, area B (create / sync / deps /
// IDE / NDK / locks): one targeted test per finding, each failing
// before its fix and passing after.

// B5-L1: B4-L2 overreach — `group:*:*` / `*:module:*` were falsely
// rejected under Gradle, although a `*` version means "any version"
// on the Maven side and the group-only / module-only rule expresses
// exactly that in Gradle. Only a REAL version combined with a
// wildcard side has no Gradle form.
func TestCycle5B_GradleExcludeRulesStarVersion(t *testing.T) {
	rules, err := gradleExcludeRules([]string{"com.example:*:*"})
	if err != nil {
		t.Fatalf("gradleExcludeRules(com.example:*:*) = error %v, want a group-only rule", err)
	}
	if !strings.Contains(rules, `exclude group: "com.example"`) || strings.Contains(rules, "module") {
		t.Fatalf("com.example:*:* must render as a group-only rule, got:\n%s", rules)
	}

	rules, err = gradleExcludeRules([]string{"*:foo:*"})
	if err != nil {
		t.Fatalf("gradleExcludeRules(*:foo:*) = error %v, want a module-only rule", err)
	}
	if !strings.Contains(rules, `exclude module: "foo"`) || strings.Contains(rules, "group") {
		t.Fatalf("*:foo:* must render as a module-only rule, got:\n%s", rules)
	}

	// A real version with a wildcard side still fails loudly.
	for _, bad := range []string{"com.example:*:1.0", "*:foo:2.0"} {
		if _, err := gradleExcludeRules([]string{bad}); err == nil {
			t.Fatalf("gradleExcludeRules(%q) succeeded, want a loud error (Gradle cannot express a wildcard at one version)", bad)
		} else if !strings.Contains(err.Error(), bad) {
			t.Fatalf("gradleExcludeRules(%q) error = %v, want it to name the entry", bad, err)
		}
	}

	// A wildcard in both segments still has no Gradle form.
	if _, err := gradleExcludeRules([]string{"*:*:*"}); err == nil {
		t.Fatalf("gradleExcludeRules(*:*:*) succeeded, want a loud error")
	}
}

// B5-L2: a second concurrent `deps clean` was told "another aixfy
// upgrade is already running" — acquirePidLock's messages were
// hardcoded for the upgrade although the store-clean lock shares
// it. Each lock must name itself.
func TestCycle5B_StoreCleanLockNamesDepsClean(t *testing.T) {
	_, home, _ := cycle4BProjectFS(t)
	release, err := acquireStoreCleanLock(home)
	if err != nil {
		t.Fatalf("first store-clean acquire: %v", err)
	}
	defer release()
	if _, err := acquireStoreCleanLock(home); err == nil {
		t.Fatal("second store-clean acquire succeeded while the lock is held")
	} else if !strings.Contains(err.Error(), "deps clean") {
		t.Fatalf("second store-clean acquire error = %v, want it to name the deps clean", err)
	} else if strings.Contains(err.Error(), "upgrade") {
		t.Fatalf("second store-clean acquire error = %v, must not blame an upgrade", err)
	}

	// The upgrade lock still names the upgrade.
	release2, err := acquirePidLock(filepath.Join(home, upgradeLockFileName), "upgrade")
	if err != nil {
		t.Fatalf("first upgrade acquire: %v", err)
	}
	defer release2()
	if _, err := acquirePidLock(filepath.Join(home, upgradeLockFileName), "upgrade"); err == nil {
		t.Fatal("second upgrade acquire succeeded while the lock is held")
	} else if !strings.Contains(err.Error(), "upgrade") {
		t.Fatalf("second upgrade acquire error = %v, want it to name the upgrade", err)
	}
}

// cycle5BDepsCleanProject builds the minimal project a deps-clean
// test needs: an aixfy.yml, an open ExtensionDepsBox, and the
// dependency store directory.
func cycle5BDepsCleanProject(t *testing.T) (*DepsCommand, *services.FileService) {
	t.Helper()
	dir, _, fs := cycle4BProjectFS(t)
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
	return NewDepsCommand(fs, services.NewLogger(), lib), fs
}

// B5-L3 (+ matrix M-1): a dry-run `deps clean` still took the
// per-project build lock and refused while a build ran in the same
// project, despite "dry-run stays lock-free". A dry run deletes
// nothing, so it must take no lock at all; a real clean must still
// refuse under the same lock.
func TestCycle5B_DepsCleanDryRunIgnoresBuildLock(t *testing.T) {
	dc, fs := cycle5BDepsCleanProject(t)
	// B6-L2: the store must hold a file here — an empty store is
	// a no-op clean that takes no lock at all, so the refusal
	// below only applies to a store with something to delete. The
	// planted jar is the newest version of its artifact, so the
	// clean keeps it and removes nothing.
	store := resolver.DefaultLocalRepository().RepositoryPath
	planted := filepath.Join(store, "com", "example", "foo", "1.0", "foo-1.0.jar")
	if err := os.MkdirAll(filepath.Dir(planted), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planted, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire build lock: %v", err)
	}
	if code := dc.RunDepsClean(true); code != 0 {
		unlock()
		t.Fatalf("dry-run deps clean returned %d while a build held the lock, want 0 (a dry run deletes nothing and takes no lock)", code)
	}
	// The real clean under the same lock still refuses loudly.
	if code := dc.RunDepsClean(false); code == 0 {
		unlock()
		t.Fatal("real deps clean succeeded while a build held the lock, want a loud refusal")
	}
	unlock()

	if code := dc.RunDepsClean(false); code != 0 {
		t.Fatalf("real deps clean returned %d with no lock held, want 0", code)
	}
}

// B5-L4: `aixfy jetify` rewrote shared store jars but never checked
// live build markers and took no global lock — it exited 0 with a
// live foreign marker planted while `deps clean` on the same marker
// exited 1. Jetify must refuse loudly while any build runs, the
// same way clean and upgrade do. It takes no global lock itself:
// the marker scan after the build lock is the narrow safe form
// (a lock would have to be held across the whole rewrite, and the
// build side already probes the store-clean/upgrade locks only).
// B7-L4: the fixture keeps a jar in deps/ — an empty project is a
// lock-free no-op now, so the marker refusal only triggers when
// the run actually has files to rewrite.
func TestCycle5B_JetifyRefusesWhileBuildRunning(t *testing.T) {
	dir, home, fs := cycle4BProjectFS(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: JetTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	depsDir := filepath.Join(dir, "deps")
	if err := os.MkdirAll(depsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depsDir, "x.jar"), []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	j := NewJetifyCommand(fs, services.NewLogger(), lib)

	cleanup := cycle4BLiveMarker(t, home)
	var code int
	_, errOut := captureStdoutStderr(t, func() { code = j.Run(false, false) })
	cleanup()
	if code == 0 {
		t.Fatal("jetify succeeded while a build ran in another project, want a loud refusal")
	}
	if !strings.Contains(errOut, "build is already running") {
		t.Fatalf("locked jetify did not say a build is running: %q", errOut)
	}

	// With no build running, jetify gets past the marker check —
	// it then fails on the missing jetifier jar in this bare
	// fixture, but never with a build-running refusal.
	out, errOut2 := captureStdoutStderr(t, func() { code = j.Run(false, false) })
	if strings.Contains(out+errOut2, "build is already running") {
		t.Fatalf("jetify with no build running still refused on a marker: stdout %q stderr %q", out, errOut2)
	}
}

// B5-L5 (drift half): `ideSyncDrift` stayed silent when
// last_sync.json existed but was unreadable or unparseable, so
// `aixfy ide` wrote editor files from the stale box with no
// warning at all. A missing file still means "nothing to compare"
// (a fresh project), but a present-but-broken file must warn.
func TestCycle5B_IdeSyncDriftWarnsOnBrokenLastSync(t *testing.T) {
	dir, _, fs := cycle4BProjectFS(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("resolver: gradle\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fs.DotAIXFYDir(), 0755); err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(fs.DotAIXFYDir(), "last_sync.json")

	// Missing file: silent, as before.
	if got := ideSyncDrift(fs, cfg); got != "" {
		t.Fatalf("ideSyncDrift without last_sync.json = %q, want empty", got)
	}

	// Present but torn JSON: warn, naming the file.
	if err := os.WriteFile(metaPath, []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := ideSyncDrift(fs, cfg); got == "" {
		t.Fatal("ideSyncDrift on a corrupt last_sync.json = empty, want a warning that the sync state is unknown")
	} else if !strings.Contains(got, "last_sync.json") {
		t.Fatalf("ideSyncDrift on a corrupt last_sync.json = %q, want it to name last_sync.json", got)
	}

	// Present but unreadable (a directory in the file's place):
	// warn too, not silent.
	if err := os.Remove(metaPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(metaPath, 0755); err != nil {
		t.Fatal(err)
	}
	if got := ideSyncDrift(fs, cfg); got == "" {
		t.Fatal("ideSyncDrift on an unreadable last_sync.json = empty, want a warning")
	} else if !strings.Contains(got, "last_sync.json") {
		t.Fatalf("ideSyncDrift on an unreadable last_sync.json = %q, want it to name last_sync.json", got)
	}
}

// B5-L5 (write half): saveSyncMetadata must leave a complete,
// parseable last_sync.json — written atomically, so a kill
// mid-write can never leave a torn file behind — and must keep
// the file's mode (a 0600 file stays 0600).
func TestCycle5B_SaveSyncMetadataAtomicAndModePreserving(t *testing.T) {
	dir, _, fs := cycle4BProjectFS(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: SyncTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	meta := SyncMetadata{Dependencies: []string{"com.google.code.gson:gson:2.10.1"}, Resolver: "maven", YmlResolver: "maven"}
	if err := dc.saveSyncMetadata(meta); err != nil {
		t.Fatalf("saveSyncMetadata: %v", err)
	}
	metaPath := filepath.Join(fs.DotAIXFYDir(), "last_sync.json")
	data, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	var back SyncMetadata
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("last_sync.json after save is not valid JSON: %v (%q)", err, data)
	}
	if len(back.Dependencies) != 1 || back.Dependencies[0] != "com.google.code.gson:gson:2.10.1" {
		t.Fatalf("last_sync.json round-trip lost the dependencies: %+v", back)
	}
	// No temp file left behind by the atomic write.
	entries, err := os.ReadDir(fs.DotAIXFYDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".components-order-") || strings.HasPrefix(e.Name(), ".last_sync-") {
			t.Fatalf("atomic write left a temp file behind: %s", e.Name())
		}
	}
	// A 0600 file keeps its mode through a re-save. Compare
	// against the mode the file actually has after the chmod,
	// not a literal 0600: Go reports any writable file as 0666
	// on Windows, so an exact-bits assertion can never pass
	// there (cycle-5 CI run 47193584222).
	if err := os.Chmod(metaPath, 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := dc.saveSyncMetadata(meta); err != nil {
		t.Fatalf("saveSyncMetadata (re-save): %v", err)
	}
	if fi, err := os.Stat(metaPath); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("last_sync.json mode after re-save = %o, want the pre-save mode %o", fi.Mode().Perm(), before.Mode().Perm())
	}
}
