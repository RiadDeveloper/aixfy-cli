package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// Fake GitHub API server for `aixfy upgrade --to`. It answers the
// release-by-tag endpoint (and /releases/latest, so a test can prove
// --to never asks for latest) and records every path it was asked
// for. No test here touches the real GitHub API.
type fakeReleaseAPIServer struct {
	server   *httptest.Server
	mu       sync.Mutex
	paths    []string
	auths    []string
	releases map[string]GitHubRelease // tag -> release; "latest" key serves /releases/latest
}

func newFakeReleaseAPIServer(t *testing.T) *fakeReleaseAPIServer {
	t.Helper()
	f := &fakeReleaseAPIServer{releases: map[string]GitHubRelease{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.mu.Unlock()
		const prefix = "/repos/" + upgradeRepo + "/releases/"
		if !strings.HasPrefix(r.URL.Path, prefix) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, prefix)
		var rel GitHubRelease
		var ok bool
		if rest == "latest" {
			rel, ok = f.releases["latest"]
		} else if tag, found := strings.CutPrefix(rest, "tags/"); found {
			rel, ok = f.releases[tag]
		}
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rel)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeReleaseAPIServer) release(tag, htmlURL string) GitHubRelease {
	return GitHubRelease{TagName: tag, HTMLURL: htmlURL}
}

func (f *fakeReleaseAPIServer) saw(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.paths {
		if p == path {
			return true
		}
	}
	return false
}

func (f *fakeReleaseAPIServer) pathCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.paths)
}

func (f *fakeReleaseAPIServer) resetPaths() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = nil
}

func (f *fakeReleaseAPIServer) pathsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.paths))
	copy(out, f.paths)
	return out
}

// sawAuth reports whether any request carried the given
// Authorization header value ("" counts: a request with no header
// records ""). Used by the upgrade-token tests.
func (f *fakeReleaseAPIServer) sawAuth(want string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.auths {
		if a == want {
			return true
		}
	}
	return false
}

func (f *fakeReleaseAPIServer) authsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.auths))
	copy(out, f.auths)
	return out
}

// newUpgradeTestCommand builds an UpgradeCommand whose temp dir lives
// under a throwaway AIXFY_HOME, and points the upgrade API at the
// fake server.
func newUpgradeTestCommand(t *testing.T, api *fakeReleaseAPIServer) *UpgradeCommand {
	t.Helper()
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	return NewUpgradeCommand(fs, services.NewLogger())
}

func TestUpgradeToFetchesNamedVersion(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	// The named release has no binary asset, so the upgrade must
	// stop at "Could not find release asset" — after fetching the
	// named tag. The latest release is deliberately different, so
	// fetching latest by mistake would show up in the paths.
	api.releases["v1.0.1"] = api.release("v1.0.1", api.server.URL+"/v1.0.1")
	api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")

	for _, target := range []string{"1.0.1", "v1.0.1"} {
		api.resetPaths()
		u := newUpgradeTestCommand(t, api)
		var code int
		_, errOut := captureStdoutStderr(t, func() { code = u.Run(false, "", target) })
		if code == 0 {
			t.Fatalf("upgrade --to %q succeeded, want failure (fake release has no binary asset)", target)
		}
		if !api.saw("/repos/" + upgradeRepo + "/releases/tags/v1.0.1") {
			t.Errorf("upgrade --to %q did not fetch the release by tag; paths seen: %v", target, api.pathsSnapshot())
		}
		if api.saw("/repos/" + upgradeRepo + "/releases/latest") {
			t.Errorf("upgrade --to %q also fetched /releases/latest; paths seen: %v", target, api.pathsSnapshot())
		}
		if !strings.Contains(errOut, "Could not find release asset") {
			t.Errorf("upgrade --to %q: unexpected stderr %q", target, errOut)
		}
	}
}

