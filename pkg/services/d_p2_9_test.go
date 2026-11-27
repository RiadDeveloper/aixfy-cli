package services

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/resolver"
)

// D-P2-9: findCachedJarByArtifact matched "jetifier" by substring
// and took the first match in map order — a "jetifier-helper"
// artifact could win over the real jetifier, and which one won
// changed run to run.

func testFindCachedLib(t *testing.T, boxArts map[string]resolver.Artifact) *LibService {
	t.Helper()
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	box, err := resolver.OpenCacheBox(t.TempDir(), "buildlibs")
	if err != nil {
		t.Fatal(err)
	}
	if len(boxArts) > 0 {
		if err := box.PutAll(boxArts); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "deps"), 0755); err != nil {
		t.Fatal(err)
	}
	return &LibService{fs: fs, lgr: NewLogger(), BuildLibsBox: box}
}

func TestFindCachedJarByArtifactExactOnly(t *testing.T) {
	ls := testFindCachedLib(t, map[string]resolver.Artifact{
		// Substring-only matches: must never win for "jetifier".
		"com.example:jetifier-helper:9.9": {Coordinate: "com.example:jetifier-helper:9.9", ArtifactFile: "/cache/jetifier-helper-9.9.jar", Packaging: "jar"},
		"com.example:myjetifier:1.0":      {Coordinate: "com.example:myjetifier:1.0", ArtifactFile: "/cache/myjetifier-1.0.jar", Packaging: "jar"},
		// Exact matches: the newest version wins, deterministically.
		"com.example:jetifier:1.0": {Coordinate: "com.example:jetifier:1.0", ArtifactFile: "/cache/jetifier-1.0.jar", Packaging: "jar"},
		"com.example:jetifier:2.0": {Coordinate: "com.example:jetifier:2.0", ArtifactFile: "/cache/jetifier-2.0.jar", Packaging: "jar"},
		"org.other:jetifier:1.5":   {Coordinate: "org.other:jetifier:1.5", ArtifactFile: "/cache/other-jetifier-1.5.jar", Packaging: "jar"},
	})
	for i := 0; i < 50; i++ {
		got, err := ls.findCachedJarByArtifact("jetifier")
		if err != nil {
			t.Fatalf("findCachedJarByArtifact(jetifier) error: %v", err)
		}
		if got != "/cache/jetifier-2.0.jar" {
			t.Fatalf("attempt %d: got %q, want /cache/jetifier-2.0.jar (newest exact match)", i, got)
		}
	}
	// Case-insensitive exact match still works.
	got, err := ls.findCachedJarByArtifact("Jetifier")
	if err != nil || got != "/cache/jetifier-2.0.jar" {
		t.Fatalf("findCachedJarByArtifact(Jetifier) = %q, %v, want /cache/jetifier-2.0.jar, nil", got, err)
	}
}

func TestFindCachedJarByArtifactSubstringOnlyIsError(t *testing.T) {
	ls := testFindCachedLib(t, map[string]resolver.Artifact{
		"com.example:jetifier-helper:9.9": {Coordinate: "com.example:jetifier-helper:9.9", ArtifactFile: "/cache/jetifier-helper-9.9.jar", Packaging: "jar"},
	})
	if got, err := ls.findCachedJarByArtifact("jetifier"); err == nil {
		t.Fatalf("substring-only box returned %q, want an error", got)
	}
}
