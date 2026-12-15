package resolver

import (
	"crypto/sha1"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// The bundled Xtend runtime (compilers/xtend-runtime) is a second
// local cache: a fresh install's empty-Xtend build must download
// zero files. These tests pin that shape with a fixture bundled
// dir, a 404 remote (so any network attempt is visible as a hit
// count), and an empty local store.

// writeBundledArtifact writes a jar + pom + .sha1 sidecars for one
// coordinate into a Maven-layout dir, like the real bundled tree.
func writeBundledArtifact(t *testing.T, dir, group, artifact, version, jarBytes, pomBytes string) {
	t.Helper()
	rel := filepath.Join(strings.ReplaceAll(group, ".", string(os.PathSeparator)), artifact, version)
	if err := os.MkdirAll(filepath.Join(dir, rel), 0o755); err != nil {
		t.Fatal(err)
	}
	jarName := artifact + "-" + version + ".jar"
	pomName := artifact + "-" + version + ".pom"
	if err := os.WriteFile(filepath.Join(dir, rel, jarName), []byte(jarBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rel, pomName), []byte(pomBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{jarName, pomName} {
		sum := sha1.Sum([]byte(map[string]string{jarName: jarBytes, pomName: pomBytes}[name]))
		if err := os.WriteFile(filepath.Join(dir, rel, name+".sha1"), []byte(fmt.Sprintf("%x\n", sum)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func bundledTestPom(group, artifact, version string) string {
	return fmt.Sprintf(`<project><modelVersion>4.0.0</modelVersion><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version></project>`, group, artifact, version)
}

// newBundledTestResolver builds a resolver with an empty local store,
// a fixture bundled dir, and a single remote that 404s everything
// (counted), so a test fails loudly if the resolver ever touches the
// network for a bundled coordinate.
func newBundledTestResolver(t *testing.T, bundledDir string) (*ArtifactResolver, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	ar := &ArtifactResolver{
		repos:           []Repository{NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))},
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
		inProgress:      make(map[string]bool),
	}
	ar.SetBundledRepository(bundledDir)
	return ar, &hits
}

func TestBundledRepoServesJarWithoutNetwork(t *testing.T) {
	bundled := t.TempDir()
	writeBundledArtifact(t, bundled, "com.example", "lib", "1.0", "fake-jar-bytes", bundledTestPom("com.example", "lib", "1.0"))
	ar, hits := newBundledTestResolver(t, bundled)

	art := Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"}
	if !ar.IsCached(art) {
		t.Fatal("bundled artifact must count as cached")
	}
	downloads := 0
	ar.OnDownload = func(string) { downloads++ }
	got, err := ar.DownloadArtifact(art)
	if err != nil {
		t.Fatalf("DownloadArtifact(bundled): %v", err)
	}
	if !strings.HasPrefix(got, bundled) {
		t.Fatalf("expected a path under the bundled dir, got %q", got)
	}
	if hits.Load() != 0 {
		t.Fatalf("bundled hit must not touch the network, got %d remote requests", hits.Load())
	}
	if downloads != 0 {
		t.Fatalf("bundled hit must not fire OnDownload, got %d", downloads)
	}
	if data, err := os.ReadFile(got); err != nil || string(data) != "fake-jar-bytes" {
		t.Fatalf("bundled jar bytes: data=%q err=%v", data, err)
	}
}

func TestBundledRepoServesPomWithoutNetwork(t *testing.T) {
	bundled := t.TempDir()
	writeBundledArtifact(t, bundled, "com.example", "lib", "1.0", "fake-jar-bytes", bundledTestPom("com.example", "lib", "1.0"))
	ar, hits := newBundledTestResolver(t, bundled)

	resolved, err := ar.ResolveArtifact("com.example:lib:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("ResolveArtifact(bundled POM): %v", err)
	}
	if len(resolved) != 1 || resolved[0].Coordinate != "com.example:lib:1.0" {
		t.Fatalf("expected one resolved artifact, got %v", resolved)
	}
	if hits.Load() != 0 {
		t.Fatalf("bundled POM must resolve without the network, got %d remote requests", hits.Load())
	}
}

func TestBundledRepoVersionOverrideFallsThrough(t *testing.T) {
	bundled := t.TempDir()
	writeBundledArtifact(t, bundled, "com.example", "lib", "1.0", "fake-jar-bytes", bundledTestPom("com.example", "lib", "1.0"))
	ar, hits := newBundledTestResolver(t, bundled)

	art := Artifact{Coordinate: "com.example:lib:2.0", Packaging: "jar"}
	if ar.IsCached(art) {
		t.Fatal("another version must not count as cached")
	}
	if _, err := ar.DownloadArtifact(art); err == nil {
		t.Fatal("another version must fail (remote 404s), not serve the bundled 1.0 jar")
	}
	if hits.Load() == 0 {
		t.Fatal("another version must reach the remotes")
	}
}

func TestBundledRepoChecksumFailureFallsThrough(t *testing.T) {
	bundled := t.TempDir()
	writeBundledArtifact(t, bundled, "com.example", "lib", "1.0", "fake-jar-bytes", bundledTestPom("com.example", "lib", "1.0"))
	// Corrupt the jar after writing its sidecar: the bundled hit
	// must be discarded and the remotes tried, not served corrupt.
	jarPath := filepath.Join(bundled, "com", "example", "lib", "1.0", "lib-1.0.jar")
	if err := os.WriteFile(jarPath, []byte("corrupted-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	ar, hits := newBundledTestResolver(t, bundled)

	art := Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"}
	if _, err := ar.DownloadArtifact(art); err == nil {
		t.Fatal("corrupt bundled jar must fail (remote 404s), not be served")
	}
	if hits.Load() == 0 {
		t.Fatal("corrupt bundled jar must fall through to the remotes")
	}
}

func TestSetBundledRepositoryRejectsMissingDir(t *testing.T) {
	ar := &ArtifactResolver{localRepo: NewLocalRepository(t.TempDir(), "local")}
	ar.SetBundledRepository(filepath.Join(t.TempDir(), "does-not-exist"))
	if len(ar.bundledRepos) != 0 {
		t.Fatal("missing bundled dir must leave bundledRepos empty")
	}
	ar.SetBundledRepository("")
	if len(ar.bundledRepos) != 0 {
		t.Fatal("empty bundled dir must leave bundledRepos empty")
	}
	// AddBundledRepository appends: the install tree carries two
	// bundled closures (xtend-runtime, kotlin-runtime).
	ar.AddBundledRepository(t.TempDir())
	ar.AddBundledRepository(t.TempDir())
	ar.AddBundledRepository(filepath.Join(t.TempDir(), "does-not-exist"))
	if len(ar.bundledRepos) != 2 {
		t.Fatalf("two existing bundled dirs must append, got %d", len(ar.bundledRepos))
	}
}

func TestBundledXtendRuntimeDirProbe(t *testing.T) {
	home := t.TempDir()
	store := filepath.Join(home, "dependencies")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := bundledRuntimeDir(store, "xtend-runtime"); got != "" {
		t.Fatalf("no bundled dir yet, got %q", got)
	}
	bundled := filepath.Join(home, "compilers", "xtend-runtime")
	if err := os.MkdirAll(bundled, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := bundledRuntimeDir(store, "xtend-runtime"); got != bundled {
		t.Fatalf("expected %q, got %q", bundled, got)
	}
	// Old layout: lib/compilers/xtend-runtime.
	home2 := t.TempDir()
	store2 := filepath.Join(home2, "repository")
	if err := os.MkdirAll(store2, 0o755); err != nil {
		t.Fatal(err)
	}
	oldBundled := filepath.Join(home2, "lib", "compilers", "xtend-runtime")
	if err := os.MkdirAll(oldBundled, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := bundledRuntimeDir(store2, "xtend-runtime"); got != oldBundled {
		t.Fatalf("expected old-layout %q, got %q", oldBundled, got)
	}
}
