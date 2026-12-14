package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/utils"

	"github.com/spf13/cobra"
)

// The sync-time upgrade check reuses the upgrade path's fake
// release API server (upgrade_to_test.go): it answers
// /releases/latest from its "latest" entry. No test here touches
// the real GitHub API.

// TestFetchReleaseRejectsOversizedJSON (B-P2-1): a release body over
// the size cap must fail loudly instead of being decoded without
// limit; a normal small body still decodes.
func TestFetchReleaseRejectsOversizedJSON(t *testing.T) {
	client := &http.Client{Timeout: 10 * time.Second}

	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// A valid JSON object padded past the cap with whitespace
		// in a string value: the decoder alone would happily eat it.
		io.WriteString(w, `{"tag_name":"v9.9.9","assets":[],"pad":"`)
		io.WriteString(w, strings.Repeat("x", maxReleaseJSONBytes))
		io.WriteString(w, `"}`)
	}))
	defer big.Close()
	if _, err := fetchRelease(big.URL, "", client); err == nil {
		t.Fatalf("oversized release JSON: want error, got nil")
	} else if !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized release JSON: error %q does not name the size cap", err.Error())
	}

	small := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"tag_name":"v1.2.3","html_url":"https://example.invalid/v1.2.3","assets":[]}`)
	}))
	defer small.Close()
	rel, err := fetchRelease(small.URL, "", client)
	if err != nil {
		t.Fatalf("small release JSON: unexpected error: %v", err)
	}
	if rel.TagName != "v1.2.3" {
		t.Fatalf("small release JSON: TagName = %q, want v1.2.3", rel.TagName)
	}
}

// C1-L6: a 403 must surface GitHub's own reset guidance —
// Retry-After / X-RateLimit-Reset — instead of only telling the
// user to pass a token, and the hint must not tell a user who
// already set a token to do the thing they already did.
func TestFetchReleaseCapturesRateLimitHeaders(t *testing.T) {
	client := &http.Client{Timeout: 10 * time.Second}

	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.Header().Set("X-RateLimit-Reset", "1893456000")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"message":"API rate limit exceeded"}`)
	}))
	defer limited.Close()
	_, err := fetchRelease(limited.URL, "tok", client)
	var apiErr *releaseAPIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("403 release fetch: error %v is not a *releaseAPIError", err)
	}
	if apiErr.StatusCode != http.StatusForbidden {
		t.Errorf("403 release fetch: StatusCode = %d, want 403", apiErr.StatusCode)
	}
	if apiErr.RetryAfter != "120" {
		t.Errorf("403 release fetch: RetryAfter = %q, want \"120\"", apiErr.RetryAfter)
	}
	if apiErr.RateLimitReset != "1893456000" {
		t.Errorf("403 release fetch: RateLimitReset = %q, want \"1893456000\"", apiErr.RateLimitReset)
	}
	if got := rateLimitResetHint(apiErr); !strings.Contains(got, "120s") {
		t.Errorf("rateLimitResetHint with Retry-After 120 = %q, want it to say retry after 120s", got)
	}
	// Retry-After wins when both headers are present.
	if got := forbiddenHint(true, apiErr); !strings.Contains(got, "even with a token set") || !strings.Contains(got, "120s") {
		t.Errorf("forbiddenHint with a token + Retry-After = %q, want the with-token advice and the retry guidance", got)
	}
	if got := forbiddenHint(false, apiErr); !strings.Contains(got, "--access-token") || strings.Contains(got, "even with a token set") {
		t.Errorf("forbiddenHint without a token = %q, want the pass-a-token advice, not the with-token one", got)
	}

	// X-RateLimit-Reset alone: a reset ~10 minutes out.
	resetOnly := &releaseAPIError{StatusCode: http.StatusForbidden, RateLimitReset: strconv.FormatInt(time.Now().Add(10*time.Minute).Unix(), 10)}
	if got := rateLimitResetHint(resetOnly); !strings.Contains(got, "resets in about") || !strings.Contains(got, "m") {
		t.Errorf("rateLimitResetHint with a reset 10m out = %q, want \"resets in about …m\"", got)
	}
	// A reset already past, and no headers at all: no guidance.
	if got := rateLimitResetHint(&releaseAPIError{StatusCode: http.StatusForbidden, RateLimitReset: "1"}); got != "" {
		t.Errorf("rateLimitResetHint with a past reset = %q, want \"\"", got)
	}
	if got := rateLimitResetHint(&releaseAPIError{StatusCode: http.StatusForbidden}); got != "" {
		t.Errorf("rateLimitResetHint with no headers = %q, want \"\"", got)
	}
	if got := rateLimitResetHint(nil); got != "" {
		t.Errorf("rateLimitResetHint(nil) = %q, want \"\"", got)
	}
}

