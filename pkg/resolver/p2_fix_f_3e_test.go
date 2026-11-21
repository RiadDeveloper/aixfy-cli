package resolver

// P2 fix-F repro tests (2026-11-21, T5 3e): effectiveManagement and
// buildDependencyManagement merged into a map and then ranged over
// it, so the order of the merged dependencyManagement list changed
// on every run — and with it the resolved dependency order. The
// merge must be ordered: first-seen position, last value wins
// (child over parent, later entry over earlier), matching the old
// map semantics but deterministically.

import (
	"fmt"
	"strings"
	"testing"
)

func fixF3eOrder(deps []Dependency) string {
	parts := make([]string, len(deps))
	for i, d := range deps {
		parts[i] = fmt.Sprintf("%s:%s:%s", d.GroupID, d.ArtifactID, d.Version)
	}
	return strings.Join(parts, ",")
}

func TestFixF_EffectiveManagementOrderDeterministic(t *testing.T) {
	distant := Pom{DependencyManagement: []Dependency{
		{GroupID: "g", ArtifactID: "a", Version: "1.0"},
		{GroupID: "g", ArtifactID: "b", Version: "1.0"},
	}}
	near := Pom{DependencyManagement: []Dependency{
		{GroupID: "g", ArtifactID: "c", Version: "1.0"},
		{GroupID: "g", ArtifactID: "a", Version: "2.0"}, // overrides a
	}}
	pom := &Pom{DependencyManagement: []Dependency{
		{GroupID: "g", ArtifactID: "d", Version: "1.0"},
		{GroupID: "g", ArtifactID: "b", Version: "2.0"}, // overrides b
	}}
	want := "g:a:2.0,g:b:2.0,g:c:1.0,g:d:1.0"
	seen := make(map[string]bool)
	for i := 0; i < 50; i++ {
		got := fixF3eOrder(effectiveManagement(pom, []Pom{near, distant}))
		seen[got] = true
		if got != want {
			t.Fatalf("run %d: effectiveManagement = %q, want %q (first-seen position, last value wins)", i, got, want)
		}
	}
	if len(seen) != 1 {
		t.Fatalf("effectiveManagement order must be deterministic, saw %d orders: %v", len(seen), seen)
	}
}

func TestFixF_BuildDependencyManagementOrderDeterministic(t *testing.T) {
	pi := NewPomInterpolator()
	distant := Pom{DependencyManagement: []Dependency{
		{GroupID: "g", ArtifactID: "a", Version: "1.0"},
		{GroupID: "g", ArtifactID: "b", Version: "1.0"},
	}}
	near := Pom{DependencyManagement: []Dependency{
		{GroupID: "g", ArtifactID: "c", Version: "1.0"},
		{GroupID: "g", ArtifactID: "a", Version: "2.0"},
	}}
	pom := &Pom{DependencyManagement: []Dependency{
		{GroupID: "g", ArtifactID: "d", Version: "1.0"},
		{GroupID: "g", ArtifactID: "b", Version: "2.0"},
	}}
	want := "g:a:2.0,g:b:2.0,g:c:1.0,g:d:1.0"
	seen := make(map[string]bool)
	for i := 0; i < 50; i++ {
		got := fixF3eOrder(pi.buildDependencyManagement(pom, []Pom{near, distant}))
		seen[got] = true
		if got != want {
			t.Fatalf("run %d: buildDependencyManagement = %q, want %q", i, got, want)
		}
	}
	if len(seen) != 1 {
		t.Fatalf("buildDependencyManagement order must be deterministic, saw %d orders: %v", len(seen), seen)
	}
}
