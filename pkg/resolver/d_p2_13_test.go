package resolver

import (
	"testing"
)

// D-P2-13: a version with a non-trailing "+" (e.g. 1.0+build, a
// valid Maven version — build metadata) caused the dependency to
// be dropped entirely instead of resolving literally.

func TestNonTrailingPlusVersionResolves(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:lib:1.0+build", pomDoc("com.example", "lib", "1.0+build", ""))
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0+build</version></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	for _, a := range arts {
		if a.Coordinate == "com.example:lib:1.0+build" {
			return
		}
	}
	t.Fatalf("lib 1.0+build was dropped from the closure, got %+v", arts)
}

// A trailing "+" is still a Gradle dynamic version: it must keep
// resolving through the range path, not turn literal.
func TestTrailingPlusVersionStillDynamic(t *testing.T) {
	ar := &ArtifactResolver{
		repos: []Repository{
			&fakeRepo{versions: map[string][]string{
				"com.example:lib": {"1.2", "1.1"},
			}},
		},
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	got, err := ar.resolveCoordVersion("com.example:lib:1.+", nil, nil)
	if err != nil {
		t.Fatalf("resolveCoordVersion(1.+) failed: %v", err)
	}
	if got != "1.2" {
		t.Fatalf("expected newest 1.x (1.2), got %q", got)
	}
}
