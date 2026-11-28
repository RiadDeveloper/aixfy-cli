package resolver

import (
	"testing"
)

// R2-R3: resolveCoordVersion drops the dependency type for the
// dependencyManagement lookup, so a parent-managed BOM import
// version is never found: the lookup builds a 3-part g:a:version
// coordinate (ConflictKey g:a:jar) but the BOM entry is g:a:pom.
func TestR2R3_ParentManagedBomImportVersionResolves(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	// The parent pins the BOM version as a plain pom-type
	// management entry (no import scope): it is the version
	// record the child's version-less import must find. (An
	// import-scoped entry in the parent would be consumed by the
	// parent's own BOM-import processing instead — separate case.)
	writeFixPom(t, local, "com.example:parent:1.0", pomDoc("com.example", "parent", "1.0",
		`<dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>bom</artifactId><version>1.0</version><type>pom</type></dependency></dependencies></dependencyManagement>`))
	bomPom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>bom</artifactId><version>1.0</version><packaging>pom</packaging>` +
		`<dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>2.0</version></dependency></dependencies></dependencyManagement></project>`
	writeFixPom(t, local, "com.example:bom:1.0", bomPom)
	writeFixPom(t, local, "com.example:lib:2.0", pomDoc("com.example", "lib", "2.0", ""))
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version></parent>`+
			`<dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>bom</artifactId><type>pom</type><scope>import</scope></dependency></dependencies></dependencyManagement>`+
			`<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve with parent-managed BOM import failed: %v", err)
	}
	for _, a := range arts {
		if a.Coordinate == "com.example:lib:2.0" {
			return
		}
	}
	t.Fatalf("BOM-managed lib did not resolve, got %+v", arts)
}
