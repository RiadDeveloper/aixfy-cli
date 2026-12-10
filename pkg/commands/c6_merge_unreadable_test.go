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

// C6 (audit 2026-11-23): mergeToAndroidRuntimeJar warned-and-skipped
// a dependency jar it could not read, so the build shipped an .aix
// missing that jar's classes. A corrupt compile-scope jar is
// unreachable here in practice — javac/kotlinc reject it first
// (C4) — but a runtime-scope transitive is never on the compile
// classpath (compileClasspath takes compile/provided scope only)
// while the merge loop merges runtime scope too, so a corrupt
// runtime jar used to vanish with only a warning. The merge now
// fails loudly naming the jar.

func writeZipWithEntry(t *testing.T, path, name string, content []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func setupC6Project(t *testing.T, runtimeJarValid bool) (*services.FileService, *services.LibService, *config.Config, string) {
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
	// The extension's own compiled sources jar: one class entry.
	sourcesJar := filepath.Join(dir, "sources.jar")
	writeZipWithEntry(t, sourcesJar, "com/example/app/App.class", []byte{0xCA, 0xFE, 0xBA, 0xBE})
	// Direct dep (compile) with a runtime-scope transitive.
	appJar := filepath.Join(dir, "app-lib-1.0.jar")
	writeZipWithEntry(t, appJar, "com/example/applib/Lib.class", []byte{0xCA, 0xFE, 0xBA, 0xBE})
	runtimeJar := filepath.Join(dir, "runtime-lib-1.0.jar")
	if runtimeJarValid {
		writeZipWithEntry(t, runtimeJar, "com/example/rt/Rt.class", []byte{0xCA, 0xFE, 0xBA, 0xBE})
	} else {
		if err := os.WriteFile(runtimeJar, []byte("this is not a zip file at all"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	appLib := resolver.Artifact{
		Coordinate: "com.example:app-lib:1.0", Scope: resolver.ScopeCompile,
		ArtifactFile: appJar, Packaging: "jar",
		Dependencies: []string{"com.example:runtime-lib:1.0"},
	}
	runtimeLib := resolver.Artifact{
		Coordinate: "com.example:runtime-lib:1.0", Scope: resolver.ScopeRuntime,
		ArtifactFile: runtimeJar, Packaging: "jar",
	}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{
		appLib.Coordinate: appLib, runtimeLib.Coordinate: runtimeLib,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Resolver = "maven"
	cfg.Dependencies = []string{"com.example:app-lib:1.0"}
	return fs, lib, cfg, sourcesJar
}

func TestMergeFailsOnUnreadableRuntimeJar(t *testing.T) {
	fs, lib, cfg, sourcesJar := setupC6Project(t, false)
	bc := &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
	_, err := bc.mergeToAndroidRuntimeJar(sourcesJar, cfg, false, false)
	if err == nil {
		t.Fatal("expected the merge to fail on the corrupt runtime-scope jar")
	}
	if !strings.Contains(err.Error(), "runtime-lib-1.0.jar") {
		t.Errorf("error must name the unreadable jar, got %v", err)
	}
}

func TestMergeSucceedsWithValidRuntimeJar(t *testing.T) {
	fs, lib, cfg, sourcesJar := setupC6Project(t, true)
	bc := &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
	out, err := bc.mergeToAndroidRuntimeJar(sourcesJar, cfg, false, false)
	if err != nil {
		t.Fatalf("merge with valid jars must succeed: %v", err)
	}
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatalf("merged jar unreadable: %v", err)
	}
	defer zr.Close()
	found := map[string]bool{}
	for _, f := range zr.File {
		found[f.Name] = true
	}
	for _, want := range []string{"com/example/app/App.class", "com/example/applib/Lib.class", "com/example/rt/Rt.class"} {
		if !found[want] {
			t.Errorf("merged jar is missing %s (got %v)", want, found)
		}
	}
}

// Regression (2026-11-23, SqlCipher): a code-less AAR — an AAR that
// legitimately carries no classes.jar (androidx.sqlite:sqlite:2.7.0
// ships only AndroidManifest.xml + META-INF/ + LICENSE, SHA-256
// verified against Maven Central) — must NOT fail the merge.
// ClassesJar() computes the path without checking it exists, so the
// merge loop must skip a missing classes.jar. The C6 hard error stays
// for jars that exist but cannot be read (TestMergeFailsOnUnreadable-
// RuntimeJar above).
func TestMergeSkipsCodelessAar(t *testing.T) {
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
	sourcesJar := filepath.Join(dir, "sources.jar")
	writeZipWithEntry(t, sourcesJar, "com/example/app/App.class", []byte{0xCA, 0xFE, 0xBA, 0xBE})
	appJar := filepath.Join(dir, "app-lib-1.0.jar")
	writeZipWithEntry(t, appJar, "com/example/applib/Lib.class", []byte{0xCA, 0xFE, 0xBA, 0xBE})
	// Code-less AAR: a valid .aar whose extracted dir holds only an
	// AndroidManifest.xml — no classes.jar, exactly like sqlite 2.7.0.
	aarPath := filepath.Join(dir, "sqlite-2.7.0.aar")
	writeZipWithEntry(t, aarPath, "AndroidManifest.xml", []byte("<manifest/>"))
	extractDir := filepath.Join(dir, "sqlite-2.7.0")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extractDir, "AndroidManifest.xml"), []byte("<manifest/>"), 0644); err != nil {
		t.Fatal(err)
	}
	appLib := resolver.Artifact{
		Coordinate: "com.example:app-lib:1.0", Scope: resolver.ScopeCompile,
		ArtifactFile: appJar, Packaging: "jar",
		Dependencies: []string{"androidx.sqlite:sqlite:2.7.0"},
	}
	sqliteAar := resolver.Artifact{
		Coordinate: "androidx.sqlite:sqlite:2.7.0", Scope: resolver.ScopeRuntime,
		ArtifactFile: aarPath, Packaging: "aar",
	}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{
		appLib.Coordinate: appLib, sqliteAar.Coordinate: sqliteAar,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Resolver = "maven"
	cfg.Dependencies = []string{"com.example:app-lib:1.0"}
	bc := &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
	out, err := bc.mergeToAndroidRuntimeJar(sourcesJar, cfg, false, false)
	if err != nil {
		t.Fatalf("merge with a code-less AAR must succeed: %v", err)
	}
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatalf("merged jar unreadable: %v", err)
	}
	defer zr.Close()
	found := map[string]bool{}
	for _, f := range zr.File {
		found[f.Name] = true
	}
	for _, want := range []string{"com/example/app/App.class", "com/example/applib/Lib.class"} {
		if !found[want] {
			t.Errorf("merged jar is missing %s (got %v)", want, found)
		}
	}
}
