package resolver

import (
	"testing"
)

// NEW-18 (found during the D-P2-14 fix): a BOM import whose own
// groupId/artifactId is a placeholder failed — D-P2-14 covered
// regular deps, not the import entry itself, and resolveCoordVersion
// only interpolates the version, so the BOM lookup failed on the
// literal placeholder name.

func TestBomImportPlaceholderGroupResolves(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:bom:1.0", pomDoc("com.example", "bom", "1.0",
		`<packaging>pom</packaging><dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>2.0</version></dependency></dependencies></dependencyManagement>`))
	writeFixPom(t, local, "com.example:lib:2.0", pomDoc("com.example", "lib", "2.0", ""))
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<properties><bom.group>com.example</bom.group></properties>`+
			`<dependencyManagement><dependencies><dependency><groupId>${bom.group}</groupId><artifactId>bom</artifactId><version>1.0</version><type>pom</type><scope>import</scope></dependency></dependencies></dependencyManagement>`+
			`<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	for _, a := range arts {
		if a.Coordinate == "com.example:lib:2.0" {
			return
		}
	}
	t.Fatalf("BOM-managed lib did not resolve, got %+v", arts)
}
