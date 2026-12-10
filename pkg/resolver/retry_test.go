package resolver

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// failingRepo is a Repository whose fetches always fail with a fixed
// error (or a 404-style miss when err is nil), so error-detail tests
// can check that every repo is named in the combined message.
type failingRepo struct {
	loc string
	err error
}

func (f *failingRepo) ID() string       { return "failing" }
func (f *failingRepo) Location() string { return f.loc }
func (f *failingRepo) FetchPom(coord ArtifactCoordinate) (*FetchResult, error) {
	return nil, f.err
}
func (f *failingRepo) FetchArtifact(coord ArtifactCoordinate, extension string) (*FetchResult, error) {
	return nil, f.err
}
func (f *failingRepo) ListVersions(groupId, artifactId string) ([]MavenVersion, error) {
	return nil, f.err
}
func (f *failingRepo) FetchRaw(path string) (*FetchResult, error) { return nil, f.err }
func (f *failingRepo) Close() error                               { return nil }

// A 429 followed by a 200 must succeed: the retry waits out the
// rate-limit window instead of failing the fetch.
func TestFetchRawRetries429ThenSucceeds(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Write([]byte("pom-bytes"))
	}))
	defer srv.Close()

	remote := NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))
	res, err := remote.FetchRaw("com/example/lib/1.0/lib-1.0.pom")
	if err != nil {
		t.Fatalf("429 then 200 must succeed, got err=%v", err)
	}
	if res == nil || string(res.Content) != "pom-bytes" {
		t.Fatalf("expected pom-bytes, got res=%v", res)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 requests, got %d", hits.Load())
	}
}

// A 404 is permanent: exactly one request, no retry, (nil, nil).
func TestFetchRaw404FailsImmediately(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	remote := NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))
	res, err := remote.FetchRaw("com/example/lib/1.0/lib-1.0.pom")
	if err != nil || res != nil {
		t.Fatalf("404 must return (nil, nil), got res=%v err=%v", res, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("404 must make exactly 1 request, got %d", hits.Load())
	}
}

// A persistent 500 must fail after the bounded attempts — no more,
// and the error must say how many attempts were made.
func TestFetchRawPersistent500FailsAfterMaxAttempts(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	remote := NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))
	_, err := remote.FetchRaw("com/example/lib/1.0/lib-1.0.pom")
	if err == nil {
		t.Fatal("persistent 500 must return an error")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Fatalf("error must name the 500 status, got %v", err)
	}
	if !strings.Contains(err.Error(), "after 3 attempts") {
		t.Fatalf("error must say 3 attempts were made, got %v", err)
	}
	if hits.Load() != maxFetchAttempts {
		t.Fatalf("expected %d requests, got %d", maxFetchAttempts, hits.Load())
	}
}

// A 403 is not transient: exactly one request, no retry.
func TestFetchRaw403NotRetried(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	remote := NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))
	_, err := remote.FetchRaw("com/example/lib/1.0/lib-1.0.pom")
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("403 must return a 403 error, got %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("403 must make exactly 1 request, got %d", hits.Load())
	}
}

// A 429 with Retry-After: 1 must wait (at least ~1s) before the
// retry, which then succeeds. The bound is deliberately loose
// (>= 800ms, not exact) — CI runners are slow.
func TestFetchRawRetryAfterHonored(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Write([]byte("pom-bytes"))
	}))
	defer srv.Close()

	remote := NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))
	start := time.Now()
	res, err := remote.FetchRaw("com/example/lib/1.0/lib-1.0.pom")
	elapsed := time.Since(start)
	if err != nil || res == nil || string(res.Content) != "pom-bytes" {
		t.Fatalf("429 with Retry-After then 200 must succeed, got res=%v err=%v", res, err)
	}
	if elapsed < 800*time.Millisecond {
		t.Fatalf("Retry-After: 1 must be honored (wait ~1s), elapsed only %v", elapsed)
	}
}

// Retry-After parsing: seconds form, HTTP-date form, garbage, and
// the cap on absurd values.
func TestParseRetryAfter(t *testing.T) {
	if got := parseRetryAfter("1"); got != time.Second {
		t.Errorf("parseRetryAfter(\"1\") = %v, want 1s", got)
	}
	if got := parseRetryAfter("0"); got != 0 {
		t.Errorf("parseRetryAfter(\"0\") = %v, want 0", got)
	}
	if got := parseRetryAfter("-5"); got != 0 {
		t.Errorf("parseRetryAfter(\"-5\") = %v, want 0", got)
	}
	if got := parseRetryAfter("garbage"); got != 0 {
		t.Errorf("parseRetryAfter(\"garbage\") = %v, want 0", got)
	}
	if got := parseRetryAfter(""); got != 0 {
		t.Errorf("parseRetryAfter(\"\") = %v, want 0", got)
	}
	if got := parseRetryAfter("3600"); got != maxRetryAfter {
		t.Errorf("parseRetryAfter(\"3600\") = %v, want the %v cap", got, maxRetryAfter)
	}
	future := time.Now().Add(10 * time.Second).UTC().Format(http.TimeFormat)
	if got := parseRetryAfter(future); got < 9*time.Second || got > 10*time.Second {
		t.Errorf("parseRetryAfter(HTTP-date +10s) = %v, want ~10s", got)
	}
	past := time.Now().Add(-time.Minute).UTC().Format(http.TimeFormat)
	if got := parseRetryAfter(past); got != 0 {
		t.Errorf("parseRetryAfter(past date) = %v, want 0", got)
	}
}

