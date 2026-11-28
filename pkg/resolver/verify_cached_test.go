package resolver

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// D-IMP-2: verifyCached must check .sha256 before .sha1 (stronger
// hash first). A jar whose .sha1 matches but whose .sha256 does not
// is tampered as far as the stronger hash is concerned — the old
// order returned nil on the .sha1 match and never looked at .sha256.
func TestVerifyCachedPrefersSHA256(t *testing.T) {
	content := []byte("fake jar bytes for checksum order test")
	dir := t.TempDir()
	repo := NewLocalRepository(dir, "test")
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// Matching .sha1 + WRONG .sha256: must fail on the .sha256.
	write("demo-1.0.jar.sha1", computeSHA1(content))
	write("demo-1.0.jar.sha256", strings.Repeat("0", 64))
	if err := repo.verifyCached("demo-1.0.jar", content); err == nil {
		t.Fatalf("verifyCached accepted content whose .sha256 mismatches (only .sha1 matched)")
	} else if !strings.Contains(err.Error(), ".sha256") {
		t.Fatalf("verifyCached error should name .sha256, got: %v", err)
	}

	// Both checksums correct: still resolves.
	write("demo-1.0.jar.sha256", computeSHA256(content))
	if err := repo.verifyCached("demo-1.0.jar", content); err != nil {
		t.Fatalf("verifyCached rejected content with both checksums correct: %v", err)
	}

	// .sha256 only, correct: resolves (sha1 absent is fine).
	if err := os.Remove(filepath.Join(dir, "demo-1.0.jar.sha1")); err != nil {
		t.Fatal(err)
	}
	if err := repo.verifyCached("demo-1.0.jar", content); err != nil {
		t.Fatalf("verifyCached rejected content with only a correct .sha256: %v", err)
	}

	// Tampered content against a correct .sha256: refused.
	if err := repo.verifyCached("demo-1.0.jar", []byte("tampered")); err == nil {
		t.Fatalf("verifyCached accepted tampered content against a correct .sha256")
	}

	// No checksum files at all: nothing to verify against, resolves.
	if err := os.Remove(filepath.Join(dir, "demo-1.0.jar.sha256")); err != nil {
		t.Fatal(err)
	}
	if err := repo.verifyCached("demo-1.0.jar", content); err != nil {
		t.Fatalf("verifyCached rejected content with no checksum files: %v", err)
	}
}

// FIMP-7: .sha512 sidecars must be verified from cache too, not just
// on download. An artifact whose repo publishes only .sha512 used to
// be verified once and then trusted blindly from cache (no sidecar
// on disk). verifyCached now checks .sha512 after .sha256, before
// .sha1.
func TestVerifyCachedChecksSHA512(t *testing.T) {
	content := []byte("fake jar bytes for sha512 cache test")
	dir := t.TempDir()
	repo := NewLocalRepository(dir, "test")
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// .sha512 only, correct: resolves.
	write("demo-1.0.jar.sha512", computeSHA512(content))
	if err := repo.verifyCached("demo-1.0.jar", content); err != nil {
		t.Fatalf("verifyCached rejected content with a correct .sha512: %v", err)
	}

	// .sha512 only, wrong: must fail naming .sha512.
	write("demo-1.0.jar.sha512", strings.Repeat("0", 128))
	if err := repo.verifyCached("demo-1.0.jar", content); err == nil {
		t.Fatalf("verifyCached accepted content whose .sha512 mismatches")
	} else if !strings.Contains(err.Error(), ".sha512") {
		t.Fatalf("verifyCached error should name .sha512, got: %v", err)
	}

	// Tampered content against a correct .sha512: refused.
	write("demo-1.0.jar.sha512", computeSHA512(content))
	if err := repo.verifyCached("demo-1.0.jar", []byte("tampered")); err == nil {
		t.Fatalf("verifyCached accepted tampered content against a correct .sha512")
	}

	// Wrong .sha256 + correct .sha512: the stronger hash still wins.
	write("demo-1.0.jar.sha256", strings.Repeat("0", 64))
	if err := repo.verifyCached("demo-1.0.jar", content); err == nil {
		t.Fatalf("verifyCached accepted content whose .sha256 mismatches (only .sha512 matched)")
	} else if !strings.Contains(err.Error(), ".sha256") {
		t.Fatalf("verifyCached error should name .sha256, got: %v", err)
	}
}

// FIMP-7 (fetch half): a repo publishing only a .sha512 sidecar must
// have that sidecar cached next to the artifact, so the next cache
// hit is verified instead of trusted blindly. The server publishes
// no .sha256/.sha1 at all; after the first fetch the cached jar is
// tampered with, and the second fetch must notice (via the cached
// .sha512) and re-download the good bytes.
func TestFetchWithCacheCachesSHA512Sidecar(t *testing.T) {
	content := []byte("fake jar bytes for sha512 fetch test")
	path := "com/example/demo/1.0/demo-1.0.jar"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + path:
			_, _ = w.Write(content)
		case "/" + path + ".sha512":
			_, _ = w.Write([]byte(computeSHA512(content)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	remote := NewRemoteRepository(srv.URL, "test", NewLocalRepository(cacheDir, "local"))
	defer remote.Close()

	got, err := remote.fetchWithCache(path, true)
	if err != nil {
		t.Fatalf("first fetchWithCache: %v", err)
	}
	if string(got.Content) != string(content) {
		t.Fatalf("first fetch returned %q, want the served content", got.Content)
	}
	sidecar, err := os.ReadFile(filepath.Join(cacheDir, path+".sha512"))
	if err != nil {
		t.Fatalf("the .sha512 sidecar was not cached next to the artifact: %v", err)
	}
	if strings.TrimSpace(string(sidecar)) != computeSHA512(content) {
		t.Fatalf("cached .sha512 = %q, want %q", strings.TrimSpace(string(sidecar)), computeSHA512(content))
	}

	// Tamper with the cached jar: the next fetch must detect it
	// through the cached .sha512 and re-download, not serve it.
	if err := os.WriteFile(filepath.Join(cacheDir, path), []byte("tampered"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err = remote.fetchWithCache(path, true)
	if err != nil {
		t.Fatalf("second fetchWithCache: %v", err)
	}
	if string(got.Content) != string(content) {
		t.Fatalf("second fetch returned %q after cache tampering, want the re-downloaded content", got.Content)
	}
}