func TestSyncUpgradeCheckNotifiesWhenNewer(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")

	var out bytes.Buffer
	notifyNewerVersionAvailable(&out, "")
	if !strings.Contains(out.String(), "A newer version v9.9.9 is available") {
		t.Errorf("newer release: want upgrade notice, got %q", out.String())
	}
	if !strings.Contains(out.String(), "aixfy upgrade") {
		t.Errorf("notice did not say how to update: %q", out.String())
	}
	if got := strings.Count(out.String(), "\n"); got != 1 {
		t.Errorf("notice must be exactly one line, got %d lines: %q", got, out.String())
	}
}

// R-13 (2026-12-02): the sync-time check used to call fetchRelease
// with an empty token, so on a rate-limited shared/NAT IP the
// "newer version available" notice silently never appeared even
// when the user had a token set. It now resolves the token the
// same way `aixfy upgrade` does (GH_TOKEN, then GITHUB_TOKEN).
// Style mirrors TestUpgradeUsesEnvToken; both env vars are set
// explicitly in every case so the test is hermetic whatever the
// ambient environment carries.
func TestSyncUpgradeCheckUsesEnvToken(t *testing.T) {
	cases := []struct {
		name      string
		ghToken   string
		githubTok string
		wantAuth  string
	}{
		{"GH_TOKEN is sent", "env-token-123", "", "token env-token-123"},
		{"GITHUB_TOKEN is the fallback", "", "github-token-456", "token github-token-456"},
		{"GH_TOKEN wins over GITHUB_TOKEN", "env-token-123", "github-token-456", "token env-token-123"},
		{"no token set, no Authorization header", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeReleaseAPIServer(t)
			api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
			t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
			t.Setenv("AIXFY_UPGRADE_CHECK", "1")
			t.Setenv("GH_TOKEN", tc.ghToken)
			t.Setenv("GITHUB_TOKEN", tc.githubTok)

			var out bytes.Buffer
			notifyNewerVersionAvailable(&out, "")
			if !strings.Contains(out.String(), "A newer version v9.9.9 is available") {
				t.Fatalf("want upgrade notice, got %q", out.String())
			}
			if !api.sawAuth(tc.wantAuth) {
				t.Errorf("release lookup did not send Authorization %q; headers seen: %v", tc.wantAuth, api.authsSnapshot())
			}
		})
	}
}

func TestSyncUpgradeCheckSilentWhenCurrentOrOlder(t *testing.T) {
	for _, tag := range []string{"v" + utils.PackageVersion, utils.PackageVersion, "v0.9.9"} {
		api := newFakeReleaseAPIServer(t)
		api.releases["latest"] = api.release(tag, api.server.URL+"/"+tag)
		t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
		t.Setenv("AIXFY_UPGRADE_CHECK", "1")

		var out bytes.Buffer
		notifyNewerVersionAvailable(&out, "")
		if out.Len() != 0 {
			t.Errorf("latest %s: want silence, got %q", tag, out.String())
		}
	}
}

func TestSyncUpgradeCheckSilentOnAPIFailure(t *testing.T) {
	// No "latest" release registered: the fake API answers 404
	// (the same status a private repo gives without a token).
	api := newFakeReleaseAPIServer(t)
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")

	var out bytes.Buffer
	notifyNewerVersionAvailable(&out, "")
	if out.Len() != 0 {
		t.Errorf("404 from API: want silence, got %q", out.String())
	}

	// A 500 is silent too.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	t.Setenv("AIXFY_UPGRADE_API_BASE", srv.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")
	out.Reset()
	notifyNewerVersionAvailable(&out, "")
	if out.Len() != 0 {
		t.Errorf("500 from API: want silence, got %q", out.String())
	}

	// And so is an unreachable API base.
	t.Setenv("AIXFY_UPGRADE_API_BASE", "http://127.0.0.1:1")
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")
	out.Reset()
	notifyNewerVersionAvailable(&out, "")
	if out.Len() != 0 {
		t.Errorf("unreachable API: want silence, got %q", out.String())
	}
}

