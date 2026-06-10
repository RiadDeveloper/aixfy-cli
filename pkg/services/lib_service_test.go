package services

import (
	"os"
	"path/filepath"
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
