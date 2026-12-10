package commands

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// The Gradle-path sources fetch used to run sequentially inside
// the parse loop: one HTTP round-trip per repository per artifact.
// On a slow connection 48 artifacts x 2 repos stalled the sync
// for 4m30s+ after BUILD SUCCESSFUL (2026-12-09 PC log). Phase 2
// now fetches the missing sources jars with the same 8-worker
// pool as the Maven path: four jars that each take 300ms on the
// server must land in well under the 1.2s a sequential parse
// would need.
func TestParseGradleDepFileParallelSources(t *testing.T) {
	const n = 4
	const delay = 300 * time.Millisecond
	srcJar := make([]byte, 4*1024)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "-sources.jar") {
			hits.Add(1)
			time.Sleep(delay)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(srcJar)))
			w.Write(srcJar)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("AIXFY_HOME", t.TempDir())
	cfg := &config.Config{Repositories: []string{srv.URL}}
	dir := t.TempDir()
	var lines []string
	for i := 0; i < n; i++ {
		lines = append(lines, fmt.Sprintf("com.example:lib%d:1.0:jar>%s", i, filepath.Join(dir, fmt.Sprintf("lib%d-1.0.jar", i))))
	}
	depFile := filepath.Join(dir, "dependencies.txt")
	if err := os.WriteFile(depFile, []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	arts, err := parseGradleDepFile(depFile, resolver.ScopeCompile, cfg, false, false, services.NewDiscardingLogger())
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("parseGradleDepFile returned error: %v", err)
	}
	// Sequential would need n*delay = 1.2s; parallel needs ~delay
	// plus overhead. 900ms leaves room for a loaded machine
	// while still failing a sequential implementation.
	if elapsed > 900*time.Millisecond {
		t.Fatalf("parallel sources fetch took %v, expected under 900ms for %d x %v files", elapsed, n, delay)
	}
	if len(arts) != n {
		t.Fatalf("expected %d artifacts, got %d", n, len(arts))
	}
	for i := 0; i < n; i++ {
		art, ok := arts[fmt.Sprintf("com.example:lib%d:1.0", i)]
		if !ok {
			t.Fatalf("artifact com.example:lib%d:1.0 missing from parse result", i)
		}
		if art.SourcesJar == "" {
			t.Fatalf("artifact com.example:lib%d:1.0 has no SourcesJar after the fetch", i)
		}
		if _, err := os.Stat(art.SourcesJar); err != nil {
			t.Fatalf("artifact com.example:lib%d:1.0 sources jar %s missing: %v", i, art.SourcesJar, err)
		}
	}
	if hits.Load() != n {
		t.Fatalf("expected %d sources fetches, got %d", n, hits.Load())
	}
}

