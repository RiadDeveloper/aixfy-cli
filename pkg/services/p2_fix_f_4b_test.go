package services

// P2 fix-F repro tests (2026-11-21, T5 4b): the Gradle branch of
// ExtensionDependencies dumped every box entry into the required
// maps keyed by full coordinate, so a stale loser version of an
// artifact (left in the box by a pre-Retain sync, a resolver switch
// or a hand edit) reached the build alongside the winner and the
// same classes were compiled twice. Like the Maven branch, the
// Gradle branch must collapse each map by conflict key, keeping the
// highest version (Gradle's own rule).

import (
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/utils"
)

func TestFixF_GradleBranchDropsStaleLoser(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	box, err := resolver.OpenCacheBox(fs.DotAIXFYDir(), utils.ExtensionDepsBoxName)
	if err != nil {
		t.Fatal(err)
	}
	put := func(coord string, scope resolver.Scope) {
		t.Helper()
		if err := box.Put(coord, resolver.Artifact{Coordinate: coord, Scope: scope, ArtifactFile: "/nonexistent/" + coord + ".jar"}); err != nil {
			t.Fatal(err)
		}
	}
	// Stale loser + winner of the same artifact, plus an unrelated
	// artifact that must survive untouched.
	put("com.example:lib:1.0", resolver.ScopeCompile)
	put("com.example:lib:2.0", resolver.ScopeCompile)
	put("com.example:other:1.0", resolver.ScopeCompile)
	// Same for the provided scope.
	put("com.example:prov:1.0", resolver.ScopeProvided)
	put("com.example:prov:2.0", resolver.ScopeProvided)

	ls := &LibService{fs: fs, lgr: NewLogger(), ExtensionDepsBox: box}
	cfg := &config.Config{Resolver: "gradle"}
	got, err := ls.ExtensionDependencies(cfg, false, true, false)
	if err != nil {
		t.Fatalf("ExtensionDependencies: %v", err)
	}
	seen := make(map[string]bool)
	for _, art := range got {
		if seen[art.Coordinate] {
			t.Fatalf("duplicate coordinate in result: %s (full list: %v)", art.Coordinate, got)
		}
		seen[art.Coordinate] = true
	}
	if seen["com.example:lib:1.0"] {
		t.Fatalf("stale loser com.example:lib:1.0 must not reach the build, got: %v", got)
	}
	if !seen["com.example:lib:2.0"] {
		t.Fatalf("winner com.example:lib:2.0 missing, got: %v", got)
	}
	if !seen["com.example:other:1.0"] {
		t.Fatalf("unrelated com.example:other:1.0 missing, got: %v", got)
	}
	if seen["com.example:prov:1.0"] {
		t.Fatalf("stale loser com.example:prov:1.0 must not reach the build, got: %v", got)
	}
	if !seen["com.example:prov:2.0"] {
		t.Fatalf("winner com.example:prov:2.0 missing, got: %v", got)
	}
}
