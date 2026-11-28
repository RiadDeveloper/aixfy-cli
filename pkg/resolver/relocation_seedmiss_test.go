package resolver

import (
	"testing"
)

// Relocation seed-miss (audit 2026-11-23 follow-up, same shape as C1):
// a direct dependency whose POM relocates it
// (<distributionManagement><relocation>) resolves under its NEW
// coordinates — resolvePomChain re-resolves at the new coordinates,
// so the returned Artifact carries the relocated conflict key and
// nothing carries the edge root -> relocated. DeduplicateVersions
// seeds its BFS only from roots that have a winner under their own
// conflict key, so the relocated root (and its whole closure) is
// dropped at sync, dropped again at read-back, and the project
// re-syncs on every build — exactly the C1 pom-root shape, with
// relocation instead of <packaging>pom</packaging>.
//
// The fix (same as C1): resolveArtifact synthesizes a marker
// artifact under the requested (old) coordinate (Packaging "pom",
// Dependencies = [relocated coordinate]) whenever the effective
// coordinates differ from the requested ones, so the edge exists
// in the graph and the seed finds it.

func TestRelocatedRootIsNotDroppedByDedup(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0",
		`<distributionManagement><relocation><groupId>com.example</groupId><artifactId>lib2</artifactId><version>1.5.0</version><message>moved</message></relocation></distributionManagement>`))
	writeFixPom(t, local, "com.example:lib2:1.5.0", pomDoc("com.example", "lib2", "1.5.0",
		`<dependencies><dependency><groupId>com.example</groupId><artifactId>util</artifactId><version>1.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "com.example:util:1.0", pomDoc("com.example", "util", "1.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:lib:1.5.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	kept := DeduplicateVersions(arts, []string{"com.example:lib:1.5.0"}, []string{"com.example:lib:1.5.0"})
	coords := make(map[string]bool, len(kept))
	for _, a := range kept {
		coords[a.Coordinate] = true
	}
	for _, want := range []string{"com.example:lib:1.5.0", "com.example:lib2:1.5.0", "com.example:util:1.0"} {
		if !coords[want] {
			t.Fatalf("expected %s kept after dedup, got %v (resolved: %+v)", want, coords, arts)
		}
	}
}

func TestRelocatedRootResolvesToMarkerWithRelocatedEdge(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0",
		`<distributionManagement><relocation><groupId>com.example</groupId><artifactId>lib2</artifactId><version>1.5.0</version><message>moved</message></relocation></distributionManagement>`))
	writeFixPom(t, local, "com.example:lib2:1.5.0", pomDoc("com.example", "lib2", "1.5.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:lib:1.5.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	if len(arts) != 2 {
		t.Fatalf("expected marker + relocated artifact, got %+v", arts)
	}
	marker := arts[0]
	if marker.Coordinate != "com.example:lib:1.5.0" {
		t.Fatalf("marker must carry the requested (old) coordinate, got %q", marker.Coordinate)
	}
	if marker.Packaging != "pom" {
		t.Fatalf("marker packaging must be pom, got %q", marker.Packaging)
	}
	if len(marker.Dependencies) != 1 || marker.Dependencies[0] != "com.example:lib2:1.5.0" {
		t.Fatalf("marker must edge to the relocated artifact, got %v", marker.Dependencies)
	}
	if arts[1].Coordinate != "com.example:lib2:1.5.0" {
		t.Fatalf("expected relocated artifact second, got %q", arts[1].Coordinate)
	}
	// The marker carries no classes: ClassesJar must refuse it, so
	// the compile classpath and the merge loop skip it naturally.
	if _, err := marker.ClassesJar(); err == nil {
		t.Fatalf("relocation marker must not resolve to a classes jar")
	}
}

func TestRelocatedTransitiveKeepsEdge(t *testing.T) {
	// A relocated TRANSITIVE: the parent's edge must still reach
	// the relocated artifact (via the marker) and dedup must keep
	// the whole closure.
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.5.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0",
		`<distributionManagement><relocation><groupId>com.example</groupId><artifactId>lib2</artifactId><version>1.5.0</version><message>moved</message></relocation></distributionManagement>`))
	writeFixPom(t, local, "com.example:lib2:1.5.0", pomDoc("com.example", "lib2", "1.5.0",
		`<dependencies><dependency><groupId>com.example</groupId><artifactId>util</artifactId><version>1.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "com.example:util:1.0", pomDoc("com.example", "util", "1.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	kept := DeduplicateVersions(arts, []string{"com.example:app:1.0"}, []string{"com.example:app:1.0"})
	coords := make(map[string]bool, len(kept))
	for _, a := range kept {
		coords[a.Coordinate] = true
	}
	for _, want := range []string{"com.example:app:1.0", "com.example:lib:1.5.0", "com.example:lib2:1.5.0", "com.example:util:1.0"} {
		if !coords[want] {
			t.Fatalf("expected %s kept after dedup, got %v (resolved: %+v)", want, coords, arts)
		}
	}
}

func TestRelocatedPomPackagedRootStacksBothMarkers(t *testing.T) {
	// Intersection: the relocation target is itself pom-packaged.
	// Both markers must stack — relocation marker (old coords) ->
	// pom marker (relocated coords) -> transitives — and dedup
	// must keep the whole closure.
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0",
		`<distributionManagement><relocation><groupId>com.example</groupId><artifactId>lib2</artifactId><version>1.5.0</version><message>moved</message></relocation></distributionManagement>`))
	writeFixPom(t, local, "com.example:lib2:1.5.0",
		pomPackagedDoc("com.example", "lib2", "1.5.0",
			`<dependencies><dependency><groupId>com.example</groupId><artifactId>x</artifactId><version>1.0</version></dependency><dependency><groupId>com.example</groupId><artifactId>y</artifactId><version>1.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "com.example:x:1.0", pomDoc("com.example", "x", "1.0", ""))
	writeFixPom(t, local, "com.example:y:1.0", pomDoc("com.example", "y", "1.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:lib:1.5.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	if len(arts) != 4 {
		t.Fatalf("expected relocation marker + pom marker + x + y, got %+v", arts)
	}
	if arts[0].Coordinate != "com.example:lib:1.5.0" || arts[0].Packaging != "pom" ||
		len(arts[0].Dependencies) != 1 || arts[0].Dependencies[0] != "com.example:lib2:1.5.0" {
		t.Fatalf("relocation marker wrong: %+v", arts[0])
	}
	if arts[1].Coordinate != "com.example:lib2:1.5.0" || arts[1].Packaging != "pom" ||
		len(arts[1].Dependencies) != 2 {
		t.Fatalf("pom marker wrong: %+v", arts[1])
	}
	kept := DeduplicateVersions(arts, []string{"com.example:lib:1.5.0"}, []string{"com.example:lib:1.5.0"})
	coords := make(map[string]bool, len(kept))
	for _, a := range kept {
		coords[a.Coordinate] = true
	}
	for _, want := range []string{"com.example:lib:1.5.0", "com.example:lib2:1.5.0", "com.example:x:1.0", "com.example:y:1.0"} {
		if !coords[want] {
			t.Fatalf("expected %s kept after dedup, got %v", want, coords)
		}
	}
}