// Credentials in a repo URL must never reach an error message.
func TestSanitizeURLStripsCredentials(t *testing.T) {
	got := sanitizeURL("https://user:secret@repo.example.com/maven2/path")
	if strings.Contains(got, "secret") || strings.Contains(got, "user@") {
		t.Fatalf("sanitizeURL leaked credentials: %q", got)
	}
	if got != "https://repo.example.com/maven2/path" {
		t.Fatalf("sanitizeURL = %q, want https://repo.example.com/maven2/path", got)
	}
	if got := sanitizeURL("https://repo1.maven.org/maven2"); got != "https://repo1.maven.org/maven2" {
		t.Fatalf("sanitizeURL changed a clean URL: %q", got)
	}
}

// When every repo fails, the "unable to find POM" error must name
// each repo and its reason — local miss, 429, 404, refused — instead
// of the bare "in any repository".
func TestResolvePomChainErrorNamesEachRepo(t *testing.T) {
	ar := &ArtifactResolver{
		repos: []Repository{
			&failingRepo{loc: "https://repo1.maven.org/maven2", err: errors.New("HTTP error 429 resolving https://repo1.maven.org/maven2/com/example/missing/1.0/missing-1.0.pom (after 3 attempts)")},
			&failingRepo{loc: "https://dl.google.com/dl/android/maven2", err: nil},
			&failingRepo{loc: "https://repo.maven.apache.org/maven2", err: errors.New("connection refused")},
		},
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	_, err := ar.resolvePomAndParents("com.example:missing:1.0")
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	msg := err.Error()
	for _, want := range []string{
		"unable to find POM file for com.example:missing:1.0",
		"local: not found",
		"https://repo1.maven.org/maven2: HTTP error 429",
		"https://dl.google.com/dl/android/maven2: not found (404)",
		"https://repo.maven.apache.org/maven2: connection refused",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q must contain %q", msg, want)
		}
	}
}

// Same per-repo detail for artifact downloads (sibling of the POM
// error, previously only the last repo's error).
func TestDownloadArtifactErrorNamesEachRepo(t *testing.T) {
	ar := &ArtifactResolver{
		repos: []Repository{
			&failingRepo{loc: "https://repo1.maven.org/maven2", err: errors.New("HTTP error 429 resolving https://repo1.maven.org/maven2/x (after 3 attempts)")},
			&failingRepo{loc: "https://dl.google.com/dl/android/maven2", err: nil},
		},
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	_, err := ar.DownloadArtifact(Artifact{Coordinate: "com.example:missing:1.0", Packaging: "jar"})
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	msg := err.Error()
	for _, want := range []string{
		"unable to find artifact file for com.example:missing:1.0",
		"local: not found",
		"https://repo1.maven.org/maven2: HTTP error 429",
		"https://dl.google.com/dl/android/maven2: not found (404)",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q must contain %q", msg, want)
		}
	}
}

// The Google Maven Central mirror is a default repo, so a Central 429
// does not fail the build outright: the mirror serves the same POMs and
// jars, and the resolver falls back to it after the Central mirrors fail.
func TestDefaultReposIncludeGoogleCentralMirror(t *testing.T) {
	ar := NewArtifactResolver(nil)
	want := "https://maven-central.storage-download.googleapis.com/maven2"
	for _, repo := range ar.repos {
		if strings.TrimSuffix(repo.Location(), "/") == want {
			return
		}
	}
	t.Fatalf("default repos must include %s", want)
}

