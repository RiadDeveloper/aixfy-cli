package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Gradle `deps tree` was flat: the Gradle sync stored only the flat
// resolvedArtifacts list, so every artifact landed in the box with no
// Dependencies edges and the tree printed every module as a root.
// The sync now also writes the graph (printDependencyGraph task) and
// attaches the edges (attachGradleDepGraph), so a Gradle-synced box
// feeds the tree like a Maven-synced one does.

func TestParseGradleDepGraph(t *testing.T) {
	dir := t.TempDir()
	graph := "com.example:root:1.0>com.example:child-b:2.0\n" +
		"com.example:root:1.0>com.example:child-a:1.0\n" +
		"com.example:root:1.0>com.example:child-b:2.0\n" + // duplicate edge
		"com.example:child-a:1.0>com.example:grand:3.0\n" +
		"\n" + // blank line
		"not-an-edge\n" + // malformed line, skipped
		"com.example:root:1.0>\n" // empty child, skipped
	if err := os.WriteFile(filepath.Join(dir, "dependencies-graph.txt"), []byte(graph), 0644); err != nil {
		t.Fatal(err)
	}
	edges, err := parseGradleDepGraph(filepath.Join(dir, "dependencies-graph.txt"))
	if err != nil {
		t.Fatalf("parseGradleDepGraph: %v", err)
	}
	root := edges["com.example:root:1.0"]
	if len(root) != 2 || root[0] != "com.example:child-a:1.0" || root[1] != "com.example:child-b:2.0" {
		t.Fatalf("root edges = %v, want [child-a child-b] sorted and deduped", root)
	}
	if got := edges["com.example:child-a:1.0"]; len(got) != 1 || got[0] != "com.example:grand:3.0" {
		t.Fatalf("child-a edges = %v, want [grand:3.0]", got)
	}
	if _, err := parseGradleDepGraph(filepath.Join(dir, "missing-graph.txt")); err == nil {
		t.Fatal("missing graph file must be an error, not a silent edgeless box")
	}
}

func TestAttachGradleDepGraph(t *testing.T) {
	dir := t.TempDir()
	graph := "com.example:root:1.0>com.example:child:1.0\n" +
		"com.example:root:1.0>com.example:pom-only:1.0\n" + // no file artifact: dangling
		"com.example:ghost:1.0>com.example:child:1.0\n" // parent not in the map
	if err := os.WriteFile(filepath.Join(dir, "dependencies-graph.txt"), []byte(graph), 0644); err != nil {
		t.Fatal(err)
	}
	arts := map[string]resolver.Artifact{
		"com.example:root:1.0":  {Coordinate: "com.example:root:1.0", Scope: resolver.ScopeCompile},
		"com.example:child:1.0": {Coordinate: "com.example:child:1.0", Scope: resolver.ScopeCompile},
	}
	if err := attachGradleDepGraph(filepath.Join(dir, "dependencies-graph.txt"), arts); err != nil {
		t.Fatalf("attachGradleDepGraph: %v", err)
	}
	deps := arts["com.example:root:1.0"].Dependencies
	if len(deps) != 1 || deps[0] != "com.example:child:1.0" {
		t.Fatalf("root Dependencies = %v, want only the child with a file artifact", deps)
	}
}

