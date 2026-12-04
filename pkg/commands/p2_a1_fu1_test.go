package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/resolver"
)

// materializeAarClassesJar writes the extracted classes.jar a local
// AAR resolves to, mirroring the post-extraction state the real
// `ide`/`sync` flow guarantees before the writer runs (B8R3-01: a
// stale — unextracted — AAR is skipped, not written, so the
// classes.jar must really exist for the library XML to appear).
func materializeAarClassesJar(t *testing.T, art resolver.Artifact) {
	t.Helper()
	jar, err := art.ClassesJar()
	if err != nil {
		t.Fatalf("ClassesJar: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(jar), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jar, []byte("fake classes jar"), 0644); err != nil {
		t.Fatal(err)
	}
}

// IDE lib sync must not break for local deps in sub-directories
// (P2 FU1 side observation): the library file for "a/foo.aar" is
// .idea/libraries/a/foo_aar.xml, and its parent directory was never
// created, so the sync failed with "no such file or directory".
func TestUpdateIntellijLibIndexSubdirLocalDeps(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".idea"), 0755); err != nil {
		t.Fatal(err)
	}
	dc := testDepsCommand(t, dir)
	extension := []resolver.Artifact{
		{Coordinate: "a/foo.aar", ArtifactFile: filepath.Join(dir, "deps", "a", "foo.aar"), Packaging: "aar"},
		{Coordinate: "b/foo.aar", ArtifactFile: filepath.Join(dir, "deps", "b", "foo.aar"), Packaging: "aar"},
	}
	for _, art := range extension {
		materializeAarClassesJar(t, art)
	}
	if err := dc.updateIntellijLibIndex(nil, extension); err != nil {
		t.Fatalf("updateIntellijLibIndex: %v", err)
	}
	for _, want := range []string{"a/foo_aar.xml", "b/foo_aar.xml"} {
		if _, err := os.Stat(filepath.Join(dir, ".idea", "libraries", want)); err != nil {
			t.Fatalf("missing library file %s: %v", want, err)
		}
	}
}

// Stale library files in sub-directories must be pruned like
// top-level ones, while hand-added files (names outside the
// generated pattern) are left alone.
func TestUpdateIntellijLibIndexPrunesStaleNestedLibs(t *testing.T) {
	dir := t.TempDir()
	libsDir := filepath.Join(dir, ".idea", "libraries")
	if err := os.MkdirAll(filepath.Join(libsDir, "old"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libsDir, "old", "foo_aar.xml"), []byte(intellijLibXMLMarker+"stale"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libsDir, "hand added.xml"), []byte("hand"), 0644); err != nil {
		t.Fatal(err)
	}
	dc := testDepsCommand(t, dir)
	extension := []resolver.Artifact{
		{Coordinate: "a/foo.aar", ArtifactFile: filepath.Join(dir, "deps", "a", "foo.aar"), Packaging: "aar"},
	}
	for _, art := range extension {
		materializeAarClassesJar(t, art)
	}
	if err := dc.updateIntellijLibIndex(nil, extension); err != nil {
		t.Fatalf("updateIntellijLibIndex: %v", err)
	}
	if _, err := os.Stat(filepath.Join(libsDir, "old", "foo_aar.xml")); !os.IsNotExist(err) {
		t.Fatalf("stale nested library file was not pruned")
	}
	if _, err := os.Stat(filepath.Join(libsDir, "hand added.xml")); err != nil {
		t.Fatalf("hand-added library file must be kept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(libsDir, "a", "foo_aar.xml")); err != nil {
		t.Fatalf("current nested library file must exist: %v", err)
	}
}
