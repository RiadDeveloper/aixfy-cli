package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// A3-M1: the Kotlin stdlib gate and fallback were blind to
// dependencies that ship whole — a Kotlin-written resource AAR (or
// shared jar) references kotlin/* from classes that never merge
// into AndroidRuntime.jar, so a Java project using one built exit 0
// and crashed with NoClassDefFoundError on first use. The merge
// must now either bundle the stdlib (fallback) or fail loudly
// naming the shipped artifact (gate) — never ship a green .aix
// with neither. Both resolutions are correct; which one happens
// depends on whether the Kotlin runtime resolves in this
// environment (it does not in the test sandbox, so the gate fires
// there).

func setupShippedKotlinProject(t *testing.T) (*services.FileService, *services.LibService, *config.Config, string, []byte) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\nversion: '1.0'\nmin_sdk: 7\n"), 0644); err != nil {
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
	// The extension's own code is plain Java: no kotlin references.
	plain := minimalClass(t, []string{"java/lang/Object"}, []int{1}, 2, 2)
	sourcesJar := filepath.Join(dir, "sources.jar")
	writeZipWithEntry(t, sourcesJar, "com/example/app/App.class", plain)
	// Real kotlinc output referencing kotlin/jvm/internal/Intrinsics.
	real, err := os.ReadFile("testdata/kotlin_refs.class")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Resolver = "maven"
	return fs, lib, cfg, sourcesJar, real
}

// mergedJarHasKotlin reports whether the merged jar carries any
// kotlin/* class — i.e. whether the stdlib fallback bundled it.
func mergedJarHasKotlin(t *testing.T, jarPath string) bool {
	t.Helper()
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		t.Fatalf("merged jar unreadable: %v", err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "kotlin/") && strings.HasSuffix(f.Name, ".class") {
			return true
		}
	}
	return false
}

func mergedJarHasClass(t *testing.T, jarPath, class string) bool {
	t.Helper()
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		t.Fatalf("merged jar unreadable: %v", err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == class {
			return true
		}
	}
	return false
}

// assertKotlinShippedWholeOutcome is the shared A3-M1 assertion:
// either the merge fails loudly naming the shipped artifact, or it
// succeeds with the stdlib bundled. A green merge with no kotlin
// classes is the bug: the shipped artifact's kotlin references
// would crash at runtime with NoClassDefFoundError.
func assertKotlinShippedWholeOutcome(t *testing.T, out string, err error, wantName string) {
	t.Helper()
	if err != nil {
		if !strings.Contains(err.Error(), "NoClassDefFoundError") {
			t.Fatalf("merge failed, but not at the Kotlin gate: %v", err)
		}
		if !strings.Contains(err.Error(), wantName) {
			t.Fatalf("gate error must name the shipped artifact %q, got: %v", wantName, err)
		}
		return
	}
	if !mergedJarHasKotlin(t, out) {
		t.Fatal("merge succeeded but the merged jar carries no kotlin/* classes: the shipped artifact references the stdlib and the extension would crash with NoClassDefFoundError on first use")
	}
}

func TestMergeGateSeesKotlinInShippedWholeAar(t *testing.T) {
	fs, lib, cfg, sourcesJar, real := setupShippedKotlinProject(t)
	dir := fs.Cwd
	// A Kotlin-written resource AAR: extracted dir carries res/ (so
	// it ships whole) and a classes.jar whose class references
	// kotlin/* — with no stdlib declared anywhere.
	aarPath := filepath.Join(dir, "fake-lib-1.0.aar")
	writeZipWithEntry(t, aarPath, "AndroidManifest.xml", []byte("<manifest/>"))
	extractDir := filepath.Join(dir, "fake-lib-1.0")
	if err := os.MkdirAll(filepath.Join(extractDir, "res", "values"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extractDir, "AndroidManifest.xml"), []byte("<manifest/>"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extractDir, "res", "values", "strings.xml"), []byte("<resources/>"), 0644); err != nil {
		t.Fatal(err)
	}
	writeZipWithEntry(t, filepath.Join(extractDir, "classes.jar"), "com/lib/KtLib.class", real)
	aar := resolver.Artifact{
		Coordinate: "com.example:fake-lib:1.0", Scope: resolver.ScopeCompile,
		ArtifactFile: aarPath, Packaging: "aar",
	}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{
		aar.Coordinate: aar,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cfg.Dependencies = []string{"com.example:fake-lib:1.0"}
	bc := &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
	out, err := bc.mergeToAndroidRuntimeJar(sourcesJar, cfg, false, false)
	assertKotlinShippedWholeOutcome(t, out, err, "fake-lib-1.0")
	if err == nil && mergedJarHasClass(t, out, "com/lib/KtLib.class") {
		t.Error("the shipped-whole AAR's classes were merged into AndroidRuntime.jar — they must ship only inside the AAR")
	}
}

func TestMergeGateSeesKotlinInSharedJar(t *testing.T) {
	fs, lib, cfg, sourcesJar, real := setupShippedKotlinProject(t)
	dir := fs.Cwd
	// A Kotlin-written shared plain JAR: ships whole under files/,
	// never merged.
	sharedPath := filepath.Join(dir, "shared-lib-1.0.jar")
	writeZipWithEntry(t, sharedPath, "com/lib/SharedKt.class", real)
	shared := resolver.Artifact{
		Coordinate: "com.example:shared-lib:1.0", Scope: resolver.ScopeCompile,
		ArtifactFile: sharedPath, Packaging: "jar",
	}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{
		shared.Coordinate: shared,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cfg.Dependencies = []string{"com.example:shared-lib:1.0"}
	cfg.SharedDeps = []string{"com.example:shared-lib:1.0"}
	bc := &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
	out, err := bc.mergeToAndroidRuntimeJar(sourcesJar, cfg, false, false)
	assertKotlinShippedWholeOutcome(t, out, err, "shared-lib-1.0.jar")
	if err == nil && mergedJarHasClass(t, out, "com/lib/SharedKt.class") {
		t.Error("the shared jar's classes were merged into AndroidRuntime.jar — they must ship whole only")
	}
}
