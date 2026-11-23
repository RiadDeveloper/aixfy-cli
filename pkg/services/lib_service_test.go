package services

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
)

func TestResolveLibPath(t *testing.T) {
	tmpDir := t.TempDir()

	// Create a fake lib folder inside tmpDir (simulating Cwd)
	libDir := filepath.Join(tmpDir, "lib")
	err := os.MkdirAll(libDir, 0755)
	if err != nil {
		t.Fatal(err)
	}

	// Create a dummy file inside lib/libs/test.jar
	testJarDir := filepath.Join(libDir, "libs")
	os.MkdirAll(testJarDir, 0755)
	testJarPath := filepath.Join(testJarDir, "test.jar")
	err = os.WriteFile(testJarPath, []byte("dummy"), 0644)
	if err != nil {
		t.Fatal(err)
	}

	lgr := NewLogger()
	fs, err := NewFileService(tmpDir, lgr)
	if err != nil {
		t.Fatal(err)
	}

	// Verify ResolveLibPath can find the file in Cwd
	resolvedPath, ok := fs.ResolveLibPath("libs", "test.jar")
	if !ok {
		t.Fatalf("expected to resolve lib path, but got false")
	}

	expectedPath := filepath.Clean(testJarPath)
	actualPath := filepath.Clean(resolvedPath)
	if expectedPath != actualPath {
		t.Errorf("expected path %s, but got %s", expectedPath, actualPath)
	}
}

// Layout redesign (2026-11-23): the new layout puts the tool dirs at
// the top level of the install root (platform/, runtime/, compilers/,
// optimizers/, tools/) instead of under lib/. The resolver must find
// them there, prefer them over an old lib/ tree when both exist, and
// still resolve a slash-joined single string (AndroidJarPath passes
// "platform/android-36/android.jar" as one element).
func TestResolveLibPathNewLayout(t *testing.T) {
	tmpDir := t.TempDir()
	files := map[string]string{
		"platform/android-36/android.jar":                          "android",
		"runtime/AndroidRuntime.jar":                               "runtime",
		"tools/aixfy-processor.jar":                                "processor",
		"compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar":     "kotlinc",
		"compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar": "xtend",
		"optimizers/proguard/proguard-7.9.1.jar":                   "proguard",
		"optimizers/r8/d8.jar":                                     "d8",
	}
	for rel := range files {
		p := filepath.Join(tmpDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	fs, err := NewFileService(tmpDir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	for rel := range files {
		parts := strings.Split(rel, "/")
		got, ok := fs.ResolveLibPath(parts...)
		if !ok {
			t.Errorf("ResolveLibPath(%v) failed, want %s", parts, rel)
			continue
		}
		if filepath.Clean(got) != filepath.Clean(filepath.Join(tmpDir, filepath.FromSlash(rel))) {
			t.Errorf("ResolveLibPath(%v) = %s, want %s", parts, got, rel)
		}
	}
	// One slash-joined string, not segments.
	got, ok := fs.ResolveLibPath("platform/android-36/android.jar")
	if !ok || filepath.Clean(got) != filepath.Clean(filepath.Join(tmpDir, "platform", "android-36", "android.jar")) {
		t.Errorf("ResolveLibPath(joined) = %q, %v, want the android-36 jar", got, ok)
	}
	// The tool root itself is the install root now, not lib/.
	root, ok := fs.ResolveLibPath()
	if !ok || filepath.Clean(root) != filepath.Clean(tmpDir) {
		t.Errorf("ResolveLibPath() = %q, %v, want %s", root, ok, tmpDir)
	}
}

func TestResolveLibPathNewLayoutWinsOverOld(t *testing.T) {
	tmpDir := t.TempDir()
	newJar := filepath.Join(tmpDir, "platform", "android-36", "android.jar")
	oldJar := filepath.Join(tmpDir, "lib", "android", "android-36", "android.jar")
	for _, p := range []string{newJar, oldJar} {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	fs, err := NewFileService(tmpDir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	got, ok := fs.ResolveLibPath("platform", "android-36", "android.jar")
	if !ok || filepath.Clean(got) != filepath.Clean(newJar) {
		t.Errorf("ResolveLibPath with both layouts = %q, %v, want the new-layout jar %s", got, ok, newJar)
	}
	// And the old-layout path still resolves through the fallback
	// when the new one is absent.
	if err := os.RemoveAll(filepath.Join(tmpDir, "platform")); err != nil {
		t.Fatal(err)
	}
	got, ok = fs.ResolveLibPath("platform", "android-36", "android.jar")
	if !ok || filepath.Clean(got) != filepath.Clean(oldJar) {
		t.Errorf("ResolveLibPath with only the old layout = %q, %v, want %s", got, ok, oldJar)
	}
}

func TestAdjustArtifactPaths(t *testing.T) {
	tmpDir := t.TempDir()

	// Create fake local lib
	libDir := filepath.Join(tmpDir, "lib")
	os.MkdirAll(libDir, 0755)

	lgr := NewLogger()
	fs, err := NewFileService(tmpDir, lgr)
	if err != nil {
		t.Fatal(err)
	}

	ls := &LibService{
		fs:  fs,
		lgr: lgr,
	}

	// Simulate an old home directory path that any user might have had.
	// Using t.TempDir() makes this test portable across all machines and OSes.
	oldHomeDir := t.TempDir()

	art := &resolver.Artifact{
		Coordinate:   "com.example:test:1.0.0",
		ArtifactFile: filepath.Join(oldHomeDir, "libs", "android-33.jar"),
		SourcesJar:   filepath.Join(oldHomeDir, "cache", "some-source.jar"),
	}

	ls.adjustArtifactPaths(art)

	expectedFile := filepath.Clean(filepath.Join(libDir, "libs", "android-33.jar"))
	expectedSrc := filepath.Clean(filepath.Join(libDir, "cache", "some-source.jar"))

	if filepath.Clean(art.ArtifactFile) != expectedFile {
		t.Errorf("expected ArtifactFile %s, but got %s", expectedFile, art.ArtifactFile)
	}
	if filepath.Clean(art.SourcesJar) != expectedSrc {
		t.Errorf("expected SourcesJar %s, but got %s", expectedSrc, art.SourcesJar)
	}
}
