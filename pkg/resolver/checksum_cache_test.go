package resolver

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// Next round, item 5 (Xtend sync stall): a cold sync of xtend.lib
// sat silent for 30s+ on the phone while resolving, with only the
// task heartbeat to show for it. One cause was fetchWithCache: every
// fetched file cost up to 7 sequential round-trips — the file itself,
// up to 4 checksum probes in verifyChecksums, then 3 more fetches
// from a loop that cached all three checksum extensions whether or
// not they existed (two of them usually 404s it had just probed).
// The loop is gone: verifyChecksums now caches the one checksum it
// used, which is exactly the file a later cache hit verifies against
// (verifyCached tries the same extensions in the same order). A POM
// whose repo publishes only .sha1 must now cost 4 requests, not 7,
// and the .sha1 must land in the local cache so the next fetch is
// served from disk with no HTTP at all.
func TestFetchWithCacheCachesOnlyTheUsedChecksum(t *testing.T) {
	pom := []byte(`<project><modelVersion>4.0.0</modelVersion>` +
		`<groupId>com.example</groupId><artifactId>demo</artifactId>` +
		`<version>1.0</version></project>`)
	sha1 := computeSHA1(pom)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/com/example/demo/1.0/demo-1.0.pom":
			_, _ = w.Write(pom)
		case "/com/example/demo/1.0/demo-1.0.pom.sha1":
			_, _ = w.Write([]byte(sha1))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	localDir := t.TempDir()
	remote := NewRemoteRepository(srv.URL, "test", NewLocalRepository(localDir, "local"))
	defer remote.Close()

	coord, err := ParseArtifactCoordinate("com.example:demo:1.0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.FetchPom(coord); err != nil {
		t.Fatalf("FetchPom: %v", err)
	}
	// File + .sha256 (404) + .sha512 (404) + .sha1 (200). The old
	// loop added three more (.sha1, .sha256, .sha512) on top.
	if got := hits.Load(); got != 4 {
		t.Fatalf("FetchPom cost %d HTTP requests, want 4 (file + 3 checksum probes)", got)
	}
	// The used checksum was cached, so the next fetch is a local
	// hit: zero further requests, and the cached checksum file is
	// on disk next to the POM.
	if _, err := remote.FetchPom(coord); err != nil {
		t.Fatalf("second FetchPom: %v", err)
	}
	if got := hits.Load(); got != 4 {
		t.Fatalf("second FetchPom cost %d HTTP requests total, want 4 (served from cache)", got)
	}
	if _, err := os.Stat(filepath.Join(localDir, "com", "example", "demo", "1.0", "demo-1.0.pom.sha1")); err != nil {
		t.Fatalf("used checksum was not cached locally: %v", err)
	}
	if _, err := os.Stat(filepath.Join(localDir, "com", "example", "demo", "1.0", "demo-1.0.pom.sha256")); !os.IsNotExist(err) {
		t.Fatal("missing .sha256 was cached (or the stat misbehaved) — only the used checksum may be stored")
	}
}
