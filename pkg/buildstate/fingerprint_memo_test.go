package buildstate

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Next round, item 4: ComputeFingerprint runs twice per build
// (pre-build + post-build), and the `java -version` probe plus a
// remote license fetch used to run on every call — a cold JVM
// spawn and an HTTP fetch, twice per build. One FingerprintMemo
// per build shares both across the two calls. The memo is
// deliberately per-build, never process-global: a fresh memo
// after a remote license edit must see the new content.

// fakeMemoJDK builds a minimal JDK dir whose bin/java is a script
// that prints a fixed version and counts its own invocations, and
// points JAVA_HOME at it.
func fakeMemoJDK(t *testing.T, countFile string) {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho 'openjdk version \"17.0.21\"' >&2\necho x >> \"$FP_COUNT_FILE\"\n"
	if err := os.WriteFile(filepath.Join(home, "bin", "java"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "bin", "javac"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVA_HOME", home)
	t.Setenv("JAVA_VERSION", "")
	t.Setenv("FP_COUNT_FILE", countFile)
}

func TestFingerprintMemoSharesJavaVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake java is a shell script")
	}
	fs, cfg := fingerprintTestFS(t)
	countFile := filepath.Join(t.TempDir(), "count")
	fakeMemoJDK(t, countFile)
	memo := &FingerprintMemo{}
	opts := FingerprintOptions{MinSdk: 7, Memo: memo}
	first, err := ComputeFingerprint(fs, cfg, opts)
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	second, err := ComputeFingerprint(fs, cfg, opts)
	if err != nil {
		t.Fatalf("ComputeFingerprint again: %v", err)
	}
	if first != second {
		t.Fatal("same memo, same inputs: fingerprints differ")
	}
	data, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatalf("java probe never ran (no count file): %v", err)
	}
	if got := strings.Count(string(data), "x"); got != 1 {
		t.Fatalf("java -version ran %d times with one memo, want 1", got)
	}
}

func TestFingerprintMemoSharesRemoteLicense(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	content := "license v1"
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		fmt.Fprint(w, content)
	}))
	defer srv.Close()
	cfg.License = srv.URL + "/LICENSE.txt"

	memo := &FingerprintMemo{}
	opts := FingerprintOptions{MinSdk: 7, Memo: memo}
	base, err := ComputeFingerprint(fs, cfg, opts)
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	same, err := ComputeFingerprint(fs, cfg, opts)
	if err != nil {
		t.Fatalf("ComputeFingerprint again: %v", err)
	}
	if same != base {
		t.Fatal("same memo, same inputs: fingerprints differ")
	}
	if hits != 1 {
		t.Fatalf("remote license fetched %d times with one memo, want 1", hits)
	}
	// A fresh memo after the served content changes must see the
	// new content — the memo never outlives its build.
	content = "license v2"
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7, Memo: &FingerprintMemo{}})
	if err != nil {
		t.Fatalf("ComputeFingerprint with fresh memo: %v", err)
	}
	if edited == base {
		t.Fatal("fresh memo did not see the edited remote license")
	}
	if hits != 2 {
		t.Fatalf("remote license fetched %d times total, want 2", hits)
	}
}

func TestFingerprintNoMemoFetchesEachTime(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		fmt.Fprint(w, "license v1")
	}))
	defer srv.Close()
	cfg.License = srv.URL + "/LICENSE.txt"
	opts := FingerprintOptions{MinSdk: 7}
	if _, err := ComputeFingerprint(fs, cfg, opts); err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	if _, err := ComputeFingerprint(fs, cfg, opts); err != nil {
		t.Fatalf("ComputeFingerprint again: %v", err)
	}
	if hits != 2 {
		t.Fatalf("remote license fetched %d times without a memo, want 2", hits)
	}
}
