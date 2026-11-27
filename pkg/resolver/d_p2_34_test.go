package resolver

import (
	"os"
	"path/filepath"
	"testing"
)

// D-P2-34: resolveParentPom treated an absolute <relativePath>
// as relative — filepath.Join(dir, "/abs/pom.xml") concatenates
// instead of discarding the dir, so the parent was never found
// at its real location and resolution fell back to the (empty)
// repositories. An absolute path must be used as-is, whether it
// names the pom file or the directory holding it.

func TestParentAbsoluteRelativePathUsed(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	// The parent POM lives outside the child directory and
	// outside the repository layout, at an absolute path.
	parentDir := filepath.Join(dir, "elsewhere")
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		t.Fatal(err)
	}
	parentPom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version><properties><lib.ver>1.5.0</lib.ver></properties></project>`
	parentPath := filepath.Join(parentDir, "parent-pom.xml")
	if err := os.WriteFile(parentPath, []byte(parentPom), 0644); err != nil {
		t.Fatal(err)
	}
	childPom := `<project><modelVersion>4.0.0</modelVersion><artifactId>app</artifactId><parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version><relativePath>` + parentPath + `</relativePath></parent><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>${lib.ver}</version></dependency></dependencies></project>`
	writeFixPom(t, local, "com.example:app:1.0", childPom)
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("absolute relativePath parent must resolve: %v", err)
	}
	var coords []string
	for _, a := range arts {
		coords = append(coords, a.Coordinate)
	}
	if len(coords) != 2 || coords[1] != "com.example:lib:1.5.0" {
		t.Fatalf("expected app + lib (version from the absolute-path parent's property), got %v", coords)
	}
}

func TestParentAbsoluteRelativePathDirectory(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	// Same, but the absolute relativePath names the directory
	// holding pom.xml — Maven accepts that too.
	parentDir := filepath.Join(dir, "elsewhere")
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		t.Fatal(err)
	}
	parentPom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version><properties><lib.ver>1.5.0</lib.ver></properties></project>`
	if err := os.WriteFile(filepath.Join(parentDir, "pom.xml"), []byte(parentPom), 0644); err != nil {
		t.Fatal(err)
	}
	childPom := `<project><modelVersion>4.0.0</modelVersion><artifactId>app</artifactId><parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version><relativePath>` + parentDir + `</relativePath></parent><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>${lib.ver}</version></dependency></dependencies></project>`
	writeFixPom(t, local, "com.example:app:1.0", childPom)
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("absolute relativePath directory must resolve: %v", err)
	}
	if len(arts) != 2 || arts[1].Coordinate != "com.example:lib:1.5.0" {
		t.Fatalf("expected app + lib:1.5.0, got %v", arts)
	}
}
