package services

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
)

// D-P2-10: the override replacement Coordinate was built from
// pomIDs[0] — zip order, so a fat jar carrying several
// pom.properties could name a shaded dependency instead of itself;
// and findBoxArtifact scanned the box in map order.

// writeTestJarMulti writes a zip with the entries in the given
// order (a map would lose the order the test depends on).
func writeTestJarMulti(t *testing.T, path string, entries [][2]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, e := range entries {
		w, err := zw.Create(e[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e[1])); err != nil {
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

func TestValidateOverridesFatJarPicksOwnIdentity(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "lib", "appinventor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "deps"), 0755); err != nil {
		t.Fatal(err)
	}
	// A fat jar: the shaded dependency's pom.properties comes
	// FIRST in zip order, the jar's own second. Pre-fix the
	// replacement coordinate was built from pomIDs[0], so
	// validation blamed a "shaded-dep" nobody declared.
	writeTestJarMulti(t, filepath.Join(dir, "deps", "gson-2.15.0.jar"), [][2]string{
		{"META-INF/maven/com.other/shaded-dep/pom.properties", "groupId=com.other\nartifactId=shaded-dep\nversion=1.0\n"},
		{"META-INF/maven/com.google.code.gson/gson/pom.properties", "groupId=com.google.code.gson\nartifactId=gson\nversion=2.15.0\n"},
	})
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	box, err := resolver.OpenCacheBox(t.TempDir(), "ext")
	if err != nil {
		t.Fatal(err)
	}
	ls := &LibService{fs: fs, lgr: NewLogger(), ExtensionDepsBox: box}
	cfg := &config.Config{
		ProvidedDependencies: []string{"com.google.code.gson:gson:2.10.1"},
		Override:             []string{"gson-2.15.0.jar"},
	}
	if err := ls.ValidateOverrides(cfg); err != nil {
		t.Fatalf("fat-jar file override failed validation: %v", err)
	}
	// The replacement coordinate itself must name the jar, not
	// the shaded dependency: pre-fix it was built from pomIDs[0]
	// (zip order), so it came out com.other:shaded-dep:1.0 and
	// the merged artifact was recorded under the wrong identity.
	pairs, err := ls.resolveOverrideReplacements(cfg)
	if err != nil {
		t.Fatalf("resolveOverrideReplacements: %v", err)
	}
	if len(pairs) != 1 {
		t.Fatalf("want 1 pair, got %d", len(pairs))
	}
	if pairs[0].replacement.Coordinate != "com.google.code.gson:gson:2.15.0" {
		t.Errorf("replacement coordinate = %q, want com.google.code.gson:gson:2.15.0", pairs[0].replacement.Coordinate)
	}
}

func TestPickJarMavenID(t *testing.T) {
	ids := []mavenID{
		{group: "com.other", artifact: "shaded-dep", version: "1.0"},
		{group: "com.google.code.gson", artifact: "gson", version: "2.15.0"},
	}
	// File-stem match wins over zip/sorted order.
	if id, ok := pickJarMavenID(ids, "gson-2.15.0.jar"); !ok || id.artifact != "gson" || id.version != "2.15.0" {
		t.Errorf("pickJarMavenID(gson jar) = %+v, %v, want gson 2.15.0", id, ok)
	}
	// No stem match: first in sorted group:artifact:version order.
	if id, ok := pickJarMavenID(ids, "unknown-9.9.jar"); !ok || id.group != "com.google.code.gson" || id.artifact != "gson" {
		t.Errorf("pickJarMavenID(unknown jar) = %+v, %v, want first sorted (gson)", id, ok)
	}
	if _, ok := pickJarMavenID(nil, "gson-2.15.0.jar"); ok {
		t.Error("pickJarMavenID(nil) returned an id, want none")
	}
}

func TestFindBoxArtifactDeterministic(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.example:lib:2.0": {Coordinate: "com.example:lib:2.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/lib-2.0.jar", Packaging: "jar"},
		"com.example:lib:1.0": {Coordinate: "com.example:lib:1.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/lib-1.0.jar", Packaging: "jar"},
	})
	var first string
	for i := 0; i < 50; i++ {
		art := ls.findBoxArtifact("com.example", "lib")
		if art == nil {
			t.Fatal("findBoxArtifact returned nil")
		}
		if first == "" {
			first = art.Coordinate
		} else if art.Coordinate != first {
			t.Fatalf("attempt %d: got %s, want %s every time", i, art.Coordinate, first)
		}
	}
	// Sorted keys: the 1.0 key sorts first.
	if first != "com.example:lib:1.0" {
		t.Errorf("findBoxArtifact = %s, want com.example:lib:1.0 (sorted-first key)", first)
	}
}
