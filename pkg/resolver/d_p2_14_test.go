package resolver

import (
	"testing"
)

// D-P2-14: a dependency's groupId/artifactId/type/classifier
// placeholders were not interpolated (only BOMs go through
// Interpolate) — a dep like ${lib.group}:${lib.artifact} resolved
// under the literal placeholder names and its POM fetch failed.

func TestDepGroupArtifactPlaceholdersResolve(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:lib:1.0", pomDoc("com.example", "lib", "1.0", ""))
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<properties><lib.group>com.example</lib.group><lib.artifact>lib</lib.artifact></properties>`+
			`<dependencies><dependency><groupId>${lib.group}</groupId><artifactId>${lib.artifact}</artifactId><version>1.0</version></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	for _, a := range arts {
		if a.Coordinate == "com.example:lib:1.0" {
			return
		}
	}
	t.Fatalf("placeholder group/artifact dep did not resolve, got %+v", arts)
}

func TestDepTypeClassifierPlaceholdersMatchManagement(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:lib:2.0", pomDoc("com.example", "lib", "2.0", ""))
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<properties><lib.type>jar</lib.type><lib.classifier>sources</lib.classifier></properties>`+
			`<dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>2.0</version><type>jar</type><classifier>sources</classifier></dependency></dependencies></dependencyManagement>`+
			`<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><type>${lib.type}</type><classifier>${lib.classifier}</classifier></dependency></dependencies>`))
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
	t.Fatalf("placeholder type/classifier dep did not take its managed version, got %+v", arts)
}
