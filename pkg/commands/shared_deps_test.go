package commands

import (
	"archive/zip"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

func sharedDepsTestArtifacts() []resolver.Artifact {
	return []resolver.Artifact{
		{Coordinate: "com.google.code.gson:gson:2.10.1", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/gson-2.10.1.jar", Packaging: "jar"},
		{Coordinate: "androidx.appcompat:appcompat:1.6.1", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/appcompat-1.6.1.aar", Packaging: "aar"},
		{Coordinate: "androidx.annotation:annotation:1.6.0", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/annotation-1.6.0.jar", Packaging: "jar"},
		{Coordinate: "my-lib.aar", Scope: resolver.ScopeCompile, ArtifactFile: "/proj/deps/my-lib.aar", Packaging: "aar"},
	}
}

func TestConfigParsesSharedDeps(t *testing.T) {
	dir := t.TempDir()
	yml := "min_sdk: 7\nshared_deps:\n  - 'com.google.code.gson:gson:2.10.1'\n  - 'androidx.appcompat:appcompat:1.6.1'\n"
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatalf("write aixfy.yml: %v", err)
	}
	cfg, err := config.LoadConfig(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(cfg.SharedDeps) != 2 || cfg.SharedDeps[0] != "com.google.code.gson:gson:2.10.1" || cfg.SharedDeps[1] != "androidx.appcompat:appcompat:1.6.1" {
		t.Fatalf("SharedDeps = %q, want [gson appcompat]", cfg.SharedDeps)
	}
}

func TestConfigRejectsEmptySharedDep(t *testing.T) {
	dir := t.TempDir()
	yml := "min_sdk: 7\nshared_deps:\n  - ''\n"
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatalf("write aixfy.yml: %v", err)
	}
	if _, err := config.LoadConfig(filepath.Join(dir, "aixfy.yml")); err == nil {
		t.Fatal("empty shared_deps entry must fail config validation, got nil")
	} else if !strings.Contains(err.Error(), "shared_deps") {
		t.Fatalf("error must name shared_deps: %v", err)
	}
}

func TestResolveSharedDepsJarAlsoInDependencies(t *testing.T) {
	cfg := &config.Config{SharedDeps: []string{"com.google.code.gson:gson:2.10.1"}}
	matched, err := resolveSharedDeps(cfg, sharedDepsTestArtifacts())
	if err != nil {
		t.Fatalf("resolveSharedDeps: %v", err)
	}
	art, ok := matched["com.google.code.gson:gson:2.10.1"]
	if !ok {
		t.Fatalf("gson not matched, got %v", matched)
	}
	if art.Packaging != "jar" {
		t.Fatalf("gson packaging = %q, want jar", art.Packaging)
	}
}

func TestResolveSharedDepsAarThreePartForm(t *testing.T) {
	// The usual spelling of an AAR dep is 3-part
	// (group:artifact:version), which parses with packaging "jar"
	// — it must still match the AAR artifact.
	cfg := &config.Config{SharedDeps: []string{"androidx.appcompat:appcompat:1.6.1"}}
	matched, err := resolveSharedDeps(cfg, sharedDepsTestArtifacts())
	if err != nil {
		t.Fatalf("resolveSharedDeps: %v", err)
	}
	art, ok := matched["androidx.appcompat:appcompat:1.6.1"]
	if !ok {
		t.Fatalf("appcompat not matched, got %v", matched)
	}
	if art.Packaging != "aar" {
		t.Fatalf("appcompat packaging = %q, want aar", art.Packaging)
	}
}

func TestResolveSharedDepsUnresolvableFailsLoudly(t *testing.T) {
	cfg := &config.Config{SharedDeps: []string{"com.example:nope:9.9.9"}}
	_, err := resolveSharedDeps(cfg, sharedDepsTestArtifacts())
	if err == nil {
		t.Fatal("unresolvable shared_dep must fail, got nil")
	}
	if !strings.Contains(err.Error(), "com.example:nope:9.9.9") || !strings.Contains(err.Error(), "could not be resolved") {
		t.Fatalf("error must name the coordinate and say it could not be resolved: %v", err)
	}
}

func TestResolveSharedDepsInvalidCoordinateFails(t *testing.T) {
	cfg := &config.Config{SharedDeps: []string{"just-a-name"}}
	_, err := resolveSharedDeps(cfg, sharedDepsTestArtifacts())
	if err == nil {
		t.Fatal("invalid coordinate must fail, got nil")
	}
	if !strings.Contains(err.Error(), "just-a-name") {
		t.Fatalf("error must name the entry: %v", err)
	}
}

func TestResolveSharedDepsDuplicateVersionsFail(t *testing.T) {
	cfg := &config.Config{SharedDeps: []string{
		"com.google.code.gson:gson:2.10.1",
		"com.google.code.gson:gson:2.9.0",
	}}
	_, err := resolveSharedDeps(cfg, sharedDepsTestArtifacts())
	if err == nil {
		t.Fatal("two versions of one shared library must fail, got nil")
	}
	if !strings.Contains(err.Error(), "duplicates") {
		t.Fatalf("error must say duplicates: %v", err)
	}
}

func TestResolveSharedDepsExactDuplicateFails(t *testing.T) {
	cfg := &config.Config{SharedDeps: []string{
		"com.google.code.gson:gson:2.10.1",
		"com.google.code.gson:gson:2.10.1",
	}}
	_, err := resolveSharedDeps(cfg, sharedDepsTestArtifacts())
	if err == nil {
		t.Fatal("the same shared_dep twice must fail, got nil")
	}
}

func TestResolveSharedDepsLocalFile(t *testing.T) {
	cfg := &config.Config{SharedDeps: []string{"my-lib.aar"}}
	matched, err := resolveSharedDeps(cfg, sharedDepsTestArtifacts())
	if err != nil {
		t.Fatalf("resolveSharedDeps: %v", err)
	}
	if _, ok := matched["my-lib.aar"]; !ok {
		t.Fatalf("local AAR not matched, got %v", matched)
	}
}

func TestShipSharedDepJarAndAar(t *testing.T) {
	bc := &BuildCommand{lgr: services.NewLogger()}
	arts := sharedDepsTestArtifacts()
	if err := bc.shipSharedDep(arts[0]); err != nil {
		t.Fatalf("shipSharedDep gson: %v", err)
	}
	if err := bc.shipSharedDep(arts[1]); err != nil {
		t.Fatalf("shipSharedDep appcompat: %v", err)
	}
	if len(bc.sharedJarArts) != 1 || bc.sharedJarArts[0].Coordinate != "com.google.code.gson:gson:2.10.1" {
		t.Fatalf("sharedJarArts = %v, want [gson]", bc.sharedJarArts)
	}
	if len(bc.shippedAars) != 1 || bc.shippedAars[0] != "/cache/appcompat-1.6.1.aar" {
		t.Fatalf("shippedAars = %v, want [appcompat aar]", bc.shippedAars)
	}
	if !bc.sharedAarPaths["/cache/appcompat-1.6.1.aar"] {
		t.Fatal("appcompat must be recorded in sharedAarPaths")
	}
	if len(bc.shippedAarArts) != 1 {
		t.Fatalf("shippedAarArts = %v, want [appcompat]", bc.shippedAarArts)
	}
}

func TestShipSharedDepDuplicateVersionFails(t *testing.T) {
	bc := &BuildCommand{lgr: services.NewLogger()}
	arts := sharedDepsTestArtifacts()
	if err := bc.shipSharedDep(arts[0]); err != nil {
		t.Fatalf("shipSharedDep gson 2.10.1: %v", err)
	}
	// A different version of the same library, already shipped as a
	// resource AAR (or a shared dep) — same group:artifact.
	other := resolver.Artifact{Coordinate: "com.google.code.gson:gson:2.9.0", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/gson-2.9.0.jar", Packaging: "jar"}
	if err := bc.shipSharedDep(other); err == nil {
		t.Fatal("second version of a shipped library must fail, got nil")
	} else if !strings.Contains(err.Error(), "duplicates") {
		t.Fatalf("error must say duplicates: %v", err)
	}
	// The same coordinate again is the same dep, not a duplicate.
	if err := bc.recordShippedDepKey(arts[0]); err != nil {
		t.Fatalf("same coordinate re-recorded must not fail: %v", err)
	}
}

func TestStageSharedJarsAndBuildInfosLibraries(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}

	// Fake resolved jar, byte-identical after staging.
	jarPath := filepath.Join(dir, "gson-2.10.1.jar")
	jarBytes := []byte("fake-gson-jar-bytes")
	if err := os.WriteFile(jarPath, jarBytes, 0644); err != nil {
		t.Fatalf("write fake jar: %v", err)
	}
	bc.sharedJarArts = []resolver.Artifact{
		{Coordinate: "com.google.code.gson:gson:2.10.1", Scope: resolver.ScopeCompile, ArtifactFile: jarPath, Packaging: "jar"},
	}
	if err := bc.stageSharedJars(); err != nil {
		t.Fatalf("stageSharedJars: %v", err)
	}
	staged := filepath.Join(fs.BuildRawDir(), "files", "gson-2.10.1.jar")
	got, err := os.ReadFile(staged)
	if err != nil {
		t.Fatalf("staged jar missing at %s: %v", staged, err)
	}
	if string(got) != string(jarBytes) {
		t.Fatal("staged jar must be byte-identical to the resolved artifact")
	}
	if len(bc.sharedJarNames) != 1 || bc.sharedJarNames[0] != "gson-2.10.1.jar" {
		t.Fatalf("sharedJarNames = %v, want [gson-2.10.1.jar]", bc.sharedJarNames)
	}

	// libraries must name the shipped AAR and the shared JAR.
	bc.shippedAars = []string{"/cache/appcompat-1.6.1.aar"}
	filesDir := filepath.Join(fs.BuildRawDir(), "files")
	if err := os.MkdirAll(filesDir, 0755); err != nil {
		t.Fatalf("mkdir files: %v", err)
	}
	infos, _ := json.Marshal([]map[string]interface{}{{"type": "com.example.Foo"}})
	if err := os.WriteFile(filepath.Join(filesDir, "component_build_infos.json"), infos, 0644); err != nil {
		t.Fatalf("write build infos: %v", err)
	}
	if err := bc.updateBuildInfosLibraries(); err != nil {
		t.Fatalf("updateBuildInfosLibraries: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(filesDir, "component_build_infos.json"))
	if err != nil {
		t.Fatalf("read build infos: %v", err)
	}
	var out []map[string]interface{}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("parse build infos: %v", err)
	}
	libs, ok := out[0]["libraries"].([]interface{})
	if !ok {
		t.Fatalf("libraries missing or wrong type: %v", out[0]["libraries"])
	}
	if len(libs) != 2 || libs[0] != "appcompat-1.6.1.aar" || libs[1] != "gson-2.10.1.jar" {
		t.Fatalf("libraries = %v, want [appcompat-1.6.1.aar gson-2.10.1.jar] (sorted)", libs)
	}
}

// A-L1: the dedup key and the AndroidRuntime guard are
// case-insensitive. Two shared jars whose names differ only by
// case stage to the same files/ entry on Windows/macOS, and a
// shared jar named androidruntime.jar would overwrite the
// extension's own runtime jar there — both must fail loudly.
func TestStageSharedJarsRejectsCaseOnlyCollision(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}

	upper := filepath.Join(dir, "Foo-1.0.jar")
	lower := filepath.Join(dir, "foo-1.0.jar")
	for _, p := range []string{upper, lower} {
		if err := os.WriteFile(p, []byte("fake-jar-bytes"), 0644); err != nil {
			t.Fatalf("write fake jar: %v", err)
		}
	}
	bc.sharedJarArts = []resolver.Artifact{
		{Coordinate: "com.example:foo-upper:1.0", Scope: resolver.ScopeCompile, ArtifactFile: upper, Packaging: "jar"},
		{Coordinate: "com.example:foo-lower:1.0", Scope: resolver.ScopeCompile, ArtifactFile: lower, Packaging: "jar"},
	}
	err = bc.stageSharedJars()
	if err == nil {
		t.Fatal("two shared jars differing only by case staged without error, want a loud failure")
	}
	if !strings.Contains(err.Error(), "same file name") {
		t.Fatalf("error = %q, want it to name the colliding file name", err.Error())
	}
}

func TestStageSharedJarsRejectsAndroidRuntimeCaseVariant(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}

	jarPath := filepath.Join(dir, "androidruntime.jar")
	if err := os.WriteFile(jarPath, []byte("fake-jar-bytes"), 0644); err != nil {
		t.Fatalf("write fake jar: %v", err)
	}
	bc.sharedJarArts = []resolver.Artifact{
		{Coordinate: "com.example:evil:1.0", Scope: resolver.ScopeCompile, ArtifactFile: jarPath, Packaging: "jar"},
	}
	err = bc.stageSharedJars()
	if err == nil {
		t.Fatal("a shared jar named androidruntime.jar staged without error, want a loud failure")
	}
	if !strings.Contains(err.Error(), "AndroidRuntime.jar") {
		t.Fatalf("error = %q, want it to name AndroidRuntime.jar", err.Error())
	}
}

func TestStageShippedAarsKeepsSharedAarWholeWithOptimize(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	aarPath := makeTestAar(t, map[string]string{
		"classes.jar":            "fake-classes",
		"AndroidManifest.xml":    "<manifest/>",
		"R.txt":                  "int id foo 0x7f010000",
		"res/values/strings.xml": "<resources/>",
	})
	cfg := &config.Config{OptimizeAars: true}

	// Shared AAR + optimize_aars: the staged copy must keep
	// classes.jar — the classes live only inside the AAR.
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	bc.shippedAars = []string{aarPath}
	bc.sharedAarPaths = map[string]bool{aarPath: true}
	if err := bc.stageShippedAars(cfg); err != nil {
		t.Fatalf("stageShippedAars: %v", err)
	}
	staged := filepath.Join(fs.BuildRawDir(), "aars", "test.aar")
	if !aarHasEntry(t, staged, "classes.jar") {
		t.Fatal("shared AAR staged with optimize_aars must keep classes.jar")
	}

	// Same AAR, not shared: optimize_aars strips classes.jar.
	bc2 := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	bc2.shippedAars = []string{aarPath}
	if err := bc2.stageShippedAars(cfg); err != nil {
		t.Fatalf("stageShippedAars: %v", err)
	}
	if aarHasEntry(t, staged, "classes.jar") {
		t.Fatal("non-shared AAR staged with optimize_aars must drop classes.jar")
	}
}

// TestStageShippedAarsRejectsBasenameCollision (B-P2-11): two
// shipped AARs with the same file name must fail loudly instead
// of the second silently overwriting the first in aars/.
func TestStageShippedAarsRejectsBasenameCollision(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	first := makeTestAar(t, map[string]string{
		"classes.jar":         "first-classes",
		"AndroidManifest.xml": "<manifest package=\"com.a\"/>",
	})
	// A second AAR with the same basename in another directory.
	otherDir := filepath.Join(dir, "other")
	if err := os.MkdirAll(otherDir, 0755); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(otherDir, "test.aar")
	if err := copyFile(first, second); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	bc.shippedAars = []string{first, second}
	if err := bc.stageShippedAars(cfg); err == nil {
		t.Fatal("stageShippedAars accepted two AARs with the same basename, want a loud failure")
	} else if !strings.Contains(err.Error(), "test.aar") {
		t.Fatalf("stageShippedAars error %q does not name the colliding basename", err.Error())
	}
	// Same basename differing only by case collides too.
	upper := filepath.Join(otherDir, "Test.aar")
	if err := copyFile(first, upper); err != nil {
		t.Fatal(err)
	}
	bc.shippedAars = []string{first, upper}
	if err := bc.stageShippedAars(cfg); err == nil {
		t.Fatal("stageShippedAars accepted two AARs whose basenames differ only by case, want a loud failure")
	}
}

func aarHasEntry(t *testing.T, path, name string) bool {
	t.Helper()
	r, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open staged AAR %s: %v", path, err)
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name == name {
			return true
		}
	}
	return false
}

// Final round (2026-11-23): a pom-packaged shared dep (a
// Kotlin-multiplatform aggregator marker, or a relocation marker)
// ships no classes of its own — it must fail up front in
// resolveSharedDeps, not only after minutes of compiling in the
// merge loop ("unexpected packaging").
func TestResolveSharedDepsPomPackagedFailsUpFront(t *testing.T) {
	arts := append(sharedDepsTestArtifacts(), resolver.Artifact{
		Coordinate: "org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.0", Scope: resolver.ScopeCompile,
		ArtifactFile: "/cache/kotlinx-coroutines-core-1.8.0.pom", Packaging: "pom",
		Dependencies: []string{"org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.8.0"},
	})
	cfg := &config.Config{SharedDeps: []string{"org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.0"}}
	_, err := resolveSharedDeps(cfg, arts)
	if err == nil {
		t.Fatal("pom-packaged shared_dep must fail, got nil")
	}
	if !strings.Contains(err.Error(), "pom-packaged") {
		t.Fatalf("error must say pom-packaged: %v", err)
	}
}
