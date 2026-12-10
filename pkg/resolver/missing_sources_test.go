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

// Item 9 (next round): a -sources.jar the repositories never
// publish must not be re-probed on every warm sync. A warm AdMob
// sync used to pay one round-trip per repository per artifact just
// to 404 again — ~200 round-trips, ~4s on a slow link, for zero
// downloads. The first 404 records a marker in the local store;
// later syncs trust it and make no request at all. A forced sync
// re-probes (and re-records), and snapshots never record one —
// their sources jar can appear with the next snapshot build.
func TestDownloadSourcesJarMissingIsRemembered(t *testing.T) {
	var srcHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "-sources.jar") {
			srcHits.Add(1)
		}
		// No -sources.jar is ever published here — nor any
		// metadata a snapshot lookup could use.
		http.NotFound(w, r)
	}))
	defer srv.Close()

	local := NewLocalRepository(t.TempDir(), "local")
	ar := &ArtifactResolver{
		repos:              []Repository{NewRemoteRepository(srv.URL, "test", local)},
		localRepo:          local,
		fetchProgressPaths: make(map[string]string),
		alreadyResolved:    make(map[string]bool),
		inProgress:         make(map[string]bool),
	}
	art := Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"}

	// First call: one probe, an error, and a marker on disk.
	if _, err := ar.DownloadSourcesJar(art); err == nil {
		t.Fatal("first DownloadSourcesJar must fail: the server publishes no sources jar")
	}
	if got := srcHits.Load(); got != 1 {
		t.Fatalf("first call cost %d sources requests, want 1", got)
	}
	marker := filepath.Join(local.RepositoryPath, "com/example/lib/1.0/lib-1.0-sources.jar.aixfy-missing")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("missing-sources marker %s not written: %v", marker, err)
	}
	if !ar.SourcesJarKnownMissing(art) {
		t.Fatal("SourcesJarKnownMissing must be true after the 404 was recorded")
	}

	// Second call: no HTTP at all — the marker answers instead.
	if path, err := ar.DownloadSourcesJar(art); err != nil || path != "" {
		t.Fatalf("second DownloadSourcesJar = (%q, %v), want (\"\", nil): the marker must skip the probe", path, err)
	}
	if got := srcHits.Load(); got != 1 {
		t.Fatalf("second call cost %d sources requests, want still 1 (no re-probe)", got)
	}

	// A forced sync re-probes — and re-records the absence.
	ar.IgnoreMissingSourcesMarkers = true
	if ar.SourcesJarKnownMissing(art) {
		t.Fatal("SourcesJarKnownMissing must be false on a forced sync")
	}
	if _, err := ar.DownloadSourcesJar(art); err == nil {
		t.Fatal("forced DownloadSourcesJar must fail again: the server still publishes no sources jar")
	}
	if got := srcHits.Load(); got != 2 {
		t.Fatalf("forced call cost %d sources requests, want 2 (one re-probe)", got)
	}
	ar.IgnoreMissingSourcesMarkers = false
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("marker %s not re-recorded after the forced re-probe: %v", marker, err)
	}

	// A snapshot coordinate never records a marker: its sources
	// jar can appear with the next snapshot build.
	snap := Artifact{Coordinate: "com.example:lib:1.0-SNAPSHOT", Packaging: "jar"}
	if _, err := ar.DownloadSourcesJar(snap); err == nil {
		t.Fatal("snapshot DownloadSourcesJar must fail: the server publishes no sources jar")
	}
	snapMarker := filepath.Join(local.RepositoryPath, "com/example/lib/1.0-SNAPSHOT/lib-1.0-SNAPSHOT-sources.jar.aixfy-missing")
	if _, err := os.Stat(snapMarker); !os.IsNotExist(err) {
		t.Fatalf("snapshot marker %s must not exist, stat returned %v", snapMarker, err)
	}
	if ar.SourcesJarKnownMissing(snap) {
		t.Fatal("SourcesJarKnownMissing must be false for a snapshot coordinate")
	}
}

// A sources jar that appears after the absence was recorded —
// published between syncs — is fetched by a forced sync, and the
// stale marker is dropped, so the next plain sync serves the jar
// from the store instead of skipping a fetch it already made.
func TestDownloadSourcesJarStaleMarkerCleared(t *testing.T) {
	jar := []byte("fake-sources-jar")
	var published atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "-sources.jar") && published.Load() {
			w.Write(jar)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	local := NewLocalRepository(t.TempDir(), "local")
	ar := &ArtifactResolver{
		repos:              []Repository{NewRemoteRepository(srv.URL, "test", local)},
		localRepo:          local,
		fetchProgressPaths: make(map[string]string),
		alreadyResolved:    make(map[string]bool),
		inProgress:         make(map[string]bool),
	}
	art := Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"}

	if _, err := ar.DownloadSourcesJar(art); err == nil {
		t.Fatal("first DownloadSourcesJar must fail while the sources jar is unpublished")
	}
	marker := filepath.Join(local.RepositoryPath, "com/example/lib/1.0/lib-1.0-sources.jar.aixfy-missing")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("precondition: marker %s not written: %v", marker, err)
	}

	published.Store(true)
	ar.IgnoreMissingSourcesMarkers = true
	path, err := ar.DownloadSourcesJar(art)
	if err != nil {
		t.Fatalf("forced DownloadSourcesJar with the jar now published returned error: %v", err)
	}
	if path == "" {
		t.Fatal("forced DownloadSourcesJar must return the cached path once the jar exists")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("stale marker %s must be removed once the jar is fetched, stat returned %v", marker, err)
	}
	if ar.SourcesJarKnownMissing(art) {
		t.Fatal("SourcesJarKnownMissing must be false once the jar exists")
	}
}
