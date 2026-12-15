package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// C2 + C3 (audit 2026-11-23): a LOCAL AAR (deps/*.aar) extracts
// under .AIXFY/build/extracted-aars/, not next to the artifact file
// — but the manifest merger and the ProGuard-rule collector both
// used the remote (sibling-directory) layout, so a local AAR's
// manifest components lost their shrinker keep rules and its
// proguard.txt was never read, silently in both cases.

func writeLocalAarFixture(t *testing.T, path, manifest, proguardRule string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	add := func(name, content string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if manifest != "" {
		add("AndroidManifest.xml", manifest)
	}
	// A minimal classes.jar (an empty zip is a valid jar): the
	// extractor requires one for an AAR that ships it.
	cw, err := zw.Create("classes.jar")
	if err != nil {
		t.Fatal(err)
	}
	emptyJar := zip.NewWriter(cw)
	if err := emptyJar.Close(); err != nil {
		t.Fatal(err)
	}
	if proguardRule != "" {
		add("proguard.txt", proguardRule)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func setupLocalAarProject(t *testing.T) (*services.FileService, *services.LibService, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	depsDir := filepath.Join(dir, "deps")
	for _, d := range []string{srcDir, depsDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	mainManifest := `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.localaar"><application><activity android:name="com.example.localaar.MainActivity"/></application></manifest>`
	if err := os.WriteFile(filepath.Join(srcDir, "AndroidManifest.xml"), []byte(mainManifest), 0644); err != nil {
		t.Fatal(err)
	}
	aarManifest := `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.mylib"><application><activity android:name="com.example.mylib.MyActivity"/><service android:name="com.example.mylib.MyService"/></application></manifest>`
	writeLocalAarFixture(t, filepath.Join(depsDir, "mylib.aar"), aarManifest, "-keep class com.example.mylib.KeepMe { *; }\n")
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{"mylib.aar"}
	cfg.CollectRules = true
	return fs, lib, cfg
}

func TestMergeProjectManifestsIncludesLocalAar(t *testing.T) {
	fs, lib, cfg := setupLocalAarProject(t)
	var warnings []string
	if err := mergeProjectManifests(fs, lib, cfg, nil, func(msg string) { warnings = append(warnings, msg) }); err != nil {
		t.Fatalf("mergeProjectManifests: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("expected no missing-manifest warnings, got %v", warnings)
	}
	out, err := os.ReadFile(filepath.Join(fs.BuildFilesDir(), "AndroidManifest.xml"))
	if err != nil {
		t.Fatalf("merged manifest missing: %v", err)
	}
	for _, want := range []string{"com.example.mylib.MyActivity", "com.example.mylib.MyService", "com.example.localaar.MainActivity"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("merged manifest is missing %s:\n%s", want, out)
		}
	}
}

func TestMergeProjectManifestsWarnsWhenAarHasNoManifest(t *testing.T) {
	// A local AAR with no AndroidManifest.xml inside: the merge
	// must warn naming the AAR instead of silently copying the
	// extension manifest through as if the AAR had no components.
	// (Deleting the extraction dir does not reproduce this:
	// ExtensionDependencies re-extracts it on the next call.)
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	depsDir := filepath.Join(dir, "deps")
	for _, d := range []string{srcDir, depsDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	mainManifest := `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.localaar"><application><activity android:name="com.example.localaar.MainActivity"/></application></manifest>`
	if err := os.WriteFile(filepath.Join(srcDir, "AndroidManifest.xml"), []byte(mainManifest), 0644); err != nil {
		t.Fatal(err)
	}
	writeLocalAarFixture(t, filepath.Join(depsDir, "mylib.aar"), "", "-keep class com.example.mylib.KeepMe { *; }\n")
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{"mylib.aar"}
	var warnings []string
	if err := mergeProjectManifests(fs, lib, cfg, nil, func(msg string) { warnings = append(warnings, msg) }); err != nil {
		t.Fatalf("mergeProjectManifests: %v", err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "mylib.aar") {
		t.Fatalf("expected one warning naming mylib.aar, got %v", warnings)
	}
	out, err := os.ReadFile(filepath.Join(fs.BuildFilesDir(), "AndroidManifest.xml"))
	if err != nil {
		t.Fatalf("merged manifest missing: %v", err)
	}
	if string(out) != mainManifest {
		t.Fatalf("with no dependency manifest, the extension manifest must pass through unchanged, got %q", string(out))
	}
}

func TestGatherProguardRulesIncludesLocalAar(t *testing.T) {
	fs, lib, cfg := setupLocalAarProject(t)
	if err := mergeProjectManifests(fs, lib, cfg, nil, nil); err != nil {
		t.Fatalf("mergeProjectManifests: %v", err)
	}
	bc := &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
	rules, err := bc.gatherProguardRules(cfg, "", nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	joined := strings.Join(rules, "\n")
	if !strings.Contains(joined, "-keep class com.example.mylib.KeepMe") {
		t.Errorf("local AAR proguard.txt rule missing from collected rules:\n%s", joined)
	}
	// The merged manifest's components must be kept too (C2's
	// downstream effect: getManifestClasses reads the merged
	// manifest).
	for _, want := range []string{
		"-keep class com.example.mylib.MyActivity { *; }",
		"-keep class com.example.mylib.MyService { *; }",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected manifest keep rule %q in collected rules:\n%s", want, joined)
		}
	}
}
