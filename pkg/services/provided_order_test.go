package services

import (
	"testing"

	"aixfy/pkg/resolver"
)

// The cached half of the provided set comes out of a CacheBox,
// whose Keys iterate a Go map — the order flipped between builds
// (kotlin-stdlib vs annotations first), flipping the R8/D8
// library-jar order and their cache keys with it. ai2ProvidedParts
// must return the cached artifacts in coordinate order every time.
func TestProvidedDependenciesCachedOrderStable(t *testing.T) {
	ls := testOverrideLib(t, nil)
	box, err := resolver.OpenCacheBox(t.TempDir(), "ai2")
	if err != nil {
		t.Fatal(err)
	}
	arts := map[string]resolver.Artifact{
		"org.jetbrains.kotlin:kotlin-stdlib:2.4.21": {Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:2.4.21", Scope: resolver.ScopeProvided, Packaging: "jar"},
		"org.jetbrains:annotations:13.0":            {Coordinate: "org.jetbrains:annotations:13.0", Scope: resolver.ScopeProvided, Packaging: "jar"},
		"com.example:aaa:1.0":                       {Coordinate: "com.example:aaa:1.0", Scope: resolver.ScopeProvided, Packaging: "jar"},
		"com.example:zzz:1.0":                       {Coordinate: "com.example:zzz:1.0", Scope: resolver.ScopeProvided, Packaging: "jar"},
	}
	if err := box.PutAll(arts); err != nil {
		t.Fatal(err)
	}
	ls.Ai2ProvidedDepsBox = box

	want := []string{
		"com.example:aaa:1.0",
		"com.example:zzz:1.0",
		"org.jetbrains.kotlin:kotlin-stdlib:2.4.21",
		"org.jetbrains:annotations:13.0",
	}
	// Map iteration order is randomised per Keys call, so repeat:
	// one lucky ordering must not pass this test.
	for run := 0; run < 25; run++ {
		deps, err := ls.ProvidedDependencies(nil)
		if err != nil {
			t.Fatalf("run %d: ProvidedDependencies: %v", run, err)
		}
		if len(deps) < len(want) {
			t.Fatalf("run %d: got %d deps, want at least %d: %v", run, len(deps), len(want), deps)
		}
		for i, coord := range want {
			if deps[i].Coordinate != coord {
				t.Fatalf("run %d: deps[%d] = %q, want %q (full order %v)", run, i, deps[i].Coordinate, coord, deps)
			}
		}
	}
}
