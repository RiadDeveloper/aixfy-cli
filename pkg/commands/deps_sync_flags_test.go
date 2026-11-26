package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// sync cache flags (gap 31): `aixfy sync --self/--manifest/
// --del-remote/--del-local/--no-sources`. --no-sources is only
// observable against a live resolver, so it is verified live on
// DepTest, not here; these tests cover the offline behaviour.

func TestSyncOutsideProjectFailsWithoutSelf(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.RunSyncWithOptions(false, false, false, false, false, SyncOptions{}); code == 0 {
		t.Fatalf("sync outside a project without --self succeeded, want a loud failure naming aixfy.yml")
	}
}

// P2-02 (audit 2026-11-23 CLI): `sync --self --manifest`
// outside a project silently dropped --manifest — the merge
// needs a project and the no-project early return fired first.
// Rejected loudly instead, like --del-remote/--del-local.
func TestSyncSelfManifestOutsideProjectRejected(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.RunSyncWithOptions(false, false, false, false, false, SyncOptions{Self: true, Manifest: true}); code == 0 {
		t.Fatalf("sync --self --manifest outside a project succeeded, want a loud rejection")
	}
}

// P1-01 (audit 2026-11-23 CLI): `sync --self --project-deps`
// outside a project syncs nothing yet printed "Sync complete."
// and exited 0 — --project-deps skips the dev fetch and the
// no-project early return fires before the project section.
// The combination is rejected loudly instead. Inside a project
// it is fine (the project section runs), so only the
// no-project case is covered here.
func TestSyncSelfProjectDepsOutsideProjectRejected(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.RunSyncWithOptions(false, true, false, false, false, SyncOptions{Self: true}); code == 0 {
		t.Fatalf("sync --self --project-deps outside a project succeeded, want a loud rejection")
	}
}

func TestDeleteRemoteDepsRemovesOnlyProjectClosure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: DelTest\n"), 0644); err != nil {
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
	if lib.ExtensionDepsBox == nil {
		t.Fatal("ExtensionDepsBox is nil in a project dir")
	}
	projectArt := resolver.Artifact{Coordinate: "com.example:demo:1.0", Scope: resolver.ScopeCompile, Packaging: "jar"}
	otherArt := resolver.Artifact{Coordinate: "com.other:other:2.0", Scope: resolver.ScopeCompile, Packaging: "jar"}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{
		projectArt.Coordinate: projectArt,
		otherArt.Coordinate:   otherArt,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{projectArt.Coordinate}
	// The Gradle branch of ExtensionDependencies returns the whole
	// box as the project closure (Gradle-box artifacts carry no
	// Dependencies edges to walk); the Maven branch filters by
	// reachability from the config roots, which is what this test
	// pins — only the listed coordinate goes, the unrelated one stays.
	cfg.Resolver = "maven"
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.deleteRemoteDeps(cfg); code != 0 {
		t.Fatalf("deleteRemoteDeps returned %d", code)
	}
	if art, err := lib.ExtensionDepsBox.Get(projectArt.Coordinate); err != nil {
		t.Fatalf("Get after --del-remote: %v", err)
	} else if art != nil {
		t.Fatalf("project dependency %s still in the box after --del-remote", projectArt.Coordinate)
	}
	if art, err := lib.ExtensionDepsBox.Get(otherArt.Coordinate); err != nil {
		t.Fatalf("Get after --del-remote: %v", err)
	} else if art == nil {
		t.Fatalf("unrelated dependency %s was removed by --del-remote", otherArt.Coordinate)
	}
}

func TestDeleteLocalAarsRemovesExtractionsNotFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: DelTest\n"), 0644); err != nil {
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
	depsDir := filepath.Join(dir, "deps")
	if err := os.MkdirAll(depsDir, 0755); err != nil {
		t.Fatal(err)
	}
	aar := filepath.Join(depsDir, "mylib.aar")
	if err := os.WriteFile(aar, []byte("PK\x03\x04"), 0644); err != nil {
		t.Fatal(err)
	}
	extracted := filepath.Join(fs.BuildAarsDir(), resolver.LocalAarExtractName("mylib.aar"))
	if err := os.MkdirAll(extracted, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extracted, "AndroidManifest.xml"), []byte("<manifest/>"), 0644); err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.deleteLocalAars(config.NewDefaultConfig()); code != 0 {
		t.Fatalf("deleteLocalAars returned %d", code)
	}
	if _, err := os.Stat(extracted); !os.IsNotExist(err) {
		t.Fatalf("extracted AAR dir %s still exists after --del-local", extracted)
	}
	if _, err := os.Stat(aar); err != nil {
		t.Fatalf("original AAR %s was touched by --del-local: %v", aar, err)
	}
}

func TestMergeProjectManifestsCopiesThroughWithNoDeps(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	manifest := `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.deltest"></manifest>`
	if err := os.WriteFile(filepath.Join(srcDir, "AndroidManifest.xml"), []byte(manifest), 0644); err != nil {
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
	if err := mergeProjectManifests(fs, lib, config.NewDefaultConfig(), nil, nil); err != nil {
		t.Fatalf("mergeProjectManifests: %v", err)
	}
	out, err := os.ReadFile(filepath.Join(fs.BuildFilesDir(), "AndroidManifest.xml"))
	if err != nil {
		t.Fatalf("merged manifest missing: %v", err)
	}
	if string(out) != manifest {
		t.Fatalf("merged manifest = %q, want the extension manifest copied through unchanged", string(out))
	}
}

// TestAnyScopeToFetch pins the P1-5 fix: the dev-deps fetch gate
// used to check ScopeCompile only, so a missing provided jar
// (recorded under ScopeProvided) never triggered a re-fetch.
func TestAnyScopeToFetch(t *testing.T) {
	if anyScopeToFetch(nil) {
		t.Fatalf("empty map must not trigger a fetch")
	}
	if anyScopeToFetch(map[resolver.Scope][]string{resolver.ScopeCompile: {}}) {
		t.Fatalf("empty scope lists must not trigger a fetch")
	}
	if !anyScopeToFetch(map[resolver.Scope][]string{resolver.ScopeCompile: {"g:a:1.0"}}) {
		t.Fatalf("a compile-scope entry must trigger a fetch")
	}
	if !anyScopeToFetch(map[resolver.Scope][]string{resolver.ScopeProvided: {"g:a:1.0"}}) {
		t.Fatalf("a provided-scope entry must trigger a fetch (P1-5)")
	}
	if !anyScopeToFetch(map[resolver.Scope][]string{resolver.ScopeRuntime: {"g:a:1.0"}}) {
		t.Fatalf("a runtime-scope entry must trigger a fetch")
	}
}
