package commands

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// R2-J5: a downloaded tools manifest's version was never checked
// against the release tag being installed — a validly-signed
// wrong-version manifest installed the wrong tool tree under the
// new binary with zero complaint. A mismatch must now refuse the
// upgrade loudly; a matching version (even spelled differently,
// "v1.0" vs "1.0.0") must pass; a version-less manifest (old
// release) only warns and proceeds.
func TestDownloadToolsManifestVersionCheck(t *testing.T) {
	serve := func(version string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version": "` + version + `", "files": {"tools/asm-9.11.1.jar": "abc"}}`))
		}))
	}
	// No .sig URL: the version check runs before any signature
	// handling, so the unsigned path is enough to exercise it.
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	u := NewUpgradeCommand(fs, services.NewLogger())

	// Wrong version: refuse loudly.
	wrong := serve("v9.9.9")
	defer wrong.Close()
	_, _, _, _, err = u.downloadToolsManifest(wrong.URL, "", "", "v1.0.0")
	if err == nil {
		t.Fatal("manifest version v9.9.9 for release v1.0.0 downloaded without error, want a version-mismatch refusal")
	}
	if !strings.Contains(err.Error(), "v9.9.9") || !strings.Contains(err.Error(), "v1.0.0") {
		t.Fatalf("mismatch error = %q, want it to name both versions", err.Error())
	}

	// Matching version, different spelling: pass.
	same := serve("1.0")
	defer same.Close()
	if _, _, _, _, err := u.downloadToolsManifest(same.URL, "", "", "v1.0.0"); err != nil {
		t.Fatalf("manifest version 1.0 for release v1.0.0 failed: %v", err)
	}

	// No version at all (old release): warn and proceed.
	none := serve("")
	defer none.Close()
	if _, _, _, _, err := u.downloadToolsManifest(none.URL, "", "", "v1.0.0"); err != nil {
		t.Fatalf("version-less manifest failed: %v", err)
	}
}
