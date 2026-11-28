package buildstate

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// D-P2-3: the fingerprint hashed the tool jars and the JDK but not
// the native toolchain versions (NDK, CMake, strip) — swapping the
// NDK under a build changed the compiled/stripped .so bytes while
// the fingerprint stayed put, so the next build skipped as "up to
// date" on a stale .aix. A changed remote license (license: URL)
// likewise never invalidated the skip: only local license files
// were hashed.

// TestFingerprintCoversToolchainVersions: changing any of the three
// toolchain versions must change the fingerprint; the same versions
// must reproduce it.
func TestFingerprintCoversToolchainVersions(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	baseOpts := FingerprintOptions{MinSdk: 7}
	base, err := ComputeFingerprint(fs, cfg, baseOpts)
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	same, err := ComputeFingerprint(fs, cfg, baseOpts)
	if err != nil {
		t.Fatalf("ComputeFingerprint again: %v", err)
	}
	if same != base {
		t.Fatal("identical toolchain versions changed the fingerprint")
	}
	for _, tc := range []struct {
		name string
		opts FingerprintOptions
	}{
		{"ndk", FingerprintOptions{MinSdk: 7, NDKVersion: "28.2.13676358"}},
		{"cmake", FingerprintOptions{MinSdk: 7, CMakeVersion: "cmake version 3.22.1"}},
		{"strip", FingerprintOptions{MinSdk: 7, StripVersion: "LLVM version 19.0.1"}},
		// R2-B5: the aidl build-tools version is a fingerprint
		// input too — a build-tools upgrade regenerates the
		// AIDL Stubs while every project input stays identical.
		{"aidl", FingerprintOptions{MinSdk: 7, AidlVersion: "36.0.0"}},
	} {
		edited, err := ComputeFingerprint(fs, cfg, tc.opts)
		if err != nil {
			t.Fatalf("ComputeFingerprint (%s): %v", tc.name, err)
		}
		if edited == base {
			t.Fatalf("%s version did not change the fingerprint", tc.name)
		}
	}
}

// TestFingerprintCoversRemoteLicense: a license: URL's content must
// be hashed like a local license file's — editing the served content
// invalidates the fingerprint, and an unchanged URL still hits the
// skip. An unreachable URL must not fail the fingerprint (skip,
// like an unreadable local license file).
func TestFingerprintCoversRemoteLicense(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	content := "license v1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, content)
	}))
	defer srv.Close()
	cfg.License = srv.URL + "/LICENSE.txt"

	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	same, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint again: %v", err)
	}
	if same != base {
		t.Fatal("unchanged remote license changed the fingerprint")
	}
	content = "license v2"
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after remote license edit: %v", err)
	}
	if edited == base {
		t.Fatal("remote license edit did not change the fingerprint")
	}

	// Unreachable URL: skip, not an error.
	cfg.License = "http://127.0.0.1:1/LICENSE.txt"
	if _, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7}); err != nil {
		t.Fatalf("unreachable remote license failed the fingerprint: %v", err)
	}
}
