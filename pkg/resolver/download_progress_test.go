package resolver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Progress events must carry real byte counts: a chunked body
// (200 KB in 32 KB flushes, 150ms apart so the ~100ms throttle
// lets intermediate events through) reports growing downloaded
// values and a final event with downloaded == total == the
// Content-Length, for the exact path fetched.
func TestFetchProgressReportsBytes(t *testing.T) {
	body := make([]byte, 200*1024)
	for i := range body {
		body[i] = byte(i)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		w.WriteHeader(http.StatusOK)
		fl := w.(http.Flusher)
		for off := 0; off < len(body); off += 32 * 1024 {
			end := off + 32*1024
			if end > len(body) {
				end = len(body)
			}
			w.Write(body[off:end])
			fl.Flush()
			time.Sleep(150 * time.Millisecond)
		}
	}))
	defer srv.Close()

	var mu sync.Mutex
	var events [][3]int64 // (downloaded, total, path-seen-as-1)
	remote := NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))
	remote.OnFetchProgress = func(path string, downloaded, total int64) {
		mu.Lock()
		defer mu.Unlock()
		seen := int64(0)
		if path == "com/example/lib/1.0/lib-1.0.jar" {
			seen = 1
		}
		events = append(events, [3]int64{downloaded, total, seen})
	}
	res, err := remote.FetchRaw("com/example/lib/1.0/lib-1.0.jar")
	if err != nil {
		t.Fatalf("FetchRaw returned error: %v", err)
	}
	if res == nil || len(res.Content) != len(body) {
		t.Fatalf("expected %d bytes, got res=%v", len(body), res)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) == 0 {
		t.Fatal("no progress events fired for a 200 KB download")
	}
	last := events[len(events)-1]
	if last[0] != int64(len(body)) || last[1] != int64(len(body)) {
		t.Fatalf("final event must carry downloaded==total==%d, got %v", len(body), last)
	}
	for i := 1; i < len(events); i++ {
		if events[i][0] < events[i-1][0] {
			t.Fatalf("downloaded must never decrease: %v", events)
		}
	}
	for _, e := range events {
		if e[2] != 1 {
			t.Fatalf("progress event carried the wrong path: %v", events)
		}
	}
}

// The resolver translates fetch paths into coordinates: a real
// artifact download reports its coordinate + file name, while a
// POM fetch (same repo, path never registered) reports nothing —
// the progress listener only ever sees artifact files.
func TestDownloadProgressFiresForArtifactOnly(t *testing.T) {
	pom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version><packaging>jar</packaging></project>`
	jar := make([]byte, 64*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ".pom"):
			w.Write([]byte(pom))
		case strings.HasSuffix(r.URL.Path, ".jar"):
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(jar)))
			w.Write(jar)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// A fresh local store per run: the first run downloads the jar
	// into the store, and a second run against the same store would
	// hit the cache (no network fetch, no progress events) and
	// fail spuriously.
	t.Setenv("AIXFY_HOME", t.TempDir())
	ar := NewArtifactResolver([]string{srv.URL})
	var mu sync.Mutex
	var events []string
	ar.OnDownloadProgress = func(coord, fileName string, downloaded, total int64) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, fmt.Sprintf("%s|%s|%d|%d", coord, fileName, downloaded, total))
	}
	art := Artifact{Coordinate: "com.example:lib:1.0"}
	path, err := ar.DownloadArtifact(art)
	if err != nil {
		t.Fatalf("DownloadArtifact returned error: %v", err)
	}
	if path == "" {
		t.Fatal("DownloadArtifact returned an empty path")
	}
	mu.Lock()
	got := append([]string(nil), events...)
	events = nil
	mu.Unlock()
	if len(got) == 0 {
		t.Fatal("no progress events fired for the artifact download")
	}
	last := got[len(got)-1]
	if last != fmt.Sprintf("com.example:lib:1.0|lib-1.0.jar|%d|%d", len(jar), len(jar)) {
		t.Fatalf("final event must be the finished artifact download, got %q (all: %v)", last, got)
	}
	for _, e := range got {
		if !strings.HasPrefix(e, "com.example:lib:1.0|lib-1.0.jar|") {
			t.Fatalf("unexpected progress event: %q", e)
		}
	}

	// The same repo's POM fetch must stay silent: its path was
	// never registered as a download.
	coord, err := ParseArtifactCoordinate("com.example:lib:1.0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ar.repos[0].FetchPom(coord); err != nil {
		t.Fatalf("FetchPom returned error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 0 {
		t.Fatalf("POM fetch must not report progress, got %v", events)
	}
}

// IsCached is the sync's up-front probe: a present non-empty file
// counts, a missing or empty one does not.
func TestIsCachedProbe(t *testing.T) {
	localDir := t.TempDir()
	ar := &ArtifactResolver{
		localRepo:       NewLocalRepository(localDir, "local"),
		alreadyResolved: make(map[string]bool),
	}
	art := Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"}
	if ar.IsCached(art) {
		t.Fatal("missing file must not count as cached")
	}
	path, err := ar.ArtifactPath(art)
	if err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(localDir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte{}, 0644); err != nil {
		t.Fatal(err)
	}
	if ar.IsCached(art) {
		t.Fatal("empty file must not count as cached")
	}
	if err := os.WriteFile(full, []byte("jar-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if !ar.IsCached(art) {
		t.Fatal("present non-empty file must count as cached")
	}
	if got := ar.localRepo.Has("does/not/exist.jar"); got {
		t.Fatal("Has must be false for a missing path")
	}
}