// The user-visible shape: with edges stored (as a fixed Gradle sync
// stores them) the tree nests the transitive under its parent;
// without edges the same artifacts print flat, with the one-line
// hint telling the author to re-sync.
func TestDepsTreeShowsGradleTransitives(t *testing.T) {
	seed := func(t *testing.T, withEdges bool) (string, int) {
		t.Helper()
		dir := t.TempDir()
		yml := "author: 'Test'\nversion: '1.0'\nmin_sdk: 7\n" +
			"dependencies:\n  - 'androidx.appcompat:appcompat:1.6.1'\n"
		if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte(yml), 0644); err != nil {
			t.Fatal(err)
		}
		fs, err := services.NewFileService(dir, services.NewLogger())
		if err != nil {
			t.Fatalf("NewFileService: %v", err)
		}
		lib, err := services.NewLibService(fs, services.NewLogger())
		if err != nil {
			t.Fatalf("NewLibService: %v", err)
		}
		appcompat := resolver.Artifact{Coordinate: "androidx.appcompat:appcompat:aar:1.6.1", Scope: resolver.ScopeCompile, Packaging: "aar"}
		core := resolver.Artifact{Coordinate: "androidx.core:core:1.9.0", Scope: resolver.ScopeCompile, Packaging: "jar"}
		annotation := resolver.Artifact{Coordinate: "androidx.annotation:annotation:1.5.0", Scope: resolver.ScopeCompile, Packaging: "jar"}
		if withEdges {
			appcompat.Dependencies = []string{"androidx.core:core:1.9.0", "androidx.annotation:annotation:1.5.0"}
			core.Dependencies = []string{"androidx.annotation:annotation:1.5.0"}
		}
		if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{
			appcompat.Coordinate: appcompat, core.Coordinate: core, annotation.Coordinate: annotation,
		}); err != nil {
			t.Fatalf("PutAll: %v", err)
		}
		dc := NewDepsCommand(fs, services.NewLogger(), lib)
		var code int
		out := captureStdout(t, func() { code = dc.RunTree() })
		return out, code
	}

	edged, code := seed(t, true)
	if code != 0 {
		t.Fatalf("RunTree() = %d, want 0 (output %q)", code, edged)
	}
	// The transitive must appear nested (indented under its parent),
	// not as a root line at column 0.
	lines := strings.Split(edged, "\n")
	nested := false
	for _, ln := range lines {
		if strings.Contains(ln, "androidx.core:core") && strings.HasPrefix(ln, " ") {
			nested = true
		}
	}
	if !nested {
		t.Errorf("deps tree did not nest the transitive under its parent:\n%s", edged)
	}
	if strings.Contains(edged, "no edges") {
		t.Errorf("edged box must not print the re-sync hint:\n%s", edged)
	}

	flat, code := seed(t, false)
	if code != 0 {
		t.Fatalf("RunTree() = %d, want 0 (output %q)", code, flat)
	}
	for _, ln := range strings.Split(flat, "\n") {
		if strings.Contains(ln, "androidx.core:core") && strings.HasPrefix(ln, " ") {
			t.Errorf("edgeless box must print the transitive flat, not nested:\n%s", flat)
		}
	}
	if !strings.Contains(flat, "aixfy sync") {
		t.Errorf("edgeless box must print the re-sync hint:\n%s", flat)
	}
}

// TestGradleResolverScriptAccessors pins the NEW-12 fix: the
// printDependencyGraph task's walk closure read dep.moduleVersion.id,
// but ResolvedDependency.getModuleVersion() returns the version
// STRING itself — so every real Gradle sync died with "No such
// property: id for class: java.lang.String". The group/name/version
// live directly on the dependency. The template is rendered here
// (no Gradle run) so this exact mistake cannot come back silently.
func TestGradleResolverScriptAccessors(t *testing.T) {
	script := gradleResolverBuildScript("mavenCentral()\n", "", "\tdownloadDependencies \"org.jetbrains.kotlin:kotlin-stdlib:2.4.21\"\n")
	if !strings.Contains(script, "mavenCentral()") || !strings.Contains(script, "kotlin-stdlib:2.4.21") {
		t.Fatalf("blocks were not interpolated into the script:\n%s", script)
	}
	for _, want := range []string{
		"dep.moduleGroup", "dep.moduleName", "dep.moduleVersion",
		"printDependencyGraph", "firstLevelModuleDependencies",
		// Live progress (UX round item 4): the resolving task says
		// which configuration it is resolving and how many
		// artifacts it landed, so a cold Gradle sync is visibly
		// working instead of silent between the task header and
		// BUILD SUCCESSFUL.
		"Resolving downloadDependencies", "Resolved ${resolved.size()} artifact${resolved.size() == 1 ? '' : 's'} (downloadDependencies)",
		"Resolving downloadProvided", "Resolved ${providedResolved.size()} artifact${providedResolved.size() == 1 ? '' : 's'} (downloadProvided)",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script is missing %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "def id = dep.moduleVersion.id") {
		t.Errorf("script still reads dep.moduleVersion.id (dies on every Gradle sync):\n%s", script)
	}
}
