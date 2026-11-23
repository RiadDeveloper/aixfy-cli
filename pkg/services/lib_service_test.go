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

	// A path outside the tool tree is left untouched, even when it
	// contains a tool-tree segment: a Maven-cache path such as
	// .../maven2/com/google/android/material/... matched "/android/"
	// inside the group path under the old scan-anywhere rule and
	// was rewritten to a nonexistent <libRoot>/platform/... path
	// (J12 AarRes, Phase 4).
	art := &resolver.Artifact{
		Coordinate:   "com.example:test:1.0.0",
		ArtifactFile: filepath.Join(oldHomeDir, "libs", "android-33.jar"),
		SourcesJar:   filepath.Join(oldHomeDir, "cache", "some-source.jar"),
	}

	ls.adjustArtifactPaths(art)

	if filepath.Clean(art.ArtifactFile) != filepath.Join(oldHomeDir, "libs", "android-33.jar") {
		t.Errorf("expected ArtifactFile untouched, but got %s", art.ArtifactFile)
	}
	if filepath.Clean(art.SourcesJar) != filepath.Join(oldHomeDir, "cache", "some-source.jar") {
		t.Errorf("expected SourcesJar untouched, but got %s", art.SourcesJar)
	}
}

// A Maven-cache artifact path containing a bare "android" segment in
// its group path (com.google.android.*) must survive
// adjustArtifactPaths byte-identical: it is not a tool-tree path,
// and the old substring scan rewrote it to a nonexistent
// <libRoot>/platform/... path, failing the AarRes build 8/8 in the
// Phase 4 matrix (J12).
func TestAdjustArtifactPathsMavenCacheAndroidGroup(t *testing.T) {
	tmpDir := t.TempDir()
	libDir := filepath.Join(tmpDir, "lib")
	if err := os.MkdirAll(libDir, 0755); err != nil {
		t.Fatal(err)
	}
	lgr := NewLogger()
	fs, err := NewFileService(tmpDir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	ls := &LibService{fs: fs, lgr: lgr}

	// The real file exists in the Maven cache: the path must be
	// used verbatim.
	cacheDir := filepath.Join(t.TempDir(), "maven-cache", "maven2", "com", "google", "android", "material", "material", "1.9.0")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}
	aarPath := filepath.Join(cacheDir, "material-1.9.0.aar")
	if err := os.WriteFile(aarPath, []byte("fake-aar"), 0644); err != nil {
		t.Fatal(err)
	}
	art := &resolver.Artifact{
		Coordinate:   "com.google.android.material:material:aar:1.9.0",
		ArtifactFile: aarPath,
		SourcesJar:   filepath.Join(cacheDir, "material-1.9.0-sources.jar"),
	}
	ls.adjustArtifactPaths(art)
	if art.ArtifactFile != aarPath {
		t.Errorf("Maven-cache material path was rewritten: got %s, want %s", art.ArtifactFile, aarPath)
	}
	if strings.Contains(art.ArtifactFile, "platform") {
		t.Errorf("Maven-cache path was mangled into the platform tree: %s", art.ArtifactFile)
	}
}

