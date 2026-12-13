package buildstate

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Review round 2026-12-13, item 4c/4e: one fingerprint-cache
// object per build (probes + both fingerprints + shrinker cache
// keys share the loaded object instead of re-parsing
// fingerprint-cache.json 4-6 times), and the remote license
// fetch overlaps the rest of the fingerprint instead of sitting
// serially in front of the skip decision.

func TestMemoSharesOneFingerprintCache(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	memo := &FingerprintMemo{}

	// A tool-version probe through the memo records into the
	// shared object and saves it (dirty-gated, as before).
	exe := filepath.Join(t.TempDir(), "faketool")
	if err := os.WriteFile(exe, []byte("fake"), 0755); err != nil {
		t.Fatal(err)
	}
	probes := 0
	probe := func() (string, bool) { probes++; return "faketool 1.2.3", true }
	if v, ok := memo.CachedProbe(fs, "tool-version:"+exe, exe, probe); !ok || v != "faketool 1.2.3" {
		t.Fatalf("CachedProbe = (%q, %v)", v, ok)
	}
	if v, ok := memo.CachedProbe(fs, "tool-version:"+exe, exe, probe); !ok || v != "faketool 1.2.3" || probes != 1 {
		t.Fatalf("second CachedProbe = (%q, %v) after %d probes, want cached", v, ok, probes)
	}

	// The fingerprint and the FileHashCache view use the SAME
	// loaded object the probe populated.
	if _, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7, Memo: memo}); err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	hc := memo.FileHashCache(fs)
	if hc.fc != memo.fc {
		t.Fatal("FileHashCache does not share the memo's cache object")
	}
	if _, ok := memo.fc.probe("tool-version:"+exe, exe); !ok {
		t.Fatal("probe entry lost across the shared object")
	}

	// Save semantics unchanged but not wasteful: a save with
	// nothing new does not rewrite the file (dirty cleared by
	// the save that wrote it).
	cacheFile := filepath.Join(SharedCacheDir(fs), "fingerprint-cache.json")
	if err := os.WriteFile(cacheFile, []byte("sentinel"), 0644); err != nil {
		t.Fatal(err)
	}
	memo.fc.save()
	data, err := os.ReadFile(cacheFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "sentinel" {
		t.Fatal("clean save rewrote fingerprint-cache.json")
	}
}

func TestPrefetchRemoteLicenseOverlapsAndRetries(t *testing.T) {
	var hits atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(250 * time.Millisecond)
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, "license text")
	}))
	defer srv.Close()

	memo := &FingerprintMemo{}
	// Prefetch starts the (failing) fetch in the background;
	// joining it reports the error, and the failure is not
	// kept — the next call retries, like the serial path.
	memo.PrefetchRemoteLicense(srv.URL)
	if _, err := memo.remoteLicense(srv.URL); err == nil {
		t.Fatal("failed license fetch reported success")
	}
	fail.Store(false)
	memo.PrefetchRemoteLicense(srv.URL)
	// While the retry runs, the caller does other work (the
	// fingerprint hashing); by join time it has landed.
	time.Sleep(400 * time.Millisecond)
	start := time.Now()
	data, err := memo.remoteLicense(srv.URL)
	if err != nil {
		t.Fatalf("remoteLicense after prefetch: %v", err)
	}
	if string(data) != "license text" {
		t.Fatalf("license = %q", data)
	}
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Fatalf("joining a prefetched license took %s — the fetch did not overlap", took)
	}
	// Success is kept for the memo's lifetime (one build).
	if _, err := memo.remoteLicense(srv.URL); err != nil {
		t.Fatal(err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("license fetched %d times, want 2 (one failure + one success)", got)
	}
	// A non-URL license never fetches.
	memo.PrefetchRemoteLicense("LICENSE.txt")
	if got := hits.Load(); got != 2 {
		t.Fatalf("local license triggered a fetch (%d hits)", got)
	}
}
