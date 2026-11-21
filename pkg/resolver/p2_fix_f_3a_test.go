package resolver

// P2 fix-F repro tests (2026-11-21, T5 3a):
// FetchRaw had no size limit: RemoteRepository.FetchRaw read the whole
// response body with io.ReadAll, so a hostile or broken server could
// OOM the process with an unbounded body (the 30s timeout alone does
// not bound the bytes at a fast rate). LocalRepository.FetchRaw read
// whole files the same way. Both must refuse content over the fetch
// limit instead of slurping it.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestFixF_FetchRawRemoteSizeLimit(t *testing.T) {
	old := maxFetchBytes
	maxFetchBytes = 1024
	defer func() { maxFetchBytes = old }()

	big := bytes.Repeat([]byte("x"), 2048)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(big)
	}))
	defer srv.Close()

	repo := NewRemoteRepository(srv.URL, "test", nil)
	if _, err := repo.FetchRaw("com/example/demo/1.0/demo-1.0.jar"); err == nil {
		t.Fatalf("a 2048-byte body with a 1024-byte fetch limit must fail, not be read whole")
	}
}

func TestFixF_FetchRawRemoteUnderLimitOK(t *testing.T) {
	old := maxFetchBytes
	maxFetchBytes = 1024
	defer func() { maxFetchBytes = old }()

	small := bytes.Repeat([]byte("x"), 512)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(small)
	}))
	defer srv.Close()

	repo := NewRemoteRepository(srv.URL, "test", nil)
	res, err := repo.FetchRaw("com/example/demo/1.0/demo-1.0.jar")
	if err != nil {
		t.Fatalf("a 512-byte body with a 1024-byte fetch limit must succeed: %v", err)
	}
	if res == nil || len(res.Content) != 512 {
		t.Fatalf("expected 512 bytes back, got %v", res)
	}
}

func TestFixF_FetchRawLocalSizeLimit(t *testing.T) {
	old := maxFetchBytes
	maxFetchBytes = 1024
	defer func() { maxFetchBytes = old }()

	dir := t.TempDir()
	rel := filepath.Join("com", "example", "demo", "1.0", "demo-1.0.jar")
	if err := os.MkdirAll(filepath.Join(dir, "com", "example", "demo", "1.0"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rel), bytes.Repeat([]byte("x"), 2048), 0644); err != nil {
		t.Fatal(err)
	}
	repo := NewLocalRepository(dir, "test")
	if _, err := repo.FetchRaw(rel); err == nil {
		t.Fatalf("a 2048-byte cached file with a 1024-byte fetch limit must fail, not be read whole")
	}
}
