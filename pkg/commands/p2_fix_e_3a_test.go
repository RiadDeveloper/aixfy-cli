package commands

// P2 fix-E repro test (2026-11-21, T4 aarrename 3a): original_names
// entries with whitespace always failed validation (used[pkg] vs
// used[strings.TrimSpace(pkg)]).

import (
	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

// writeFixEClassesJar writes a minimal (valid) classes.jar holding
// the given .class entries.
func writeFixEClassesJar(t *testing.T, path string, classes ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, c := range classes {
		w, err := zw.Create(c)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte{0xCA, 0xFE, 0xBA, 0xBE}); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// fixEPlanBC builds a BuildCommand + config for planRepackage tests:
// one shipped AAR with an extracted dir holding a manifest and
// (optionally) a classes.jar.
func fixEPlanBC(t *testing.T, withClassesJar bool, classes ...string) (*BuildCommand, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	rawDir := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(rawDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rawDir, "components.json"), []byte(`[{"type": "com.example.deps.deptest.DepTest"}]`), 0644); err != nil {
		t.Fatal(err)
	}
	art := resolver.Artifact{Coordinate: "com.example.a:foo:1.0", ArtifactFile: filepath.Join(dir, "a", "foo-1.0.aar"), Packaging: "aar"}
	extracted := filepath.Join(dir, "a", "foo-1.0")
	if err := os.MkdirAll(extracted, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extracted, "AndroidManifest.xml"), []byte(`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.a" />`), 0644); err != nil {
		t.Fatal(err)
	}
	if withClassesJar {
		writeFixEClassesJar(t, filepath.Join(extracted, "classes.jar"), classes...)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), shippedAarArts: []resolver.Artifact{art}}
	cfg := &config.Config{RepackageAars: []string{"com.example.a:foo"}}
	return bc, cfg
}

func TestFixE_OriginalNamesWhitespace(t *testing.T) {
	bc, cfg := fixEPlanBC(t, true, "com/foo/Bar.class")
	// The entry has surrounding whitespace — it names a real package.
	cfg.OriginalNames = []string{" com.foo "}
	if _, err := bc.planRepackage(cfg); err != nil {
		t.Fatalf("whitespace-padded original_names %q must match com/foo/Bar: %v", cfg.OriginalNames[0], err)
	}
}
