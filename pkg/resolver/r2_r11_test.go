package resolver

import (
	"testing"
)

// R2-R11: if the PARENT manages a BOM version via an import-scoped
// entry (<type>pom</type><scope>import</scope>), the parent's own
// chain processing consumed that entry as a BOM import and flattened
// it away, so a child re-importing the same BOM version-less still
// could not find the version. The plain pom-type parent entry
// (R2-R3's case) works because it survives in the parent's
// flattened management — the import-scoped one must survive too,
// as the version record for child lookups.
func TestR2R11_ParentImportScopedBomVersionSurvivesForChild(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	// The parent imports the BOM itself (import-scoped, version
	// 1.0): its chain processing must preserve that version
	// record even while it flattens the BOM's contents.
	writeFixPom(t, local, "com.example:parent:1.0", pomDoc("com.example", "parent", "1.0",
		`<dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>bom</artifactId><version>1.0</version><type>pom</type><scope>import</scope></dependency></dependencies></dependencyManagement>`))
	bomPom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>bom</artifactId><version>1.0</version><packaging>pom</packaging>` +
		`<dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>2.0</version></dependency></dependencies></dependencyManagement></project>`
	writeFixPom(t, local, "com.example:bom:1.0", bomPom)
	writeFixPom(t, local, "com.example:lib:2.0", pomDoc("com.example", "lib", "2.0", ""))
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version></parent>`+
			`<dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>bom</artifactId><type>pom</type><scope>import</scope></dependency></dependencies></dependencyManagement>`+
			`<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve with parent import-scoped BOM version failed: %v", err)
	}
	for _, a := range arts {
		if a.Coordinate == "com.example:lib:2.0" {
			return
		}
	}
	t.Fatalf("BOM-managed lib did not resolve, got %+v", arts)
}

// TestR2R11_ApplierSkipsImportScopedEntries: a preserved import
// entry is a version record for BOM lookups, never a dependency
// default — Maven never applies import-scoped management to a
// regular dependency. A pom-typed dep on the BOM must keep its
// compile scope, or the scope filter would silently drop it from
// the closure.
func TestR2R11_ApplierSkipsImportScopedEntries(t *testing.T) {
	managed := []Dependency{{
		GroupID: "com.example", ArtifactID: "bom", Version: "1.0",
		Type: "pom", Scope: ScopeImportMediated, ScopeExplicit: true,
	}}
	deps := []Dependency{{
		GroupID: "com.example", ArtifactID: "bom",
		Type: "pom", Scope: ScopeCompileMediated, ScopeExplicit: false,
	}}
	got := DependencyManagementApplier{}.Apply(deps, managed)
	if len(got) != 1 {
		t.Fatalf("expected one dep back, got %+v", got)
	}
	if got[0].Scope != ScopeCompileMediated {
		t.Fatalf("import-scoped management must not set scope=import on a dep, got scope %q", got[0].Scope)
	}
	// Control: a plain pom-type managed entry still applies its
	// version to a version-less dep.
	plain := []Dependency{{
		GroupID: "com.example", ArtifactID: "bom", Version: "1.0",
		Type: "pom", Scope: ScopeCompileMediated, ScopeExplicit: false,
	}}
	dep := []Dependency{{
		GroupID: "com.example", ArtifactID: "bom",
		Type: "pom", Scope: ScopeCompileMediated, ScopeExplicit: false,
	}}
	got = DependencyManagementApplier{}.Apply(dep, plain)
	if got[0].Version != "1.0" {
		t.Fatalf("plain managed entry must still supply the version, got %+v", got[0])
	}
}