func TestSyncUpgradeCheckSilentOnTimeout(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer slow.Close()
	t.Setenv("AIXFY_UPGRADE_API_BASE", slow.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")

	old := upgradeCheckTimeout
	upgradeCheckTimeout = 50 * time.Millisecond
	defer func() { upgradeCheckTimeout = old }()

	start := time.Now()
	var out bytes.Buffer
	notifyNewerVersionAvailable(&out, "")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("timed-out check took %v, want well under a second", elapsed)
	}
	if out.Len() != 0 {
		t.Errorf("timed-out API: want silence, got %q", out.String())
	}
}

func TestSyncUpgradeCheckRespectsEnvOptOut(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")
	t.Setenv("AIXFY_NO_UPGRADE_CHECK", "1")

	var out bytes.Buffer
	notifyNewerVersionAvailable(&out, "")
	if out.Len() != 0 {
		t.Errorf("opted out: want silence, got %q", out.String())
	}
	if api.pathCount() != 0 {
		t.Errorf("opted out: check still hit the API; paths seen: %v", api.pathsSnapshot())
	}
}

// Both `aixfy sync` and `aixfy sync build` must carry the
// --no-upgrade-check flag. --help never runs a command's Run, so
// this needs no project, no Java and no network.
func TestSyncCommandsHaveNoUpgradeCheckFlag(t *testing.T) {
	root := &cobra.Command{Use: "aixfy"}
	root.PersistentFlags().StringVar(&dirFlag, "dir", "", "")
	root.PersistentFlags().BoolVarP(&verboseFlag, "verbose", "v", false, "")
	root.PersistentFlags().BoolVarP(&colorFlag, "color", "c", true, "")

	registerSubcommands(root)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true

	for _, path := range [][]string{{"sync"}, {"sync", "build"}} {
		cmd, _, err := root.Find(path)
		if err != nil {
			t.Fatalf("Find(%v): %v", path, err)
		}
		if f := cmd.Flags().Lookup("no-upgrade-check"); f == nil {
			t.Errorf("aixfy %v has no --no-upgrade-check flag", path)
		}
	}
}

// P2 T1 R F3: in -v mode the sync-time version check logs its
// outcome, so up-to-date and check-failed stop looking identical.
func TestSyncUpgradeCheckVerboseLogsOutcome(t *testing.T) {
	collectLog := func() (*[]string, func(string)) {
		var lines []string
		return &lines, func(s string) { lines = append(lines, s) }
	}

	// Up to date: no notice, one "up to date" log line.
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v"+utils.PackageVersion, api.server.URL+"/v"+utils.PackageVersion)
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")
	logs, log := collectLog()
	var out bytes.Buffer
	notifyNewerVersionAvailableVerbose(&out, log, "")
	if out.Len() != 0 {
		t.Errorf("up to date: want no notice, got %q", out.String())
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "up to date") {
		t.Errorf("up to date: want one 'up to date' log line, got %v", *logs)
	}

	// Newer: the notice AND a log line.
	api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
	logs, log = collectLog()
	out.Reset()
	notifyNewerVersionAvailableVerbose(&out, log, "")
	if !strings.Contains(out.String(), "A newer version v9.9.9 is available") {
		t.Errorf("newer: want upgrade notice, got %q", out.String())
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "v9.9.9") {
		t.Errorf("newer: want one log line naming v9.9.9, got %v", *logs)
	}

	// API failure: no notice, one "skipped" log line naming the cause.
	api2 := newFakeReleaseAPIServer(t)
	t.Setenv("AIXFY_UPGRADE_API_BASE", api2.server.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")
	logs, log = collectLog()
	out.Reset()
	notifyNewerVersionAvailableVerbose(&out, log, "")
	if out.Len() != 0 {
		t.Errorf("API failure: want no notice, got %q", out.String())
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "skipped") {
		t.Errorf("API failure: want one 'skipped' log line, got %v", *logs)
	}

	// Env opt-out: skipped, no API call.
	t.Setenv("AIXFY_NO_UPGRADE_CHECK", "1")
	logs, log = collectLog()
	out.Reset()
	notifyNewerVersionAvailableVerbose(&out, log, "")
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "skipped") || !strings.Contains((*logs)[0], "disabled") {
		t.Errorf("opted out: want one 'skipped ... disabled' log line, got %v", *logs)
	}
}