func TestUpgradeToNonexistentVersionFailsCleanly(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v1.0.1", api.server.URL+"/v1.0.1")
	// No v9.9.9 release registered: the fake API answers 404.

	u := newUpgradeTestCommand(t, api)
	var code int
	_, errOut := captureStdoutStderr(t, func() { code = u.Run(false, "", "9.9.9") })
	if code == 0 {
		t.Fatalf("upgrade --to 9.9.9 succeeded, want failure")
	}
	if !strings.Contains(errOut, "v9.9.9") || !strings.Contains(strings.ToLower(errOut), "not found") {
		t.Errorf("upgrade --to 9.9.9: error did not name the missing version clearly: %q", errOut)
	}
	// M07: the hint must name the real flag (--access-token); the old
	// text said "--token", which no such flag exists.
	if !strings.Contains(errOut, "--access-token") {
		t.Errorf("upgrade --to 9.9.9: error did not name the --access-token flag: %q", errOut)
	}
	if len(api.pathsSnapshot()) != 2 || !api.saw("/repos/"+upgradeSourceRepo+"/releases/tags/v9.9.9") || !api.saw("/repos/"+upgradeRepo+"/releases/tags/v9.9.9") {
		t.Errorf("upgrade --to 9.9.9: expected exactly two API calls (mirror, then the source fallback — C5-L7); paths seen: %v", api.pathsSnapshot())
	}
	// Nothing was downloaded and no temp dir was created.
	home := os.Getenv("AIXFY_HOME")
	if _, err := os.Stat(filepath.Join(home, "temp")); !os.IsNotExist(err) {
		t.Errorf("failed upgrade left a temp dir behind under AIXFY_HOME")
	}
}

// TestUpgradeFailedExtractionLeavesNoTempFiles (B-P2-13): when the
// downloaded archive fails to extract, the upgrade must not leave
// the multi-MB archive (or the partial extraction) behind in the
// temp dir — several failure paths after the download used to
// return without removing them.
func TestUpgradeFailedExtractionLeavesNoTempFiles(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	// A server that answers the asset URL with bytes that are not
	// a zip at all.
	badZip := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("this is not a zip archive"))
	}))
	t.Cleanup(badZip.Close)

	cmd := newUpgradeTestCommand(t, api)
	archiveName, err := cmd.getArchiveName()
	if err != nil {
		t.Skip("no release archive for this platform: " + err.Error())
	}
	api.releases["v9.9.9"] = GitHubRelease{
		TagName: "v9.9.9",
		HTMLURL: api.server.URL + "/v9.9.9",
		Assets: []struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		}{{Name: archiveName, URL: badZip.URL}},
	}

	var code int
	_, errOut := captureStdoutStderr(t, func() { code = cmd.Run(true, "", "9.9.9") })
	if code == 0 {
		t.Fatalf("upgrade with a corrupt archive succeeded, want failure: %q", errOut)
	}
	if !strings.Contains(errOut, "Extraction failed") {
		t.Fatalf("upgrade with a corrupt archive: stderr %q does not say extraction failed", errOut)
	}
	home := os.Getenv("AIXFY_HOME")
	entries, err := os.ReadDir(filepath.Join(home, "temp"))
	if err != nil {
		if os.IsNotExist(err) {
			return // No temp dir at all: nothing leaked.
		}
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == archiveName || e.Name() == "extracted" {
			t.Errorf("failed upgrade left %q behind under AIXFY_HOME/temp", e.Name())
		}
	}
}

func TestUpgradeToCurrentVersionNeedsForce(t *testing.T) {
	currentTag := "v" + utils.PackageVersion
	api := newFakeReleaseAPIServer(t)
	api.releases[currentTag] = api.release(currentTag, api.server.URL+"/"+currentTag)

	// Without -f: a clear refusal, non-zero exit, and no API call
	// at all — the refusal happens before the network fetch, so it
	// also works offline or rate-limited. B8-07: the refusal used
	// to exit 0, so a scripted `upgrade --to X && echo installed`
	// proceeded as if X were installed when nothing was.
	u := newUpgradeTestCommand(t, api)
	var code int
	// The refusal is an Info line (stdout), unlike the asset
	// error below, which is an Err (stderr).
	out, errOut := captureStdoutStderr(t, func() { code = u.Run(false, "", utils.PackageVersion) })
	if code == 0 {
		t.Fatalf("upgrade --to %s without --force exited 0, want non-zero (refused install): %q", currentTag, out)
	}
	if !strings.Contains(out, "already on version "+currentTag) {
		t.Errorf("upgrade --to %s without --force: unexpected output %q", currentTag, out)
	}
	if len(api.pathsSnapshot()) != 0 {
		t.Errorf("same-version refusal made API calls; paths seen: %v", api.pathsSnapshot())
	}

	// With -f: the refusal is lifted and the upgrade proceeds — it
	// then fails only because the fake release carries no binary
	// asset, which proves the -f path was actually taken. No real
	// download or binary replacement happens here.
	api.resetPaths()
	u = newUpgradeTestCommand(t, api)
	_, errOut = captureStdoutStderr(t, func() { code = u.Run(true, "", currentTag) })
	if code == 0 {
		t.Fatalf("upgrade --to %s --force succeeded, want failure (fake release has no binary asset)", currentTag)
	}
	if !strings.Contains(errOut, "Could not find release asset") {
		t.Errorf("upgrade --to %s --force: unexpected stderr %q", currentTag, errOut)
	}
}

