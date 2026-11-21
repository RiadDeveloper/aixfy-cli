package resolver

import (
	"path/filepath"
	"testing"
)

// ClassesJar must resolve a local AAR through the extraction dir
// (P2 FU1b): the classes live in .AIXFY/build/extracted-aars/<name>,
// not next to the AAR file under deps/.
func TestClassesJarLocalAar(t *testing.T) {
	art := Artifact{
		Coordinate:   "a/foo.aar",
		ArtifactFile: filepath.Join("/proj", "deps", "a", "foo.aar"),
		Packaging:    "aar",
	}
	got, err := art.ClassesJar()
	if err != nil {
		t.Fatalf("ClassesJar: %v", err)
	}
	wantDir := filepath.Join("/proj", ".AIXFY", "build", "extracted-aars", LocalAarExtractName("a/foo.aar"))
	if got != filepath.Join(wantDir, "classes.jar") {
		t.Fatalf("ClassesJar = %q, want %q", got, filepath.Join(wantDir, "classes.jar"))
	}

	// Top-level local AAR: plain stem, same layout.
	top := Artifact{
		Coordinate:   "foo.aar",
		ArtifactFile: filepath.Join("/proj", "deps", "foo.aar"),
		Packaging:    "aar",
	}
	got, err = top.ClassesJar()
	if err != nil {
		t.Fatalf("ClassesJar: %v", err)
	}
	if got != filepath.Join("/proj", ".AIXFY", "build", "extracted-aars", "foo", "classes.jar") {
		t.Fatalf("top-level ClassesJar = %q", got)
	}
}

// A remote AAR keeps the old sibling-directory layout, and an
// artifact whose coordinate is a Maven coordinate (not a deps/
// path) never takes the local branch even if its file sits under
// a directory named deps.
func TestClassesJarRemoteAarUnchanged(t *testing.T) {
	remote := Artifact{
		Coordinate:   "com.example:foo:1.0",
		ArtifactFile: filepath.Join("/cache", "com", "example", "foo", "1.0", "foo-1.0.aar"),
		Packaging:    "aar",
	}
	got, err := remote.ClassesJar()
	if err != nil {
		t.Fatalf("ClassesJar: %v", err)
	}
	if got != filepath.Join("/cache", "com", "example", "foo", "1.0", "foo-1.0", "classes.jar") {
		t.Fatalf("remote ClassesJar = %q", got)
	}
}
