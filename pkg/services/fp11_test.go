package services

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
)

// FP1-1 (2026-11-28): a provided winner reachable from a compile
// root must come back compile-scoped from ExtensionDependencies —
// the merge loop only ships compile/runtime scope, so a provided
// winner was silently dropped from the .aix and the app crashed at
// runtime with NoClassDefFoundError.
//
// Shape (Maven branch): compile root a:1.0 -> lib:1.0, direct
// provided root lib:2.0. The box holds both versions; the winner
// (2.0) is stored provided. The compile root's edge rewrites to
// the winner, so the winner is compile-reachable and must ship.
// The provided-only control (okio, via provided root p:1.0) must
// stay provided.
func TestExtensionDependenciesFP11MavenBranch(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.example:a:1.0":    {Coordinate: "com.example:a:1.0", Scope: resolver.ScopeCompile, Dependencies: []string{"com.example:lib:1.0"}, Packaging: "jar"},
		"com.example:lib:1.0":  {Coordinate: "com.example:lib:1.0", Scope: resolver.ScopeCompile, Packaging: "jar"},
		"com.example:lib:2.0":  {Coordinate: "com.example:lib:2.0", Scope: resolver.ScopeProvided, Packaging: "jar"},
		"com.example:p:1.0":    {Coordinate: "com.example:p:1.0", Scope: resolver.ScopeProvided, Dependencies: []string{"com.example:okio:1.0"}, Packaging: "jar"},
		"com.example:okio:1.0": {Coordinate: "com.example:okio:1.0", Scope: resolver.ScopeProvided, Packaging: "jar"},
	})
	cfg := &config.Config{
		Dependencies:         []string{"com.example:a:1.0"},
		ProvidedDependencies: []string{"com.example:lib:2.0", "com.example:p:1.0"},
	}
	deps, err := ls.ExtensionDependencies(cfg, false, true, false)
	if err != nil {
		t.Fatalf("ExtensionDependencies: %v", err)
	}
	var libCompile, okioCompile bool
	var okioProvided bool
	for _, art := range deps {
		switch art.Coordinate {
		case "com.example:lib:2.0":
			if art.Scope == resolver.ScopeCompile {
				libCompile = true
			}
		case "com.example:okio:1.0":
			if art.Scope == resolver.ScopeCompile {
				okioCompile = true
			}
			if art.Scope == resolver.ScopeProvided {
				okioProvided = true
			}
		}
	}
	if !libCompile {
		t.Errorf("lib:2.0 has no compile-scope entry in %v, want it shipped (compile-reachable)", deps)
	}
	if okioCompile {
		t.Errorf("okio:1.0 must never be compile-scope in %v (provided-only)", deps)
	}
	if !okioProvided {
		t.Errorf("okio:1.0 has no provided-scope entry in %v, want it kept provided", deps)
	}
}

// FP1-1, Gradle branch: the same shape in a stale box synced
// before the collapse fix — the box holds the provided winner
// (lib:2.0) plus the compile loser (lib:1.0), and the compile
// root's stored edge still names the loser version. The promotion
// must resolve the edge to the winning version and ship it.
func TestExtensionDependenciesFP11GradleBranch(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.example:a:1.0":    {Coordinate: "com.example:a:1.0", Scope: resolver.ScopeCompile, Dependencies: []string{"com.example:lib:1.0"}, Packaging: "jar"},
		"com.example:lib:1.0":  {Coordinate: "com.example:lib:1.0", Scope: resolver.ScopeCompile, Packaging: "jar"},
		"com.example:lib:2.0":  {Coordinate: "com.example:lib:2.0", Scope: resolver.ScopeProvided, Packaging: "jar"},
		"com.example:p:1.0":    {Coordinate: "com.example:p:1.0", Scope: resolver.ScopeProvided, Dependencies: []string{"com.example:okio:1.0"}, Packaging: "jar"},
		"com.example:okio:1.0": {Coordinate: "com.example:okio:1.0", Scope: resolver.ScopeProvided, Packaging: "jar"},
	})
	cfg := &config.Config{
		Resolver:             "gradle",
		Dependencies:         []string{"com.example:a:1.0"},
		ProvidedDependencies: []string{"com.example:lib:2.0", "com.example:p:1.0"},
	}
	deps, err := ls.ExtensionDependencies(cfg, false, true, false)
	if err != nil {
		t.Fatalf("ExtensionDependencies: %v", err)
	}
	var libCompile, libOld, okioCompile bool
	var okioProvided bool
	for _, art := range deps {
		switch art.Coordinate {
		case "com.example:lib:2.0":
			if art.Scope == resolver.ScopeCompile {
				libCompile = true
			}
		case "com.example:lib:1.0":
			libOld = true
		case "com.example:okio:1.0":
			if art.Scope == resolver.ScopeCompile {
				okioCompile = true
			}
			if art.Scope == resolver.ScopeProvided {
				okioProvided = true
			}
		}
	}
	if !libCompile {
		t.Errorf("lib:2.0 has no compile-scope entry in %v, want the stale-box winner shipped", deps)
	}
	if libOld {
		t.Errorf("lib:1.0 must not survive in %v (the loser collapses away)", deps)
	}
	if okioCompile {
		t.Errorf("okio:1.0 must never be compile-scope in %v (provided-only)", deps)
	}
	if !okioProvided {
		t.Errorf("okio:1.0 has no provided-scope entry in %v, want it kept provided", deps)
	}
}

