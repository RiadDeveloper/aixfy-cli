package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Cross-project resolution snapshot (2026-12-23): a resolution
// recorded by one project populates a fresh project's box with
// no Gradle launch and no download; a missing artifact file or
// a dynamic version root is a miss and the real resolver runs.
func TestResolutionSnapshotAcrossProjects(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AIXFY_HOME", home)
	deadProxyEnv(t)

	roots := []string{"com.squareup.retrofit2:retrofit:2.11.0"}
	cfg := config.NewDefaultConfig()
	cfg.Resolver = "gradle"

	// Project A: seed the shared store with the artifact a real
	// Gradle sync would have cached, put it in A's box, record.
	dirA := t.TempDir()
	if err := os.WriteFile(filepath.Join(dirA, "aixfy.yml"), []byte("name: A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	jarPath := filepath.Join(home, "dependencies", "com", "squareup", "retrofit2", "retrofit", "2.11.0", "retrofit-2.11.0.jar")
	if err := os.MkdirAll(filepath.Dir(jarPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jarPath, []byte("fake-jar-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	fsA, err := services.NewFileService(dirA, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	libA, err := services.NewLibService(fsA, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dcA := NewDepsCommand(fsA, services.NewLogger(), libA)
	art := resolver.Artifact{
		Coordinate:   roots[0],
		Scope:        resolver.ScopeCompile,
		ArtifactFile: jarPath,
		Packaging:    "jar",
	}
	if err := libA.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{roots[0]: art}); err != nil {
		t.Fatal(err)
	}
	dcA.recordResolutionSnapshot(cfg, nil, roots, false)

	// Project B: fresh box, same roots, Gradle resolver, dead
	// proxy — the snapshot must satisfy the sync alone.
	dirB := t.TempDir()
	if err := os.WriteFile(filepath.Join(dirB, "aixfy.yml"), []byte("name: B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fsB, err := services.NewFileService(dirB, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	libB, err := services.NewLibService(fsB, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dcB := NewDepsCommand(fsB, services.NewLogger(), libB)
	if err := dcB.syncProjectDeps(cfg, nil, roots, false, false); err != nil {
		t.Fatalf("snapshot sync in fresh project: %v", err)
	}
	got, err := libB.ExtensionDepsBox.Get(roots[0])
	if err != nil || got == nil || got.ArtifactFile != jarPath {
		t.Fatalf("fresh project box = %+v, %v; want the recorded artifact", got, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".aixfy-gradle")); !os.IsNotExist(err) {
		t.Fatal("snapshot sync spawned Gradle (~/.aixfy-gradle exists)")
	}

	// A different exclude set is a different resolution: miss.
	cfgEx := config.NewDefaultConfig()
	cfgEx.Resolver = "gradle"
	cfgEx.Excludes = []string{"com.squareup.okio:okio"}
	if dcB.applyResolutionSnapshot(cfgEx, nil, roots, false) {
		t.Fatal("snapshot applied despite different excludes")
	}

	// Artifact file gone: miss, the real resolver must run.
	if err := os.Remove(jarPath); err != nil {
		t.Fatal(err)
	}
	if dcB.applyResolutionSnapshot(cfg, nil, roots, false) {
		t.Fatal("snapshot applied with the artifact file missing")
	}
}

func TestResolutionSnapshotDynamicRootsNeverCached(t *testing.T) {
	cfg := config.NewDefaultConfig()
	for _, coord := range []string{
		"com.example:lib:1.+",
		"com.example:lib:[1.0,2.0)",
		"com.example:lib:1.0-SNAPSHOT",
		"com.example:lib:latest",
	} {
		if _, ok := resolutionSnapshotPath(cfg, nil, []string{coord}, false); ok {
			t.Errorf("dynamic root %s must not use the snapshot cache", coord)
		}
	}
	if _, ok := resolutionSnapshotPath(cfg, nil, []string{"com.example:lib:1.0.0"}, false); !ok {
		t.Error("a fixed version root must be snapshot-cacheable")
	}
}