// A body that stops delivering bytes must fail fast with a stall
// error naming the file — not hang until the 30s client timeout —
// and must be retried exactly once: two GETs, then the loud error.
// (The guava -sources.jar stall on a phone froze the whole sync
// with only the "Still working" heartbeat to show for it.)
func TestFetchRawStallRetriesOnceThenFailsLoudly(t *testing.T) {
	old := fetchStallTimeout
	fetchStallTimeout = 300 * time.Millisecond
	t.Cleanup(func() { fetchStallTimeout = old })

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Length", "8192")
		w.WriteHeader(http.StatusOK)
		w.Write(make([]byte, 1024))
		w.(http.Flusher).Flush()
		// Then nothing: the body stalls mid-file, like the guava
		// -sources.jar on the phone.
		time.Sleep(3 * time.Second)
	}))
	defer srv.Close()

	remote := NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))
	start := time.Now()
	_, err := remote.FetchRaw("com/example/lib/1.0/lib-1.0-sources.jar")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("a stalled body must return an error")
	}
	if !IsDownloadStall(err) {
		t.Fatalf("error must be a download stall, got %v", err)
	}
	for _, want := range []string{"lib-1.0-sources.jar", "stalled"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("stall error %q must contain %q", err.Error(), want)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("a stall must be retried exactly once (2 GETs), got %d", hits.Load())
	}
	// Two stalls at ~300ms each, not two 30s client timeouts.
	if elapsed > 10*time.Second {
		t.Fatalf("stalled fetch took %v, want well under the 30s client timeout", elapsed)
	}
}

// A download that keeps delivering bytes — however slowly — is
// slow, not stalled: the watchdog measures zero-progress time,
// not total time, so it must complete.
func TestFetchRawSlowButMovingDownloadDoesNotStall(t *testing.T) {
	old := fetchStallTimeout
	fetchStallTimeout = 300 * time.Millisecond
	t.Cleanup(func() { fetchStallTimeout = old })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		w.WriteHeader(http.StatusOK)
		fl := w.(http.Flusher)
		for i := 0; i < 10; i++ {
			w.Write([]byte("x"))
			fl.Flush()
			time.Sleep(100 * time.Millisecond)
		}
	}))
	defer srv.Close()

	remote := NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))
	res, err := remote.FetchRaw("com/example/lib/1.0/lib-1.0.jar")
	if err != nil {
		t.Fatalf("a slow-but-moving download must succeed, got %v", err)
	}
	if res == nil || len(res.Content) != 10 {
		t.Fatalf("expected 10 bytes, got res=%v", res)
	}
}

// A stalled -sources.jar fetch must surface as a stall error naming
// the coordinate — not vanish into the generic "not found" text —
// and must NOT be recorded as "no sources published" (no marker).
func TestDownloadSourcesJarStallSurfacesLoudly(t *testing.T) {
	old := fetchStallTimeout
	fetchStallTimeout = 300 * time.Millisecond
	t.Cleanup(func() { fetchStallTimeout = old })

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Length", "8192")
		w.WriteHeader(http.StatusOK)
		w.Write(make([]byte, 1024))
		w.(http.Flusher).Flush()
		time.Sleep(3 * time.Second)
	}))
	defer srv.Close()

	local := NewLocalRepository(t.TempDir(), "local")
	ar := &ArtifactResolver{
		repos:              []Repository{NewRemoteRepository(srv.URL, "test", local)},
		localRepo:          local,
		alreadyResolved:    make(map[string]bool),
		fetchProgressPaths: make(map[string]string),
	}
	art := Artifact{Coordinate: "com.example:lib0:1.0", Packaging: "jar"}
	_, err := ar.DownloadSourcesJar(art)
	if err == nil {
		t.Fatal("a stalled sources fetch must return an error")
	}
	if !IsDownloadStall(err) {
		t.Fatalf("error must be a download stall, got %v", err)
	}
	for _, want := range []string{"com.example:lib0:1.0", "sources", "stalled"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("stall error %q must contain %q", err.Error(), want)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("a stall must be retried exactly once (2 GETs), got %d", hits.Load())
	}
	// A stall is not an absence: no missing-sources marker may be
	// recorded, or the next sync would never try again.
	if ar.SourcesJarKnownMissing(art) {
		t.Fatal("a stalled sources fetch must not record a missing-sources marker")
	}
}

// A 429 from the first repo must not fail resolution when a later repo
// serves the POM — this is the Google-mirror fallback that keeps the
// build green while Maven Central rate-limits the CI egress IP.
func TestResolvePomFallsBackAfter429(t *testing.T) {
	pom := []byte(`<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>demo</artifactId><version>1.0</version></project>`)
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer limited.Close()
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".pom") {
			w.Write(pom)
			return
		}
		http.NotFound(w, r)
	}))
	defer mirror.Close()

	local := NewLocalRepository(t.TempDir(), "local")
	ar := &ArtifactResolver{
		repos: []Repository{
			NewRemoteRepository(limited.URL, "central", local),
			NewRemoteRepository(mirror.URL, "mirror", local),
		},
		localRepo:       local,
		alreadyResolved: make(map[string]bool),
	}
	poms, err := ar.resolvePomAndParents("com.example:demo:1.0")
	if err != nil {
		t.Fatalf("resolve with a 429 first repo: %v", err)
	}
	if len(poms) != 1 {
		t.Fatalf("got %d POMs, want 1", len(poms))
	}
}
