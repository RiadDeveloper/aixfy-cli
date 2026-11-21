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
	releases map[string]GitHubRelease // tag -> release; "latest" key serves /releases/latest
}

func newFakeReleaseAPIServer(t *testing.T) *fakeReleaseAPIServer {
	t.Helper()
	f := &fakeReleaseAPIServer{releases: map[string]GitHubRelease{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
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
		out := captureStdout(t, func() { code = u.Run(false, "", target) })
		if code == 0 {
			t.Fatalf("upgrade --to %q succeeded, want failure (fake release has no binary asset)", target)
		}
		if !api.saw("/repos/" + upgradeRepo + "/releases/tags/v1.0.1") {
			t.Errorf("upgrade --to %q did not fetch the release by tag; paths seen: %v", target, api.pathsSnapshot())
		}
		if api.saw("/repos/" + upgradeRepo + "/releases/latest") {
			t.Errorf("upgrade --to %q also fetched /releases/latest; paths seen: %v", target, api.pathsSnapshot())
		}
		if !strings.Contains(out, "Could not find release asset") {
			t.Errorf("upgrade --to %q: unexpected output %q", target, out)
		}
	}
}

func TestUpgradeToNonexistentVersionFailsCleanly(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v1.0.1", api.server.URL+"/v1.0.1")
	// No v9.9.9 release registered: the fake API answers 404.

	u := newUpgradeTestCommand(t, api)
	var code int
	out := captureStdout(t, func() { code = u.Run(false, "", "9.9.9") })
	if code == 0 {
		t.Fatalf("upgrade --to 9.9.9 succeeded, want failure")
	}
	if !strings.Contains(out, "v9.9.9") || !strings.Contains(strings.ToLower(out), "not found") {
		t.Errorf("upgrade --to 9.9.9: error did not name the missing version clearly: %q", out)
	}
	if len(api.pathsSnapshot()) != 1 || !api.saw("/repos/"+upgradeRepo+"/releases/tags/v9.9.9") {
		t.Errorf("upgrade --to 9.9.9: expected exactly one API call (the tag lookup); paths seen: %v", api.pathsSnapshot())
	}
	// Nothing was downloaded and no temp dir was created.
	home := os.Getenv("AIXFY_HOME")
	if _, err := os.Stat(filepath.Join(home, "temp")); !os.IsNotExist(err) {
		t.Errorf("failed upgrade left a temp dir behind under AIXFY_HOME")
	}
}

func TestUpgradeToCurrentVersionNeedsForce(t *testing.T) {
	currentTag := "v" + utils.PackageVersion
	api := newFakeReleaseAPIServer(t)
	api.releases[currentTag] = api.release(currentTag, api.server.URL+"/"+currentTag)

	// Without -f: a clear refusal, exit 0, and no asset lookup.
	u := newUpgradeTestCommand(t, api)
	var code int
	out := captureStdout(t, func() { code = u.Run(false, "", utils.PackageVersion) })
	if code != 0 {
		t.Fatalf("upgrade --to %s without --force exited %d, want 0: %q", currentTag, code, out)
	}
	if !strings.Contains(out, "already on version "+currentTag) {
		t.Errorf("upgrade --to %s without --force: unexpected output %q", currentTag, out)
	}
	if len(api.pathsSnapshot()) != 1 {
		t.Errorf("same-version refusal made extra API calls; paths seen: %v", api.pathsSnapshot())
	}

	// With -f: the refusal is lifted and the upgrade proceeds — it
	// then fails only because the fake release carries no binary
	// asset, which proves the -f path was actually taken. No real
	// download or binary replacement happens here.
	api.resetPaths()
	u = newUpgradeTestCommand(t, api)
	out = captureStdout(t, func() { code = u.Run(true, "", currentTag) })
	if code == 0 {
		t.Fatalf("upgrade --to %s --force succeeded, want failure (fake release has no binary asset)", currentTag)
	}
	if !strings.Contains(out, "Could not find release asset") {
		t.Errorf("upgrade --to %s --force: unexpected output %q", currentTag, out)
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
	}
	for _, c := range cases {
		got, err := normalizeReleaseTag(c.in)
		if err != nil {
			t.Errorf("normalizeReleaseTag(%q): unexpected error %v", c.in, err)
		} else if got != c.want {
			t.Errorf("normalizeReleaseTag(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	for _, bad := range []string{"v", "1.0.1/x", "1.0.1 2"} {
		if _, err := normalizeReleaseTag(bad); err == nil {
			t.Errorf("normalizeReleaseTag(%q): accepted an invalid version", bad)
		}
	}
}
