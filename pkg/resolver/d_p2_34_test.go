package resolver

import (
	"os"
	"path/filepath"
	"testing"
)

// A remote/store POM's <relativePath> — relative or absolute,
// naming the pom file or its directory — is never honoured:
// the parent resolves through the repositories only, so a POM
// cannot point the resolver at an arbitrary local file and
// have it trusted as the parent. With no repository parent,
// resolution fails naming the parent coordinate.

func TestParentAbsoluteRelativePathIgnored(t *testing.T) {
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
	_, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err == nil {
		t.Fatal("absolute relativePath parent must NOT resolve: the parent is not in any repository")
	}
}

func TestParentAbsoluteRelativePathDirectoryIgnored(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	// Same, but the absolute relativePath names the directory
	// holding pom.xml.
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
	if _, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil); err == nil {
		t.Fatal("absolute relativePath directory must NOT resolve: the parent is not in any repository")
	}
}