// Item 11 (2026-12-10 speed round): the sync-time version check
// used to hit the GitHub releases API on EVERY sync (mirror, then
// source on failure — two sequential round-trips when the mirror
// 404s), ~1.4s of wall time per warm sync in the sandbox. The
// answer is now cached: a live check is recorded, and a fresh
// record answers without touching the network.

func TestSyncUpgradeCheckCachesAnswer(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")
	cache := filepath.Join(t.TempDir(), "upgrade-check.json")

	// First call checks live, prints the notice, and records it.
	var out bytes.Buffer
	notifyNewerVersionAvailable(&out, cache)
	if !strings.Contains(out.String(), "A newer version v9.9.9 is available") {
		t.Fatalf("first check: want upgrade notice, got %q", out.String())
	}
	if api.pathCount() == 0 {
		t.Fatalf("first check: want an API hit, got none")
	}
	raw, err := os.ReadFile(cache)
	if err != nil {
		t.Fatalf("first check: cache file missing: %v", err)
	}
	var rec upgradeCheckCache
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("first check: cache file is not JSON: %v", err)
	}
	if rec.Latest != "9.9.9" || !rec.Newer || rec.Version != utils.PackageVersion {
		t.Errorf("first check: cache record = %+v, want latest 9.9.9 newer version %s", rec, utils.PackageVersion)
	}

	// Second call answers from the cache: same notice, no new hit.
	hits := api.pathCount()
	out.Reset()
	notifyNewerVersionAvailable(&out, cache)
	if !strings.Contains(out.String(), "A newer version v9.9.9 is available") {
		t.Errorf("cached check: want the notice again, got %q", out.String())
	}
	if api.pathCount() != hits {
		t.Errorf("cached check: want no new API hit, paths now %v", api.pathsSnapshot())
	}

	// An up-to-date answer is cached the same way: silent, no hit.
	api.releases["latest"] = api.release("v"+utils.PackageVersion, api.server.URL+"/v"+utils.PackageVersion)
	fresh := filepath.Join(t.TempDir(), "upgrade-check.json")
	writeUpgradeCheckCache(fresh, &upgradeCheckCache{Latest: utils.PackageVersion})
	hits = api.pathCount()
	out.Reset()
	var logs []string
	notifyNewerVersionAvailableVerbose(&out, func(s string) { logs = append(logs, s) }, fresh)
	if out.Len() != 0 {
		t.Errorf("cached up-to-date: want silence, got %q", out.String())
	}
	if api.pathCount() != hits {
		t.Errorf("cached up-to-date: want no new API hit, paths now %v", api.pathsSnapshot())
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "up to date") || !strings.Contains(logs[0], "(cached)") {
		t.Errorf("cached up-to-date: want one '(cached)' up-to-date log line, got %v", logs)
	}
}

func TestSyncUpgradeCheckStaleCacheRechecksLive(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")
	cache := filepath.Join(t.TempDir(), "upgrade-check.json")

	// A record older than the success TTL is ignored: live check.
	writeUpgradeCheckCacheFile(t, cache, &upgradeCheckCache{
		CheckedAt: time.Now().Add(-25 * time.Hour),
		Latest:    utils.PackageVersion,
		Version:   utils.PackageVersion,
	})
	var out bytes.Buffer
	notifyNewerVersionAvailable(&out, cache)
	if !strings.Contains(out.String(), "A newer version v9.9.9 is available") {
		t.Errorf("stale cache: want a live check and the notice, got %q", out.String())
	}
	if api.pathCount() == 0 {
		t.Errorf("stale cache: want an API hit, got none")
	}

	// A record for another running version is ignored too (the
	// user upgraded since the check ran): live check again.
	writeUpgradeCheckCacheFile(t, cache, &upgradeCheckCache{
		CheckedAt: time.Now(),
		Latest:    "9.9.9",
		Newer:     true,
		Version:   "0.0.0-test",
	})
	api.resetPaths()
	out.Reset()
	notifyNewerVersionAvailable(&out, cache)
	if api.pathCount() == 0 {
		t.Errorf("wrong-version cache: want an API hit, got none")
	}

	// A corrupt record is ignored, never fatal.
	if err := os.WriteFile(cache, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}
	api.resetPaths()
	out.Reset()
	notifyNewerVersionAvailable(&out, cache)
	if api.pathCount() == 0 {
		t.Errorf("corrupt cache: want an API hit, got none")
	}
	if !strings.Contains(out.String(), "A newer version v9.9.9 is available") {
		t.Errorf("corrupt cache: want the notice, got %q", out.String())
	}
}

