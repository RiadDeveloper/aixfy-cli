package commands

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDownloadFileSizeCap (C3-L6): `aixfy upgrade`'s archive
// download must be capped even when the length is unknown — a
// chunked response skips the Content-Length truncation check, so
// before the fix a hostile API base could fill the disk before the
// checksum ever ran. The cap is a var so the test can lower it
// without downloading gigabytes.
func TestDownloadFileSizeCap(t *testing.T) {
	origCap := maxArchiveDownloadBytes
	t.Cleanup(func() { maxArchiveDownloadBytes = origCap })

	u := &UpgradeCommand{}

	// A chunked body: the handler flushes mid-body, so Go sends no
	// Content-Length and the old truncation check never fires.
	chunked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			t.Error("test server cannot flush: chunked body not guaranteed")
			return
		}
		for i := 0; i < 4; i++ {
			_, _ = w.Write(bytes.Repeat([]byte("x"), 512))
			fl.Flush()
		}
	}))
	defer chunked.Close()

	// Under the default 2 GiB cap the 2 KiB chunked download
	// succeeds — the cap must not break legitimate downloads.
	dest := filepath.Join(t.TempDir(), "a.zip")
	if err := u.downloadFile(chunked.URL, dest, ""); err != nil {
		t.Fatalf("chunked download under the default cap failed: %v", err)
	}
	if got, err := os.ReadFile(dest); err != nil || len(got) != 2048 {
		t.Fatalf("downloaded file is %d bytes, want 2048 (err %v)", len(got), err)
	}

	// With the cap lowered below the body, the same chunked
	// download must fail loudly — and leave no partial file behind.
	maxArchiveDownloadBytes = 1024
	dest2 := filepath.Join(t.TempDir(), "b.zip")
	err := u.downloadFile(chunked.URL, dest2, "")
	if err == nil {
		t.Fatalf("chunked download over the cap succeeded, want a loud refusal")
	}
	if !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("oversize download error does not name the cap: %v", err)
	}
	if _, statErr := os.Stat(dest2); !os.IsNotExist(statErr) {
		t.Errorf("oversize download left %s behind", dest2)
	}

	// A small download still succeeds under the lowered cap.
	small := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("y"), 512))
	}))
	defer small.Close()
	dest3 := filepath.Join(t.TempDir(), "c.zip")
	if err := u.downloadFile(small.URL, dest3, ""); err != nil {
		t.Fatalf("small download under the lowered cap failed: %v", err)
	}
	if got, err := os.ReadFile(dest3); err != nil || len(got) != 512 {
		t.Fatalf("small downloaded file is %d bytes, want 512 (err %v)", len(got), err)
	}
}
