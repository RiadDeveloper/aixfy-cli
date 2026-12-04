package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
)

// The library XML for a local AAR must point at the extracted
// classes.jar, not the never-existing deps/<sub>/foo/classes.jar
// (P2 FU1b).
func TestUpdateIntellijLibIndexLocalAarPointsAtExtractedJar(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".idea"), 0755); err != nil {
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
	raw, err := os.ReadFile(filepath.Join(dir, ".idea", "libraries", "a", "foo_aar.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "extracted-aars") {
		t.Fatalf("library XML must reference the extracted classes.jar:\n%s", raw)
	}
}
