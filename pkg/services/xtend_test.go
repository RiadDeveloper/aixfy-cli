package services

import (
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/utils"
)

// TestExtensionDependenciesXtendRuntimeLibs: with `xtend: true` the
// two runtime libraries are compile roots exactly as if the author
// had listed them under `dependencies:` — they must reach the
// build (compile classpath + merge) even though aixfy.yml never
// names them. With the flag off they must not: the box may still
// hold them from an earlier sync, but nothing may ship them.
//
// Regression test for the first live XtendTest build, where the
// sync resolved the libs but ExtensionDependencies dropped them:
// the Maven branch recomputes reachability from the config roots,
// and the injected sync-time coords were not among them, so the
// batch compiler ran without xbase.lib on its project classpath
// ("Couldn't find the mandatory library 'org.eclipse.xtext.xbase.lib'").
func TestExtensionDependenciesXtendRuntimeLibs(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	box, err := resolver.OpenCacheBox(fs.DotAIXFYDir(), utils.ExtensionDepsBoxName)
	if err != nil {
		t.Fatal(err)
	}
	put := func(coord string, scope resolver.Scope, deps []string) {
		t.Helper()
		if err := box.Put(coord, resolver.Artifact{Coordinate: coord, Scope: scope, ArtifactFile: "/nonexistent/" + coord + ".jar", Dependencies: deps}); err != nil {
			t.Fatal(err)
		}
	}
	put(XtendLibCoord, resolver.ScopeCompile, []string{XbaseLibCoord})
	put(XbaseLibCoord, resolver.ScopeCompile, nil)

	ls := &LibService{fs: fs, lgr: NewLogger(), ExtensionDepsBox: box}

	// Flag on: both libs reach the build, compile scope.
	cfg := &config.Config{Resolver: "maven", Xtend: true}
	got, err := ls.ExtensionDependencies(cfg, false, true, false)
	if err != nil {
		t.Fatalf("ExtensionDependencies: %v", err)
	}
	seen := make(map[string]resolver.Scope)
	for _, art := range got {
		seen[art.Coordinate] = art.Scope
	}
	for _, coord := range XtendRuntimeLibCoords() {
		scope, ok := seen[coord]
		if !ok {
			t.Fatalf("xtend runtime lib %s missing from ExtensionDependencies, got: %v", coord, got)
		}
		if scope != resolver.ScopeCompile {
			t.Fatalf("xtend runtime lib %s has scope %q, want compile", coord, scope)
		}
	}

	// Flag off: neither lib reaches the build.
	cfg = &config.Config{Resolver: "maven", Xtend: false}
	got, err = ls.ExtensionDependencies(cfg, false, true, false)
	if err != nil {
		t.Fatalf("ExtensionDependencies: %v", err)
	}
	for _, art := range got {
		for _, coord := range XtendRuntimeLibCoords() {
			if art.Coordinate == coord {
				t.Fatalf("xtend runtime lib %s reached the build with xtend off, got: %v", coord, got)
			}
		}
	}
}