func TestNormalizeReleaseTag(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"1.0.1", "v1.0.1"},
		{"v1.0.1", "v1.0.1"},
		{"V1.0.1", "v1.0.1"},
		{"  1.0.1  ", "v1.0.1"},
		// Pre-release / build suffixes are real versions too.
		{"1.0.1-rc.1", "v1.0.1-rc.1"},
		{"1.0.1+build", "v1.0.1+build"},
	}
	for _, c := range cases {
		got, err := normalizeReleaseTag(c.in)
		if err != nil {
			t.Errorf("normalizeReleaseTag(%q): unexpected error %v", c.in, err)
		} else if got != c.want {
			t.Errorf("normalizeReleaseTag(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// P2-04 (batch 2): a bare word like "abc" is not a version — it
	// used to become the tag "vabc" and fail at the network lookup
	// with a misleading token hint. Rejected locally now.
	for _, bad := range []string{"v", "1.0.1/x", "1.0.1 2", "vv1.0", "VV1.0", "vV1.0", "abc", "1.0.x", "1..0"} {
		if _, err := normalizeReleaseTag(bad); err == nil {
			t.Errorf("normalizeReleaseTag(%q): accepted an invalid version", bad)
		}
	}
}

// P2 T1 2a: a latest release older than the running version must not
// be announced as "newer" — and must not be installed.
func TestUpgradeLatestOlderThanCurrentIsNotNewer(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v0.9.0", api.server.URL+"/v0.9.0")

	u := newUpgradeTestCommand(t, api)
	var code int
	out := captureStdout(t, func() { code = u.Run(false, "", "") })
	if code != 0 {
		t.Fatalf("upgrade with older latest exited %d, want 0: %q", code, out)
	}
	if strings.Contains(out, "newer version is available") {
		t.Errorf("upgrade called v0.9.0 (older than %s) \"newer\": %q", utils.PackageVersion, out)
	}
	if !strings.Contains(strings.ToLower(out), "older") {
		t.Errorf("upgrade did not say the latest release is older: %q", out)
	}
}

// P2 T1 R F2: refusing --to <current version> must not need the
// network at all — a dead API must still refuse. B8-07: the refusal
// exits non-zero (a refused install is not success).
func TestUpgradeToCurrentVersionRefusesOffline(t *testing.T) {
	t.Setenv("AIXFY_UPGRADE_API_BASE", "http://127.0.0.1:9")
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	u := NewUpgradeCommand(fs, services.NewLogger())
	var code int
	out := captureStdout(t, func() { code = u.Run(false, "", utils.PackageVersion) })
	if code == 0 {
		t.Fatalf("offline upgrade --to %s exited 0, want non-zero (refused install): %q", utils.PackageVersion, out)
	}
	if !strings.Contains(out, "already on version v"+utils.PackageVersion) {
		t.Errorf("offline refusal: unexpected output %q", out)
	}
}

// P2 T1 2a: an explicit --to older version is a downgrade, and the
// message must say so instead of "current version is".
func TestUpgradeToOlderVersionSaysDowngrading(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["v0.9.0"] = api.release("v0.9.0", api.server.URL+"/v0.9.0")

	u := newUpgradeTestCommand(t, api)
	var code int
	out := captureStdout(t, func() { code = u.Run(false, "", "0.9.0") })
	if code == 0 {
		t.Fatalf("upgrade --to 0.9.0 succeeded, want failure (fake release has no binary asset)")
	}
	if !strings.Contains(strings.ToLower(out), "downgrading") {
		t.Errorf("upgrade --to 0.9.0 did not say downgrading: %q", out)
	}
}

// P2 T1 B1 F8: with no binary asset and an empty release URL, the
// error must not end with a dangling "at ".
func TestUpgradeMissingAssetErrorHasNoDanglingAt(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["v9.9.9"] = api.release("v9.9.9", "")

	u := newUpgradeTestCommand(t, api)
	var code int
	_, errOut := captureStdoutStderr(t, func() { code = u.Run(false, "", "9.9.9") })
	if code == 0 {
		t.Fatalf("upgrade --to 9.9.9 succeeded, want failure (fake release has no binary asset)")
	}
	if strings.Contains(errOut, "at \n") || strings.HasSuffix(strings.TrimSpace(errOut), "at") {
		t.Errorf("missing-asset error ends with dangling \"at \": %q", errOut)
	}
	if !strings.Contains(errOut, "Could not find release asset") {
		t.Errorf("missing-asset error lost its message: %q", errOut)
	}
}