// A sources jar published NOWHERE is swallowed: the artifact
// stays, with no sources attached, and the parse still succeeds.
// (No timing assertion here: a 404 walks every configured
// repository in turn, including the four defaults, which is
// real-network time, not parse time.)
func TestParseGradleDepFileMissingSourcesSwallowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("AIXFY_HOME", t.TempDir())
	cfg := &config.Config{Repositories: []string{srv.URL}}
	dir := t.TempDir()
	depFile := filepath.Join(dir, "dependencies.txt")
	if err := os.WriteFile(depFile, []byte("com.example:lib0:1.0:jar>"+filepath.Join(dir, "lib0-1.0.jar")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	arts, err := parseGradleDepFile(depFile, resolver.ScopeCompile, cfg, false, false, services.NewDiscardingLogger())
	if err != nil {
		t.Fatalf("parseGradleDepFile returned error: %v", err)
	}
	if arts["com.example:lib0:1.0"].SourcesJar != "" {
		t.Fatalf("artifact with no published sources jar must have no SourcesJar, got %q", arts["com.example:lib0:1.0"].SourcesJar)
	}
}

// A sources jar already sitting next to the artifact file is
// attached without any network: no fetch, no tracker line, no
// server hit at all.
func TestParseGradleDepFileSourcesAlreadyCached(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("AIXFY_HOME", t.TempDir())
	cfg := &config.Config{Repositories: []string{srv.URL}}
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "lib0-1.0-sources.jar")
	if err := os.WriteFile(srcPath, []byte("fake-sources"), 0644); err != nil {
		t.Fatal(err)
	}
	depFile := filepath.Join(dir, "dependencies.txt")
	if err := os.WriteFile(depFile, []byte("com.example:lib0:1.0:jar>"+filepath.Join(dir, "lib0-1.0.jar")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	arts, err := parseGradleDepFile(depFile, resolver.ScopeCompile, cfg, false, false, services.NewDiscardingLogger())
	if err != nil {
		t.Fatalf("parseGradleDepFile returned error: %v", err)
	}
	art := arts["com.example:lib0:1.0"]
	if art.SourcesJar != srcPath {
		t.Fatalf("SourcesJar = %q, want the on-disk file %q", art.SourcesJar, srcPath)
	}
	if hits.Load() != 0 {
		t.Fatalf("on-disk sources jar caused %d server requests, want 0", hits.Load())
	}
}

// --no-sources skips the fetch entirely: nothing is downloaded
// and the server is never hit, even when the sources jar is
// missing from disk.
func TestParseGradleDepFileNoSourcesSkipsFetch(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("AIXFY_HOME", t.TempDir())
	cfg := &config.Config{Repositories: []string{srv.URL}}
	dir := t.TempDir()
	depFile := filepath.Join(dir, "dependencies.txt")
	if err := os.WriteFile(depFile, []byte("com.example:lib0:1.0:jar>"+filepath.Join(dir, "lib0-1.0.jar")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	arts, err := parseGradleDepFile(depFile, resolver.ScopeCompile, cfg, true, false, services.NewDiscardingLogger())
	if err != nil {
		t.Fatalf("parseGradleDepFile returned error: %v", err)
	}
	if arts["com.example:lib0:1.0"].SourcesJar != "" {
		t.Fatalf("--no-sources must leave SourcesJar empty, got %q", arts["com.example:lib0:1.0"].SourcesJar)
	}
	if hits.Load() != 0 {
		t.Fatalf("--no-sources caused %d server requests, want 0", hits.Load())
	}
}

// Two box keys sharing one g:a:v coordinate (the jar and the aar
// of the same artifact) share one sources path: fetch it once and
// attach the result to both entries.
func TestParseGradleDepFileSharedSourcesFetchedOnce(t *testing.T) {
	srcJar := make([]byte, 1024)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "-sources.jar") {
			hits.Add(1)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(srcJar)))
			w.Write(srcJar)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("AIXFY_HOME", t.TempDir())
	cfg := &config.Config{Repositories: []string{srv.URL}}
	dir := t.TempDir()
	depFile := filepath.Join(dir, "dependencies.txt")
	lines := "com.example:lib0:1.0:jar>" + filepath.Join(dir, "lib0-1.0.jar") + "\n" +
		"com.example:lib0:1.0:aar>" + filepath.Join(dir, "lib0-1.0.aar") + "\n"
	if err := os.WriteFile(depFile, []byte(lines), 0644); err != nil {
		t.Fatal(err)
	}

	arts, err := parseGradleDepFile(depFile, resolver.ScopeCompile, cfg, false, false, services.NewDiscardingLogger())
	if err != nil {
		t.Fatalf("parseGradleDepFile returned error: %v", err)
	}
	if len(arts) != 2 {
		t.Fatalf("expected 2 artifacts, got %d", len(arts))
	}
	jar := arts["com.example:lib0:1.0"]
	aar := arts["com.example:lib0:aar:1.0"]
	if jar.SourcesJar == "" || aar.SourcesJar == "" {
		t.Fatalf("both entries must get the shared sources jar, got jar=%q aar=%q", jar.SourcesJar, aar.SourcesJar)
	}
	if jar.SourcesJar != aar.SourcesJar {
		t.Fatalf("shared sources jar differs between entries: %q vs %q", jar.SourcesJar, aar.SourcesJar)
	}
	if hits.Load() != 1 {
		t.Fatalf("shared sources jar fetched %d times, want 1", hits.Load())
	}
}
