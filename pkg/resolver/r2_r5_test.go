package resolver

import (
	"testing"
)

// R2-R5: the synthetic atomicfu edge was always compile-scoped,
// even when kotlinx-coroutines-core-jvm itself was provided-only —
// so the atomicfu classes shipped into the .aix while the
// coroutines classes they belong to did not. The edge must inherit
// the scope of the coroutines root.

func scopesOf(arts []Artifact) map[string]Scope {
	out := make(map[string]Scope)
	for _, a := range arts {
		out[a.Coordinate] = a.Scope
	}
	return out
}

// TestCoroutinesAtomicfuInheritsProvidedScope: a provided-only
// coroutines root gains a provided-scoped atomicfu edge — nothing
// compile-scoped, nothing that would ship.
func TestCoroutinesAtomicfuInheritsProvidedScope(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeCoroutines173Fixture(t, local)
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.7.3", ScopeProvided, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	got := scopesOf(arts)
	for _, coord := range []string{
		"org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.7.3",
		"org.jetbrains.kotlinx:atomicfu:0.21.0",
		"org.jetbrains.kotlinx:atomicfu-jvm:0.21.0",
	} {
		scope, ok := got[coord]
		if !ok {
			t.Fatalf("expected %s in closure, got %v", coord, got)
		}
		if scope != ScopeProvided {
			t.Fatalf("%s has scope %q, want %q (the synthetic atomicfu edge must inherit the provided scope of its coroutines root, not ship as compile)", coord, scope, ScopeProvided)
		}
	}
}

// TestCoroutinesAtomicfuStaysCompileScoped: the control — a
// compile root still gains a compile-scoped atomicfu edge.
func TestCoroutinesAtomicfuStaysCompileScoped(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeCoroutines173Fixture(t, local)
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.7.3", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	got := scopesOf(arts)
	for _, coord := range []string{
		"org.jetbrains.kotlinx:atomicfu:0.21.0",
		"org.jetbrains.kotlinx:atomicfu-jvm:0.21.0",
	} {
		if scope, ok := got[coord]; !ok {
			t.Fatalf("expected %s in closure, got %v", coord, got)
		} else if scope != ScopeCompile {
			t.Fatalf("%s has scope %q, want %q", coord, scope, ScopeCompile)
		}
	}
}
