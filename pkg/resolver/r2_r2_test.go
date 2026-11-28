package resolver

import (
	"os"
	"path/filepath"
	"testing"
)

// R2-R2: parent and relocation coordinates are never interpolated —
// a CI-friendly ${revision} parent (or relocation) fails the POM
// lookup on the literal placeholder name.
func TestR2R2_RevisionParentResolves(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:parent:1.0", pomDoc("com.example", "parent", "1.0",
		`<dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>2.0</version></dependency></dependencies></dependencyManagement>`))
	writeFixPom(t, local, "com.example:lib:2.0", pomDoc("com.example", "lib", "2.0", ""))
	writeFixPom(t, local, "com.example:child:1.0", pomDoc("com.example", "child", "1.0",
		`<parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>${revision}</version></parent>`+
			`<properties><revision>1.0</revision></properties>`+
			`<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:child:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve with ${revision} parent failed: %v", err)
	}
	for _, a := range arts {
		if a.Coordinate == "com.example:lib:2.0" {
			return
		}
	}
	t.Fatalf("parent-managed lib did not resolve, got %+v", arts)
}

// The relative-path parent lookup must compare against the
// INTERPOLATED parent coordinates: a parent pom.xml sitting next to
// the child (../pom.xml) names the literal version, and the raw
// ${revision} comparison rejects it.
func TestR2R2_RevisionParentViaRelativePath(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:lib:2.0", pomDoc("com.example", "lib", "2.0", ""))
	writeFixPom(t, local, "com.example:child:1.0", pomDoc("com.example", "child", "1.0",
		`<parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>${revision}</version></parent>`+
			`<properties><revision>1.0</revision></properties>`+
			`<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId></dependency></dependencies>`))
	// The parent POM exists ONLY as ../pom.xml next to the child in
	// the local store — no com.example:parent:1.0 in the repo.
	relParent := pomDoc("com.example", "parent", "1.0",
		`<dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>2.0</version></dependency></dependencies></dependencyManagement>`)
	relPath := filepath.Join(dir, "com", "example", "child", "pom.xml")
	if err := os.WriteFile(relPath, []byte(relParent), 0644); err != nil {
		t.Fatal(err)
	}
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:child:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve with ${revision} parent via relativePath failed: %v", err)
	}
	for _, a := range arts {
		if a.Coordinate == "com.example:lib:2.0" {
			return
		}
	}
	t.Fatalf("parent-managed lib did not resolve via relativePath, got %+v", arts)
}

func TestR2R2_RevisionRelocationResolves(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:new:1.0", pomDoc("com.example", "new", "1.0", ""))
	writeFixPom(t, local, "com.example:old:1.0", pomDoc("com.example", "old", "1.0",
		`<properties><revision>1.0</revision></properties>`+
			`<distributionManagement><relocation><groupId>com.example</groupId><artifactId>new</artifactId><version>${revision}</version></relocation></distributionManagement>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:old:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve with ${revision} relocation failed: %v", err)
	}
	for _, a := range arts {
		if a.Coordinate == "com.example:new:1.0" {
			return
		}
	}
	t.Fatalf("relocated artifact did not resolve, got %+v", arts)
}
