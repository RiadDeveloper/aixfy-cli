package resolver

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func hardeningResolver(srvURL string, local *LocalRepository) *ArtifactResolver {
	return &ArtifactResolver{
		repos:              []Repository{NewRemoteRepository(srvURL, "test", local)},
		localRepo:          local,
		fetchProgressPaths: make(map[string]string),
		alreadyResolved:    make(map[string]bool),
		inProgress:         make(map[string]bool),
	}
}

// A slow-drip body (bytes keep flowing, total time well past
// any fixed cap) must survive: there is no total client
// timeout, only the no-byte stall watchdog.
func TestFetchSlowDripSurvives(t *testing.T) {
	old := fetchStallTimeout
	fetchStallTimeout = 400 * time.Millisecond
	t.Cleanup(func() { fetchStallTimeout = old })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl := w.(http.Flusher)
		for i := 0; i < 12; i++ {
			fmt.Fprint(w, "x")
			fl.Flush()
			time.Sleep(80 * time.Millisecond)
		}
	}))
	defer srv.Close()

	repo := NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))
	if repo.client.Timeout != 0 {
		t.Fatalf("client.Timeout = %v, want 0 (no total-request cap)", repo.client.Timeout)
	}
	start := time.Now()
	res, err := repo.FetchRaw("com/example/lib/1.0/lib-1.0.jar")
	if err != nil {
		t.Fatalf("slow-drip fetch failed: %v", err)
	}
	if len(res.Content) != 12 {
		t.Fatalf("got %d bytes, want 12", len(res.Content))
	}
	if time.Since(start) < 900*time.Millisecond {
		t.Fatalf("fetch finished in %v; the drip did not happen", time.Since(start))
	}
}

// A body that stops delivering aborts at the stall watchdog,
// retries once on the same repo, then surfaces a stall error.
func TestFetchStallAbortsAndRetriesOnce(t *testing.T) {
	old := fetchStallTimeout
	fetchStallTimeout = 300 * time.Millisecond
	t.Cleanup(func() { fetchStallTimeout = old })

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fl := w.(http.Flusher)
		fmt.Fprint(w, "x")
		fl.Flush()
		// Hold the connection open without sending: the
		// watchdog must abort the read. The handler returns
		// when the client goes away.
		<-r.Context().Done()
	}))
	defer srv.Close()

	repo := NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))
	repo.OnWarn = func(string) {}
	_, err := repo.FetchRaw("com/example/lib/1.0/lib-1.0.jar")
	if !IsDownloadStall(err) {
		t.Fatalf("err = %v, want a download stall", err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("server saw %d requests, want 2 (initial + one same-repo retry)", got)
	}
}

// The checksum algorithm a repo publishes is memoised: the
// second verified fetch probes .sha1 first and never pays the
// .sha256/.sha512 404 probes again.
func TestVerifyChecksumsMemoisesAlgorithm(t *testing.T) {
	jar := []byte("fake-jar")
	sum := sha1.Sum(jar)
	var sha256Hits, sha512Hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ".sha256"):
			sha256Hits.Add(1)
			http.NotFound(w, r)
		case strings.HasSuffix(r.URL.Path, ".sha512"):
			sha512Hits.Add(1)
			http.NotFound(w, r)
		case strings.HasSuffix(r.URL.Path, ".sha1"):
			fmt.Fprint(w, hex.EncodeToString(sum[:]))
		case strings.HasSuffix(r.URL.Path, ".jar"):
			w.Write(jar)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	local := NewLocalRepository(t.TempDir(), "local")
	repo := NewRemoteRepository(srv.URL, "test", local)
	for _, path := range []string{"com/example/a/1.0/a-1.0.jar", "com/example/b/1.0/b-1.0.jar"} {
		if _, err := repo.fetchWithCache(path, true); err != nil {
			t.Fatalf("fetchWithCache(%s): %v", path, err)
		}
	}
	if sha256Hits.Load() != 1 || sha512Hits.Load() != 1 {
		t.Fatalf("checksum probes sha256=%d sha512=%d, want 1 each (memoised after the first file)", sha256Hits.Load(), sha512Hits.Load())
	}
}

