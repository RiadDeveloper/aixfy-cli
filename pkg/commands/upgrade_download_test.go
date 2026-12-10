package commands

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/services"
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

// A large archive download shows the process and how long it took:
// one throttled live line while it reads, then a finish line with
// the size and the time. Before this, `aixfy upgrade` printed one
// "Downloading ..." line and then nothing for a ~350 MB archive.
func TestDownloadFileShowsProgressAndTime(t *testing.T) {
	u := &UpgradeCommand{lgr: services.NewLogger()}

	// A slow body with a known length: 4 chunks, ~300ms apart, so
	// the live line has time to render more than once.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			t.Error("test server cannot flush")
			return
		}
		const total = 4 * 256 * 1024
		w.Header().Set("Content-Length", "1048576")
		for i := 0; i < 4; i++ {
			_, _ = w.Write(bytes.Repeat([]byte("z"), 256*1024))
			fl.Flush()
			time.Sleep(300 * time.Millisecond)
		}
	}))
	defer slow.Close()

	dest := filepath.Join(t.TempDir(), "dl.zip")
	out := captureBuildStdout(t, func() {
		if err := u.downloadFile(slow.URL, dest, ""); err != nil {
			t.Fatalf("slow download failed: %v", err)
		}
	})
	if got, err := os.ReadFile(dest); err != nil || len(got) != 1048576 {
		t.Fatalf("downloaded file is %d bytes, want 1048576 (err %v)", len(got), err)
	}
	if !strings.Contains(out, "Downloading dl.zip") {
		t.Fatalf("no live progress line in output:\n%s", out)
	}
	if !strings.Contains(out, "Downloaded dl.zip (1.00 MB) in ") {
		t.Fatalf("no finish line with size and time in output:\n%s", out)
	}
}

// A failed download prints progress while it reads but never a
// finish line: "Downloaded ..." must mean the file actually landed.
func TestDownloadFileNoFinishLineOnFailure(t *testing.T) {
	origCap := maxArchiveDownloadBytes
	t.Cleanup(func() { maxArchiveDownloadBytes = origCap })
	maxArchiveDownloadBytes = 1024

	u := &UpgradeCommand{lgr: services.NewLogger()}
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("z"), 4096))
	}))
	defer big.Close()

	dest := filepath.Join(t.TempDir(), "big.zip")
	out := captureBuildStdout(t, func() {
		if err := u.downloadFile(big.URL, dest, ""); err == nil {
			t.Fatal("over-cap download succeeded, want a loud refusal")
		}
	})
	if strings.Contains(out, "Downloaded big.zip") {
		t.Fatalf("finish line printed for a failed download:\n%s", out)
	}
}