// A failed check is cached only for the (shorter) failure TTL: a
// sync an hour after a failure retries the network, but the sync
// right after does not pay for the same failure twice.
func TestSyncUpgradeCheckCachesFailuresBriefly(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")
	cache := filepath.Join(t.TempDir(), "upgrade-check.json")

	// No "latest" release: the fake API 404s, like a private repo
	// without a token. The failure is recorded.
	var out bytes.Buffer
	notifyNewerVersionAvailable(&out, cache)
	if out.Len() != 0 {
		t.Fatalf("failed check: want silence, got %q", out.String())
	}
	if api.pathCount() == 0 {
		t.Fatalf("failed check: want an API hit, got none")
	}
	raw, err := os.ReadFile(cache)
	if err != nil {
		t.Fatalf("failed check: cache file missing: %v", err)
	}
	var rec upgradeCheckCache
	if err := json.Unmarshal(raw, &rec); err != nil || rec.Skipped == "" {
		t.Fatalf("failed check: want a cache record naming the failure, got %q / %+v", raw, rec)
	}

	// The sync right after answers from the cached failure: no hit.
	hits := api.pathCount()
	out.Reset()
	notifyNewerVersionAvailable(&out, cache)
	if api.pathCount() != hits {
		t.Errorf("cached failure: want no new API hit, paths now %v", api.pathsSnapshot())
	}

	// Past the failure TTL the network is tried again.
	writeUpgradeCheckCacheFile(t, cache, &upgradeCheckCache{
		CheckedAt: time.Now().Add(-61 * time.Minute),
		Skipped:   rec.Skipped,
		Version:   utils.PackageVersion,
	})
	out.Reset()
	notifyNewerVersionAvailable(&out, cache)
	if api.pathCount() == hits {
		t.Errorf("expired failure cache: want an API hit, got none")
	}
}

// writeUpgradeCheckCacheFile writes a cache record by hand —
// tests need stale, wrong-version and failed records that
// writeUpgradeCheckCache never produces.
func writeUpgradeCheckCacheFile(t *testing.T, path string, c *upgradeCheckCache) {
	t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal cache: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write cache: %v", err)
	}
}

// The --no-upgrade-check opt-out is silent without -v, and a single
// log line with -v — and never hits the API either way.
func TestNotifyUpgradeCheckFlagSkip(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")

	var out bytes.Buffer
	var logs []string
	notifyUpgradeCheck(&out, false, true, func(s string) { logs = append(logs, s) }, "")
	if out.Len() != 0 || len(logs) != 0 {
		t.Errorf("flag skip without -v: want silence, got out %q logs %v", out.String(), logs)
	}
	notifyUpgradeCheck(&out, true, true, func(s string) { logs = append(logs, s) }, "")
	if out.Len() != 0 || len(logs) != 1 || !strings.Contains(logs[0], "skipped") {
		t.Errorf("flag skip with -v: want one 'skipped' log line, got out %q logs %v", out.String(), logs)
	}
	if api.pathCount() != 0 {
		t.Errorf("flag skip hit the API; paths seen: %v", api.pathsSnapshot())
	}
}

// Zero-download fresh setup (2026-12-14): without the
// AIXFY_UPGRADE_CHECK=1 opt-in, the sync-time check must not
// touch the network at all — no API hit, no notice — even when a
// newer version exists. `aixfy upgrade` is the explicit check.
func TestSyncUpgradeCheckOffByDefault(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "")
	t.Setenv("AIXFY_NO_UPGRADE_CHECK", "")
	// Deliberately no AIXFY_UPGRADE_CHECK opt-in.

	var out bytes.Buffer
	notifyNewerVersionAvailable(&out, "")
	if out.Len() != 0 {
		t.Errorf("default-off check: want silence, got %q", out.String())
	}
	if api.pathCount() != 0 {
		t.Errorf("default-off check still hit the API; paths seen: %v", api.pathsSnapshot())
	}
}
