package resolver

// P2 fix-F repro tests (2026-11-21, T5 3d): verifyChecksums returned
// nil when NO checksum was published at all (all four fetches 404),
// so an artifact was accepted unverified without a word. The
// no-checksum case must still succeed (round-3 P1-6: many repos
// publish no checksums) but it must warn on stderr naming the path.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// captureStderr runs f with os.Stderr pointed at a pipe and returns
// everything f wrote there.
func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	f()
	w.Close()
	os.Stderr = old
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestFixF_NoChecksumWarns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// No checksum file is published: every checksum fetch 404s.
		http.NotFound(w, r)
	}))
	defer srv.Close()
	repo := NewRemoteRepository(srv.URL, "test", nil)
	path := "com/example/demo/1.0/demo-1.0.jar"
	out := captureStderr(t, func() {
		if err := repo.verifyChecksums(path, []byte("artifact")); err != nil {
			t.Fatalf("no checksum published must still succeed, got error: %v", err)
		}
	})
	if !strings.Contains(out, path) {
		t.Fatalf("expected a stderr warning naming %q, got %q", path, out)
	}
}

func TestFixF_PublishedChecksumStaysSilent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = w.Write([]byte(computeSHA256([]byte("artifact"))))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	repo := NewRemoteRepository(srv.URL, "test", nil)
	out := captureStderr(t, func() {
		if err := repo.verifyChecksums("com/example/demo/1.0/demo-1.0.jar", []byte("artifact")); err != nil {
			t.Fatalf("a matching published checksum must verify cleanly: %v", err)
		}
	})
	if out != "" {
		t.Fatalf("a verified artifact must not warn, got %q", out)
	}
}
