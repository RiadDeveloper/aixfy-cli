package resolver

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// The dependency store is named "dependencies", not "repository":
// "repository" was the old name (a Maven-ism that told a new user
// nothing), "deps" would collide with the project-local deps/ dir, and
// "cache" already means the CacheBox index dir. An old install's
// repository/ is moved once to dependencies/ so nothing is
// re-downloaded; both-existing prefers the new dir; a failed move
// keeps reading the old dir instead of starting empty.

func TestDependencyStorePathIsDependencies(t *testing.T) {
	parent := t.TempDir()
	if got := dependencyStorePath(parent); got != filepath.Join(parent, "dependencies") {
		t.Errorf("dependencyStorePath() = %q, want %q", got, filepath.Join(parent, "dependencies"))
	}
}

func TestDependencyStoreMigratesOldRepository(t *testing.T) {
	parent := t.TempDir()
	oldDir := filepath.Join(parent, "repository", "com", "example", "demo", "1.0")
	if err := os.MkdirAll(oldDir, 0755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(oldDir, "demo-1.0.jar")
	if err := os.WriteFile(marker, []byte("cached-jar"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := dependencyStorePath(parent); got != filepath.Join(parent, "dependencies") {
		t.Fatalf("dependencyStorePath() = %q, want %q", got, filepath.Join(parent, "dependencies"))
	}
	if _, err := os.Stat(filepath.Join(parent, "dependencies", "com", "example", "demo", "1.0", "demo-1.0.jar")); err != nil {
		t.Errorf("migrated jar missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "repository")); !os.IsNotExist(err) {
		t.Errorf("old repository/ still exists after migration")
	}
	// Second call is stable: the new dir now exists.
	if got := dependencyStorePath(parent); got != filepath.Join(parent, "dependencies") {
		t.Errorf("second dependencyStorePath() = %q, want %q", got, filepath.Join(parent, "dependencies"))
	}
}

func TestDependencyStorePrefersNewWhenBothExist(t *testing.T) {
	parent := t.TempDir()
	for _, name := range []string{"repository", "dependencies"} {
		if err := os.MkdirAll(filepath.Join(parent, name), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(parent, name, "marker.txt"), []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if got := dependencyStorePath(parent); got != filepath.Join(parent, "dependencies") {
		t.Errorf("dependencyStorePath() = %q, want %q", got, filepath.Join(parent, "dependencies"))
	}
	// The old dir is left alone — never clobber user data.
	if _, err := os.Stat(filepath.Join(parent, "repository", "marker.txt")); err != nil {
		t.Errorf("old repository/ marker missing: %v", err)
	}
}

func TestDependencyStoreOldPathIsNotADirectory(t *testing.T) {
	parent := t.TempDir()
	if err := os.WriteFile(filepath.Join(parent, "repository"), []byte("not a dir"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := dependencyStorePath(parent); got != filepath.Join(parent, "dependencies") {
		t.Errorf("dependencyStorePath() = %q, want %q", got, filepath.Join(parent, "dependencies"))
	}
}

// TestLocalRepositoryCacheReuseNoRedownload pins the reuse contract
// at the resolver level: a dependency fetched once is served from the
// local store on the next fetch with NO further download (the remote
// is gone by then), and a different version IS fetched while the old
// one stays cached. The end-to-end proof with real builds of both
// engines is in docs/INSTALL.md (cache proof, with proxy logs).
func TestLocalRepositoryCacheReuseNoRedownload(t *testing.T) {
	var jarHits atomic.Int32
	jarBytes := map[string][]byte{
		"/com/example/demo/1.0/demo-1.0.jar": []byte("demo-jar-v1"),
		"/com/example/demo/2.0/demo-2.0.jar": []byte("demo-jar-v2"),
	}
	pom := []byte(`<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>demo</artifactId><version>1.0</version></project>`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".jar") {
			jarHits.Add(1)
		}
		if b, ok := jarBytes[r.URL.Path]; ok {
			w.Write(b)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".pom") {
			w.Write(pom)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	local := NewLocalRepository(filepath.Join(t.TempDir(), "dependencies"), "local")
	remote := NewRemoteRepository(srv.URL, "test", local)

	v1, err := ParseArtifactCoordinate("com.example:demo:1.0")
	if err != nil {
		t.Fatal(err)
	}
	v2, err := ParseArtifactCoordinate("com.example:demo:2.0")
	if err != nil {
		t.Fatal(err)
	}

	// First fetch of v1 downloads it.
	res, err := remote.FetchArtifact(v1, "jar")
	if err != nil || res == nil {
		t.Fatalf("first fetch v1: res=%v err=%v", res, err)
	}
	if jarHits.Load() != 1 {
		t.Fatalf("first fetch v1 made %d jar requests, want 1", jarHits.Load())
	}

	// Second fetch of v1: the remote is shut down — a cache hit is
	// the only way this succeeds.
	srv.Close()
	res, err = remote.FetchArtifact(v1, "jar")
	if err != nil || res == nil {
		t.Fatalf("second fetch v1 (remote down): res=%v err=%v", res, err)
	}
	if !res.FromCache {
		t.Errorf("second fetch v1: FromCache=false, want the cached file")
	}
	if string(res.Content) != "demo-jar-v1" {
		t.Errorf("second fetch v1: content %q, want demo-jar-v1", string(res.Content))
	}
	if jarHits.Load() != 1 {
		t.Errorf("second fetch v1 made %d jar requests, want 1 (no re-download)", jarHits.Load())
	}

	// v2 still needs the network — but the server is down, so prove
	// the v2-download path separately with a fresh server, and that
	// v1 stays cached alongside it.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".jar") {
			jarHits.Add(1)
		}
		if b, ok := jarBytes[r.URL.Path]; ok {
			w.Write(b)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".pom") {
			w.Write(pom)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv2.Close()
	remote2 := NewRemoteRepository(srv2.URL, "test", local)
	res, err = remote2.FetchArtifact(v2, "jar")
	if err != nil || res == nil {
		t.Fatalf("first fetch v2: res=%v err=%v", res, err)
	}
	if jarHits.Load() != 2 {
		t.Fatalf("first fetch v2 made %d jar requests total, want 2", jarHits.Load())
	}
	if _, err := os.Stat(filepath.Join(local.RepositoryPath, "com", "example", "demo", "1.0", "demo-1.0.jar")); err != nil {
		t.Errorf("v1 evicted by the v2 fetch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(local.RepositoryPath, "com", "example", "demo", "2.0", "demo-2.0.jar")); err != nil {
		t.Errorf("v2 not cached after fetch: %v", err)
	}
}

// DefaultLocalRepository's fallback puts the store under
// AIXFY_HOME/dependencies when set. (The Android branch prefers
// AIXFY_ANDROID_HOME first — same rule as services.NewFileService
// — but that branch is GOOS-gated and cannot run in this test.)
func TestDefaultLocalRepositoryHonoursAixfyHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	t.Setenv("AIXFY_ANDROID_HOME", "")
	got := DefaultLocalRepository()
	if got.Location() != filepath.Join(home, "dependencies") {
		t.Errorf("DefaultLocalRepository().Location() = %q, want %q", got.Location(), filepath.Join(home, "dependencies"))
	}
}
