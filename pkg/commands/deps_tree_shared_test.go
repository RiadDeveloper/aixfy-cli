package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// M09: `aixfy deps tree` printed only the project name for a project
// whose only remote deps are shared_deps — RunTree marked an artifact
// direct only when its coordinate appeared under dependencies:,
// provided_dependencies: or compile_time:, never shared_deps:.
// The resolved index (ExtensionDependencies) already treats
// shared_deps as roots, so the tree dropped them at the last step.
func TestDepsTreeShowsSharedDeps(t *testing.T) {
	dir := t.TempDir()
	yml := "author: 'Test'\nversion: '1.0'\nmin_sdk: 7\n" +
		"shared_deps:\n  - 'com.google.code.gson:gson:2.10.1'\n  - 'androidx.appcompat:appcompat:1.6.1'\n"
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
	if lib.ExtensionDepsBox == nil {
		t.Fatal("ExtensionDepsBox is nil in a project dir")
	}
	gson := resolver.Artifact{Coordinate: "com.google.code.gson:gson:2.10.1", Scope: resolver.ScopeCompile, Packaging: "jar"}
	// Gradle stores AARs with the packaging segment in the key
	// (g:a:aar:v) while the config root is plain g:a:v — the tree
	// must match on the triple, not the raw string.
	appcompat := resolver.Artifact{Coordinate: "androidx.appcompat:appcompat:aar:1.6.1", Scope: resolver.ScopeCompile, Packaging: "aar"}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{gson.Coordinate: gson, appcompat.Coordinate: appcompat}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	var code int
	out := captureStdout(t, func() { code = dc.RunTree() })
	if code != 0 {
		t.Fatalf("RunTree() = %d, want 0 (output %q)", code, out)
	}
	if !strings.Contains(out, "com.google.code.gson:gson") {
		t.Errorf("deps tree hid the shared_dep: %q", out)
	}
	if !strings.Contains(out, "androidx.appcompat:appcompat") {
		t.Errorf("deps tree hid the shared AAR dep: %q", out)
	}
}