// A stale cross-root path heals: a CacheBox index written by an
// old install (or the repo tree's box read from a temp-dir binary)
// points at <other-root>/lib/dependencies/... while the current
// libRoot holds the same jar under dependencies/... — the stored
// path is missing, so the tool-tree tail is reinterpreted under
// the current root. A Maven-cache path outside the root never
// heals (no "lib/<tool dir>/" pair), and a stale path whose
// candidate does not exist stays verbatim.
func TestAdjustArtifactPathsCrossRootStaleLib(t *testing.T) {
	tmpDir := t.TempDir()
	// New-layout install root: platform/ marks the tool tree, and
	// the jar lives under dependencies/ at the top level.
	if err := os.MkdirAll(filepath.Join(tmpDir, "platform", "android-36"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "platform", "android-36", "android.jar"), []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	// The jar lives under the CURRENT root, new layout.
	stdlibRel := filepath.Join("dependencies", "org", "jetbrains", "kotlin", "kotlin-stdlib", "2.4.21", "kotlin-stdlib-2.4.21.jar")
	newPath := filepath.Join(tmpDir, stdlibRel)
	if err := os.MkdirAll(filepath.Dir(newPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	lgr := NewLogger()
	fs, err := NewFileService(tmpDir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	ls := &LibService{fs: fs, lgr: lgr}

	oldRoot := t.TempDir()
	stale := filepath.Join(oldRoot, "lib", stdlibRel)
	art := &resolver.Artifact{
		Coordinate:   "org.jetbrains.kotlin:kotlin-stdlib:2.4.21",
		ArtifactFile: stale,
		// A stale Maven-cache path outside the root: no
		// "lib/<tool dir>/" pair, so it must stay verbatim
		// even though the file is missing.
		SourcesJar: filepath.Join(oldRoot, "maven-cache", "maven2", "com", "google", "android", "material", "material", "1.9.0", "material-1.9.0-sources.jar"),
	}
	ls.adjustArtifactPaths(art)
	if filepath.Clean(art.ArtifactFile) != filepath.Clean(newPath) {
		t.Errorf("stale cross-root path was not healed: got %s, want %s", art.ArtifactFile, newPath)
	}
	if !strings.Contains(art.SourcesJar, filepath.Join("com", "google", "android", "material")) {
		t.Errorf("Maven-cache path was rewritten: got %s", art.SourcesJar)
	}
	if filepath.Clean(art.SourcesJar) != filepath.Join(oldRoot, "maven-cache", "maven2", "com", "google", "android", "material", "material", "1.9.0", "material-1.9.0-sources.jar") {
		t.Errorf("Maven-cache path changed: got %s", art.SourcesJar)
	}

	// Stale path, candidate missing: stays verbatim so the
	// failure names the real file.
	art2 := &resolver.Artifact{
		Coordinate:   "com.example:missing:1.0",
		ArtifactFile: filepath.Join(oldRoot, "lib", "dependencies", "com", "example", "missing", "1.0", "missing-1.0.jar"),
	}
	ls.adjustArtifactPaths(art2)
	if filepath.Clean(art2.ArtifactFile) != filepath.Join(oldRoot, "lib", "dependencies", "com", "example", "missing", "1.0", "missing-1.0.jar") {
		t.Errorf("unhealable stale path was rewritten: got %s", art2.ArtifactFile)
	}
}

// An old-layout path under the lib root is translated to its new
// name — but only when the stored path is missing and the translated
// one exists. A stored path that still resolves on disk (an
// unmigrated old install) is kept verbatim.
func TestAdjustArtifactPathsOldLayoutTranslation(t *testing.T) {
	tmpDir := t.TempDir()
	libDir := filepath.Join(tmpDir, "lib")
	// New home for the translated file.
	newHome := filepath.Join(libDir, "runtime")
	if err := os.MkdirAll(newHome, 0755); err != nil {
		t.Fatal(err)
	}
	newPath := filepath.Join(newHome, "annotations.jar")
	if err := os.WriteFile(newPath, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	lgr := NewLogger()
	fs, err := NewFileService(tmpDir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	ls := &LibService{fs: fs, lgr: lgr}

	// Stored old-layout path, file missing: translate.
	art := &resolver.Artifact{
		Coordinate:   "com.example:annotations:1.0",
		ArtifactFile: filepath.Join(libDir, "appinventor", "annotations.jar"),
	}
	ls.adjustArtifactPaths(art)
	if filepath.Clean(art.ArtifactFile) != filepath.Clean(newPath) {
		t.Errorf("old-layout path was not translated: got %s, want %s", art.ArtifactFile, newPath)
	}

	// Stored old-layout path, file present: keep verbatim even
	// though a translated home exists.
	oldPath := filepath.Join(libDir, "appinventor", "existing.jar")
	if err := os.MkdirAll(filepath.Dir(oldPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	art2 := &resolver.Artifact{
		Coordinate:   "com.example:existing:1.0",
		ArtifactFile: oldPath,
	}
	ls.adjustArtifactPaths(art2)
	if filepath.Clean(art2.ArtifactFile) != filepath.Clean(oldPath) {
		t.Errorf("existing old-layout path was rewritten: got %s, want %s", art2.ArtifactFile, oldPath)
	}
}
