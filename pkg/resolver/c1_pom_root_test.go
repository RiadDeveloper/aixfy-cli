package resolver

import (
	"testing"
)

// C1 (audit 2026-11-23, resolver+build): a pom-packaged direct
// dependency (Kotlin-multiplatform aggregator shape:
// kotlinx-coroutines-core:1.8.0 is <packaging>pom</packaging> and
// its only compile dependency is kotlinx-coroutines-core-jvm:1.8.0,
// which holds all the classes) used to resolve to just its
// transitives, so nothing in the flat list carried the edge
// root -> -jvm and DeduplicateVersions dropped the -jvm artifact
// at sync, at read-back, and the project re-synced on every
// build. resolveArtifact now synthesizes a marker artifact for
// the pom root (Packaging "pom", Dependencies = its transitives)
// so the edge exists in the graph.

func pomPackagedDoc(g, a, v, inner string) string {
	return `<project><modelVersion>4.0.0</modelVersion><groupId>` + g + `</groupId><artifactId>` + a + `</artifactId><version>` + v + `</version><packaging>pom</packaging>` + inner + `</project>`
}

func TestPomRootResolvesToMarkerWithJvmEdge(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.0",
		pomPackagedDoc("org.jetbrains.kotlinx", "kotlinx-coroutines-core", "1.8.0",
			`<dependencies><dependency><groupId>org.jetbrains.kotlinx</groupId><artifactId>kotlinx-coroutines-core-jvm</artifactId><version>1.8.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.8.0",
		pomDoc("org.jetbrains.kotlinx", "kotlinx-coroutines-core-jvm", "1.8.0",
			`<dependencies><dependency><groupId>org.jetbrains</groupId><artifactId>annotations</artifactId><version>23.0.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "org.jetbrains:annotations:23.0.0",
		pomDoc("org.jetbrains", "annotations", "23.0.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	if len(arts) != 3 {
		t.Fatalf("expected marker + -jvm + annotations, got %+v", arts)
	}
	marker := arts[0]
	if marker.Coordinate != "org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.0" {
		t.Fatalf("marker must carry the root coordinate, got %q", marker.Coordinate)
	}
	if marker.Packaging != "pom" {
		t.Fatalf("marker packaging must be pom, got %q", marker.Packaging)
	}
	if len(marker.Dependencies) != 1 || marker.Dependencies[0] != "org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.8.0" {
		t.Fatalf("marker must edge to the -jvm artifact, got %v", marker.Dependencies)
	}
	if arts[1].Coordinate != "org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.8.0" {
		t.Fatalf("expected -jvm second, got %q", arts[1].Coordinate)
	}
	if arts[2].Coordinate != "org.jetbrains:annotations:23.0.0" {
		t.Fatalf("expected annotations third, got %q", arts[2].Coordinate)
	}
	// The marker carries no classes: ClassesJar must refuse it, so
	// the compile classpath and the merge loop skip it naturally.
	if _, err := marker.ClassesJar(); err == nil {
		t.Fatalf("pom marker must not resolve to a classes jar")
	}
}

func TestPomRootTransitiveKeepsAllDeps(t *testing.T) {
	// A pom-packaged TRANSITIVE with two dependencies: before the
	// marker the parent's edge pointed only at the first
	// transitive (subRes[0]), so the second was dropped by the
	// dedup closure. With the marker the parent edges to the
	// marker and the marker edges to both.
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:b:1.0",
		pomPackagedDoc("com.example", "b", "1.0",
			`<dependencies><dependency><groupId>com.example</groupId><artifactId>x</artifactId><version>1.0</version></dependency><dependency><groupId>com.example</groupId><artifactId>y</artifactId><version>1.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "com.example:x:1.0", pomDoc("com.example", "x", "1.0", ""))
	writeFixPom(t, local, "com.example:y:1.0", pomDoc("com.example", "y", "1.0", ""))
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<dependencies><dependency><groupId>com.example</groupId><artifactId>b</artifactId><version>1.0</version></dependency></dependencies>`))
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
	for _, want := range []string{"com.example:app:1.0", "com.example:b:1.0", "com.example:x:1.0", "com.example:y:1.0"} {
		if !coords[want] {
			t.Fatalf("expected %s kept, got %v", want, coords)
		}
	}
}