// FP1-1, collectRequiredDeps directly: a provided child of a
// compile parent is promoted to compile; a runtime child keeps
// its own scope (it already ships, and must stay off the javac
// classpath); a provided-only child stays provided.
func TestCollectRequiredDepsFP11(t *testing.T) {
	ls := &LibService{}
	all := []resolver.Artifact{
		{Coordinate: "com.example:a:1.0", Scope: resolver.ScopeCompile, Dependencies: []string{"com.example:lib:2.0", "com.example:rt:1.0"}},
		{Coordinate: "com.example:lib:2.0", Scope: resolver.ScopeProvided, Dependencies: []string{"com.example:deep:1.0"}},
		{Coordinate: "com.example:rt:1.0", Scope: resolver.ScopeRuntime},
		{Coordinate: "com.example:deep:1.0", Scope: resolver.ScopeProvided},
		{Coordinate: "com.example:p:1.0", Scope: resolver.ScopeProvided, Dependencies: []string{"com.example:okio:1.0"}},
		{Coordinate: "com.example:okio:1.0", Scope: resolver.ScopeProvided},
	}
	collected := make(map[string]resolver.Artifact)
	ls.collectRequiredDeps(all, []resolver.Artifact{{Coordinate: "com.example:a:1.0", Scope: resolver.ScopeCompile, Dependencies: []string{"com.example:lib:2.0", "com.example:rt:1.0"}}}, collected)
	if a := collected["com.example:lib:2.0"]; a.Scope != resolver.ScopeCompile {
		t.Errorf("lib:2.0 scope = %q, want compile (child of compile root)", a.Scope)
	}
	if a := collected["com.example:rt:1.0"]; a.Scope != resolver.ScopeRuntime {
		t.Errorf("rt:1.0 scope = %q, want runtime (untouched)", a.Scope)
	}
	if a := collected["com.example:deep:1.0"]; a.Scope != resolver.ScopeCompile {
		t.Errorf("deep:1.0 scope = %q, want compile (transitive of a compile-reachable lib)", a.Scope)
	}
	provided := make(map[string]resolver.Artifact)
	ls.collectRequiredDeps(all, []resolver.Artifact{{Coordinate: "com.example:p:1.0", Scope: resolver.ScopeProvided, Dependencies: []string{"com.example:okio:1.0"}}}, provided)
	if a := provided["com.example:okio:1.0"]; a.Scope != resolver.ScopeProvided {
		t.Errorf("okio:1.0 scope = %q, want provided (provided-only)", a.Scope)
	}
}

// FP1-1, merge filter: MitProvidedDependencies must contain what
// MIT's runtime actually ships (the AI2 box) and must NOT contain
// the project's own provided_dependencies entries — feeding those
// into the filter_mit_classes filter stripped the classes of a
// library the merge had just decided to ship. ProvidedDependencies
// itself is unchanged: the compile classpath still sees the
// project-provided lib.
func TestMitProvidedDependenciesFP11(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "lib", "appinventor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "deps"), 0755); err != nil {
		t.Fatal(err)
	}
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	extBox, err := resolver.OpenCacheBox(t.TempDir(), "ext")
	if err != nil {
		t.Fatal(err)
	}
	if err := extBox.PutAll(map[string]resolver.Artifact{
		"com.example:lib:2.0": {Coordinate: "com.example:lib:2.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/lib-2.0.jar", Packaging: "jar"},
	}); err != nil {
		t.Fatal(err)
	}
	ai2Box, err := resolver.OpenCacheBox(t.TempDir(), "ai2")
	if err != nil {
		t.Fatal(err)
	}
	if err := ai2Box.PutAll(map[string]resolver.Artifact{
		"com.google.appinventor:runtime:1.0": {Coordinate: "com.google.appinventor:runtime:1.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/runtime.jar", Packaging: "jar"},
	}); err != nil {
		t.Fatal(err)
	}
	ls := &LibService{fs: fs, lgr: NewLogger(), ExtensionDepsBox: extBox, Ai2ProvidedDepsBox: ai2Box}
	cfg := &config.Config{ProvidedDependencies: []string{"com.example:lib:2.0"}}

	mit, err := ls.MitProvidedDependencies(cfg)
	if err != nil {
		t.Fatalf("MitProvidedDependencies: %v", err)
	}
	for _, art := range mit {
		if art.Coordinate == "com.example:lib:2.0" {
			t.Errorf("MitProvidedDependencies contains project-provided lib:2.0 — its classes would be filtered out of the merge")
		}
	}
	foundAI2 := false
	for _, art := range mit {
		if art.Coordinate == "com.google.appinventor:runtime:1.0" {
			foundAI2 = true
		}
	}
	if !foundAI2 {
		t.Errorf("MitProvidedDependencies = %v, want the AI2 runtime jar in it", mit)
	}

	full, err := ls.ProvidedDependencies(cfg)
	if err != nil {
		t.Fatalf("ProvidedDependencies: %v", err)
	}
	foundLib := false
	for _, art := range full {
		if art.Coordinate == "com.example:lib:2.0" {
			foundLib = true
		}
	}
	if !foundLib {
		t.Errorf("ProvidedDependencies = %v, want project-provided lib:2.0 still in it (compile classpath unchanged)", full)
	}
}