// Sources jars take the checksum-verified path: a mismatch is
// refused and nothing is saved; a match lands in the store.
func TestDownloadSourcesJarChecksumVerified(t *testing.T) {
	jar := []byte("fake-sources")
	good := sha1.Sum(jar)
	var serveBad atomic.Bool
	serveBad.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "-sources.jar.sha1"):
			if serveBad.Load() {
				fmt.Fprint(w, strings.Repeat("0", 40))
			} else {
				fmt.Fprint(w, hex.EncodeToString(good[:]))
			}
		case strings.HasSuffix(r.URL.Path, "-sources.jar"):
			w.Write(jar)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	local := NewLocalRepository(t.TempDir(), "local")
	ar := hardeningResolver(srv.URL, local)
	art := Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"}
	if _, err := ar.DownloadSourcesJar(art); err == nil {
		t.Fatal("sources jar with a bad checksum must be refused")
	}
	saved := filepath.Join(local.RepositoryPath, "com/example/lib/1.0/lib-1.0-sources.jar")
	if _, err := os.Stat(saved); !os.IsNotExist(err) {
		t.Fatalf("checksum-failed sources jar was saved at %s", saved)
	}
	serveBad.Store(false)
	path, err := ar.DownloadSourcesJar(art)
	if err != nil || path == "" {
		t.Fatalf("verified sources jar: path=%q err=%v", path, err)
	}
}

// A missing-sources marker recorded against one repository set
// does not suppress probing a different set (a custom repo
// added later may publish the jar).
func TestMissingSourcesMarkerKeyedByRepoSet(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	defer other.Close()

	local := NewLocalRepository(t.TempDir(), "local")
	art := Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"}
	ar := hardeningResolver(srv.URL, local)
	if _, err := ar.DownloadSourcesJar(art); err == nil {
		t.Fatal("first probe must fail (nothing published)")
	}
	if !ar.SourcesJarKnownMissing(art) {
		t.Fatal("marker must be trusted for the same repo set")
	}
	ar2 := hardeningResolver(other.URL, local)
	if ar2.SourcesJarKnownMissing(art) {
		t.Fatal("marker recorded against another repo set must not be trusted")
	}
	before := hits.Load()
	if _, err := ar2.DownloadSourcesJar(art); err == nil {
		t.Fatal("re-probe against the new repo set must fail (still nothing published)")
	}
	if hits.Load() == before {
		t.Fatal("re-probe made no request: the stale marker suppressed it")
	}
	if !ar2.SourcesJarKnownMissing(art) {
		t.Fatal("marker must be re-recorded against the new repo set")
	}
}

// Bundled artifacts never fetch sources.
func TestDownloadSourcesJarBundledSkipped(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	bundledDir := t.TempDir()
	jarPath := filepath.Join(bundledDir, "com/example/lib/1.0/lib-1.0.jar")
	if err := os.MkdirAll(filepath.Dir(jarPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jarPath, []byte("bundled"), 0644); err != nil {
		t.Fatal(err)
	}
	local := NewLocalRepository(t.TempDir(), "local")
	ar := hardeningResolver(srv.URL, local)
	ar.SetBundledRepository(bundledDir)
	art := Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"}
	if !ar.IsBundledArtifact(art) {
		t.Fatal("IsBundledArtifact must see the bundled jar")
	}
	path, err := ar.DownloadSourcesJar(art)
	if err != nil || path != "" {
		t.Fatalf("bundled sources = (%q, %v), want (\"\", nil) skip", path, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("bundled sources made %d requests, want 0", hits.Load())
	}
}

// CacheBox: a JSON-null file loads as an empty box (no nil-map
// panic on Put), and the lock token keeps one handle's release
// from deleting another holder's lock.
func TestCacheBoxNullJSONAndLockToken(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "box.json"), []byte("null"), 0644); err != nil {
		t.Fatal(err)
	}
	box, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if err := box.Put("com.example:lib:1.0", Artifact{Coordinate: "com.example:lib:1.0"}); err != nil {
		t.Fatalf("Put after null-JSON load: %v", err)
	}

	release := box.acquireLock()
	// Another holder steals/replaces the lock: our release must
	// not delete theirs.
	if err := os.WriteFile(box.lockPath(), []byte("other-token"), 0644); err != nil {
		t.Fatal(err)
	}
	release()
	data, err := os.ReadFile(box.lockPath())
	if err != nil || string(data) != "other-token" {
		t.Fatalf("release deleted another holder's lock: data=%q err=%v", data, err)
	}
	// A stale lock is stolen (rename) and the new lock releases.
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(box.lockPath(), old, old); err != nil {
		t.Fatal(err)
	}
	release2 := box.acquireLock()
	release2()
	if _, err := os.Stat(box.lockPath()); !os.IsNotExist(err) {
		t.Fatalf("own lock not removed on release: %v", err)
	}
}
