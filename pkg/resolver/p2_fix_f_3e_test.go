package resolver

// P2 fix-F repro tests (2026-11-21, T5 3e): effectiveManagement and
// buildDependencyManagement merged into a map and then ranged over
// it, so the order of the merged dependencyManagement list changed
// on every run — and with it the resolved dependency order. The
// merge must be ordered: first-seen position, last value wins
// across lists (child over parent), matching the old map semantics
// but deterministically. FP2-6 refines the within-list rule: Maven
// is first-wins inside one dependencyManagement section, so a later
// duplicate in the same list must NOT replace the earlier entry.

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

// FP2-6: within one dependencyManagement list the FIRST entry for
// a key wins — Maven is first-wins inside a single section, so a
// later duplicate must not replace it. Across lists the child still
// wins over the parent (nearest-definition-wins is unchanged).
func TestMergeManagementFirstWinsWithinList(t *testing.T) {
	pom := &Pom{DependencyManagement: []Dependency{
		{GroupID: "g", ArtifactID: "a", Version: "1.0"},
		{GroupID: "g", ArtifactID: "a", Version: "2.0"}, // duplicate: must NOT win
		{GroupID: "g", ArtifactID: "b", Version: "1.0"},
	}}
	if got := fixF3eOrder(effectiveManagement(pom, nil)); got != "g:a:1.0,g:b:1.0" {
		t.Fatalf("effectiveManagement within-list duplicate = %q, want %q (first entry wins)", got, "g:a:1.0,g:b:1.0")
	}
	// The child's first entry still beats the parent's entry.
	parent := Pom{DependencyManagement: []Dependency{
		{GroupID: "g", ArtifactID: "a", Version: "9.0"},
	}}
	if got := fixF3eOrder(effectiveManagement(pom, []Pom{parent})); got != "g:a:1.0,g:b:1.0" {
		t.Fatalf("effectiveManagement child-over-parent = %q, want %q", got, "g:a:1.0,g:b:1.0")
	}
	// Same rule through the interpolator's merge.
	pi := NewPomInterpolator()
	if got := fixF3eOrder(pi.buildDependencyManagement(pom, []Pom{parent})); got != "g:a:1.0,g:b:1.0" {
		t.Fatalf("buildDependencyManagement within-list duplicate = %q, want %q", got, "g:a:1.0,g:b:1.0")
	}
}

// FP2-6: a POM's own dependencyManagement entry beats any BOM
// import regardless of position — here the import comes FIRST in
// the file and the own entry second, and the own version (1.0)
// must still win over the imported one (2.0).
func TestBomImportDoesNotBeatOwnEntry(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:bom:1.0", pomDoc("com.example", "bom", "1.0",
		`<packaging>pom</packaging><dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>2.0</version></dependency></dependencies></dependencyManagement>`))
	writeFixPom(t, local, "com.example:lib:1.0", pomDoc("com.example", "lib", "1.0", ""))
	writeFixPom(t, local, "com.example:lib:2.0", pomDoc("com.example", "lib", "2.0", ""))
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<dependencyManagement><dependencies>`+
			`<dependency><groupId>com.example</groupId><artifactId>bom</artifactId><version>1.0</version><type>pom</type><scope>import</scope></dependency>`+
			`<dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version></dependency>`+
			`</dependencies></dependencyManagement>`+
			`<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId></dependency></dependencies>`))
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
	t.Fatalf("own entry must beat the BOM import, got %+v", arts)
}

// FP2-6: among BOM imports the FIRST wins — two imports managing
// the same key at different versions resolve to the first one's.
func TestFirstBomImportWins(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:bom1:1.0", pomDoc("com.example", "bom1", "1.0",
		`<packaging>pom</packaging><dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>2.0</version></dependency></dependencies></dependencyManagement>`))
	writeFixPom(t, local, "com.example:bom2:1.0", pomDoc("com.example", "bom2", "1.0",
		`<packaging>pom</packaging><dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>3.0</version></dependency></dependencies></dependencyManagement>`))
	writeFixPom(t, local, "com.example:lib:2.0", pomDoc("com.example", "lib", "2.0", ""))
	writeFixPom(t, local, "com.example:lib:3.0", pomDoc("com.example", "lib", "3.0", ""))
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<dependencyManagement><dependencies>`+
			`<dependency><groupId>com.example</groupId><artifactId>bom1</artifactId><version>1.0</version><type>pom</type><scope>import</scope></dependency>`+
			`<dependency><groupId>com.example</groupId><artifactId>bom2</artifactId><version>1.0</version><type>pom</type><scope>import</scope></dependency>`+
			`</dependencies></dependencyManagement>`+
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
	t.Fatalf("first BOM import must win, got %+v", arts)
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
