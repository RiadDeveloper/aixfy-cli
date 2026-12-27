package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// upgradeCheckTimeout bounds the opt-in version check
// (AIXFY_UPGRADE_CHECK=1) `aixfy sync` runs after a successful
// sync; by default no check runs and sync touches no network
// for it. A few seconds: long enough for a normal
// GitHub round-trip, short enough that an offline sync is not
// noticeably slowed down. The bound covers the mirror + source
// pair together (C8-07), not each attempt: the client's Timeout is
// per request, so without the shared deadline two sequential
// black-holed attempts stalled a sync by up to twice this long.
// Tests lower it to prove a hung API does not stall the check.
var upgradeCheckTimeout = 5 * time.Second

// upgradeCheckCacheTTL bounds how long a successful version check
// stays good: the check hits the GitHub releases API (mirror,
// then source on failure — two sequential round-trips when the
// mirror 404s, as it does for a private repo without a token),
// which cost ~1.4s of wall time on EVERY sync in the sandbox and
// the same tax on a slow phone link. One live check a day is
// enough for a notice about a newer release; the cached answer
// still prints the notice on every sync until the user upgrades.
// A failed check (offline, rate-limited, API error) says nothing
// about the latest version, so it only suppresses a retry for
// upgradeCheckCacheFailureTTL — the next sync after that tries
// the network again.
var upgradeCheckCacheTTL = 24 * time.Hour
var upgradeCheckCacheFailureTTL = time.Hour

// upgradeCheckCache is the on-disk record of the last sync-time
// version check, under the install-root cache/ dir (the same
// per-user cache the resolver indexes live in). Version is the
// running version the check was made for: after an upgrade the
// record is stale and the next sync checks live again.
type upgradeCheckCache struct {
	CheckedAt time.Time `json:"checked_at"`
	Latest    string    `json:"latest"`
	Newer     bool      `json:"newer"`
	Skipped   string    `json:"skipped"`
	Version   string    `json:"version"`
}

// upgradeCheckCachePath is the cache file for the sync-time version
// check. It mirrors buildstate's cacheDir: the install-root cache/
// when the tool tree resolves one, else ~/.aixfy/cache.
func upgradeCheckCachePath(fs *services.FileService) string {
	dir := filepath.Join(fs.AIXFYHomeDir, "cache")
	if p, ok := fs.ResolveLibPath("cache"); ok {
		dir = p
	}
	return filepath.Join(dir, "upgrade-check.json")
}

// readUpgradeCheckCache returns the cached check when it is still
// fresh enough to trust: same running version, and younger than
// the success TTL (or the failure TTL when the last check could
// not tell). A missing, corrupt or stale record reports false,
// and the caller checks live.
func readUpgradeCheckCache(path string) (*upgradeCheckCache, bool) {
	if path == "" {
		return nil, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var c upgradeCheckCache
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, false
	}
	if c.Version != utils.PackageVersion {
		return nil, false
	}
	ttl := upgradeCheckCacheTTL
	if c.Skipped != "" {
		ttl = upgradeCheckCacheFailureTTL
	}
	if time.Since(c.CheckedAt) >= ttl {
		return nil, false
	}
	return &c, true
}

// writeUpgradeCheckCache records a check result. Best-effort and
// atomic (temp file + rename): a read-only cache dir must never
// break the sync that just succeeded, and two concurrent syncs
// must not interleave a half-written record.
func writeUpgradeCheckCache(path string, c *upgradeCheckCache) {
	if path == "" {
		return
	}
	c.CheckedAt = time.Now()
	c.Version = utils.PackageVersion
	raw, err := json.Marshal(c)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.tmp-%d", path, os.Getpid())
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// upgradeCheckDisabled reports whether the sync-time version
// check may run. Zero-download fresh setup (2026-12-14): it is
// OFF by default — a sync must not touch the network for a
// version notice, so only an explicit opt-in
// (AIXFY_UPGRADE_CHECK=1) enables it, and the explicit
// `aixfy upgrade` command is the normal way to check. The old
// opt-outs still win over the opt-in: AIXFY_NO_UPGRADE_CHECK=1
// and the --no-upgrade-check flag (checked by the command wiring
// before this is even called) both keep it off.
func upgradeCheckDisabled() bool {
	// Inside the Android app the sync-time check never runs —
	// no network call, no notice; `aixfy upgrade` in the app
	// terminal is the explicit way to check and install.
	if isAppTermuxEnv() {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AIXFY_NO_UPGRADE_CHECK"))) {
	case "1", "true", "yes":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AIXFY_UPGRADE_CHECK"))) {
	case "1", "true", "yes":
		return false
	default:
		return true
	}
}

// checkForNewerVersion asks the releases API for the latest
// version and classifies the outcome. It returns the latest version
// and whether it is newer than the running one, or a short reason
// the check was skipped (disabled, unreachable, API error, timeout,
// empty tag) when it could not tell. It never fails the caller:
// no network, a private repo without a token, an API error or a
// timeout all come back as a skipped reason.
//
// cachePath is the upgrade-check cache file ("" disables the
// cache): a fresh record answers without touching the network,
// and a live answer is recorded for the next sync. The returned
// cached bool says whether the answer came from the cache, so
// verbose logging can say so.
func checkForNewerVersion(cachePath string) (latest string, newer bool, skipped string, cached bool) {
	if upgradeCheckDisabled() {
		if isAppTermuxEnv() {
			return "", false, "upgrade check skipped inside the Aixfy app", false
		}
		return "", false, "upgrade check disabled by default (opt in with AIXFY_UPGRADE_CHECK=1, or run `aixfy upgrade`)", false
	}
	if c, ok := readUpgradeCheckCache(cachePath); ok {
		return c.Latest, c.Newer, c.Skipped, true
	}
	client := &http.Client{Timeout: upgradeCheckTimeout}
	// C7-L6: query the source repo as a fallback when the mirror
	// has no release — the same mirror-first order `aixfy
	// upgrade` uses (fetchReleaseForRepos, C5-L7). The check used
	// to query the mirror alone, so a release present only on
	// the source repo never produced the notice.
	//
	// C8-07: the two attempts share ONE deadline. The client's
	// Timeout is per request, so two sequential black-holed
	// attempts used to stall a sync by up to twice
	// upgradeCheckTimeout. The lookup runs in a goroutine and
	// the caller waits at most upgradeCheckTimeout for the pair:
	// a late answer is discarded, and the abandoned attempt is
	// still bounded by the per-request client timeout, so nothing
	// runs past one extra timeout in the background.
	type lookupResult struct {
		release *GitHubRelease
		err     error
	}
	done := make(chan lookupResult, 1)
	go func() {
		release, _, err := fetchReleaseForReposAttempts([]string{upgradeRepo, upgradeSourceRepo}, "", resolveGitHubToken(""), client, 1)
		done <- lookupResult{release, err}
	}()
	var release *GitHubRelease
	var err error
	select {
	case res := <-done:
		release, err = res.release, res.err
	case <-time.After(upgradeCheckTimeout):
		// A timeout is a failed check, not an answer: record it
		// so the next sync does not pay the same wait again
		// within the failure TTL, then report it skipped.
		writeUpgradeCheckCache(cachePath, &upgradeCheckCache{Skipped: "upgrade check timed out"})
		return "", false, "upgrade check timed out", false
	}
	if err != nil {
		writeUpgradeCheckCache(cachePath, &upgradeCheckCache{Skipped: err.Error()})
		return "", false, err.Error(), false
	}
	latest = strings.TrimPrefix(strings.TrimSpace(release.TagName), "v")
	latest = strings.TrimPrefix(latest, "V")
	if latest == "" {
		writeUpgradeCheckCache(cachePath, &upgradeCheckCache{Skipped: "latest release has an empty tag"})
		return "", false, "latest release has an empty tag", false
	}
	if resolver.ParseMavenVersion(latest).GreaterThan(resolver.ParseMavenVersion(utils.PackageVersion)) {
		writeUpgradeCheckCache(cachePath, &upgradeCheckCache{Latest: latest, Newer: true})
		return latest, true, "", false
	}
	writeUpgradeCheckCache(cachePath, &upgradeCheckCache{Latest: latest})
	return latest, false, "", false
}

// notifyNewerVersionAvailable checks the latest release and, only
// when it is newer than the running version, prints one line telling
// the user to run `aixfy upgrade`. It reuses the upgrade path's
// release client (fetchReleaseForRepos, mirror first with the
// source repo as fallback, same releases API endpoint and
// AIXFY_UPGRADE_API_BASE override) with a short timeout and the
// GH_TOKEN/GITHUB_TOKEN fallback (resolveGitHubToken(""), the same
// order as `aixfy upgrade` — without it the notice silently never
// appears on a rate-limited shared IP even when the user has a
// token set). It never downloads anything and it never fails: no
// network, a private repo without a token, an API error or a
// timeout all stay silent, so the sync that just succeeded is never
// spoiled by this check. The comparison reuses the Maven
// ComparableVersion logic (resolver.ParseMavenVersion) — no new
// semver comparator.
//
// cachePath is the upgrade-check cache file ("" disables the
// cache): a fresh record answers without a network round-trip.
func notifyNewerVersionAvailable(w io.Writer, cachePath string) {
	checkForNewerVersionCached(w, cachePath)
}

// checkForNewerVersionCached is checkForNewerVersion with the
// notice behaviour of notifyNewerVersionAvailable: it prints the
// one-line upgrade notice when a newer version is out and returns
// the raw outcome for the verbose caller.
func checkForNewerVersionCached(w io.Writer, cachePath string) (latest string, newer bool, skipped string, cached bool) {
	latest, newer, skipped, cached = checkForNewerVersion(cachePath)
	if newer {
		fmt.Fprintf(w, "A newer version v%s is available — run 'aixfy upgrade' to update.\n", latest)
	}
	return latest, newer, skipped, cached
}

// notifyNewerVersionAvailableVerbose is notifyNewerVersionAvailable
// for -v mode: it also logs the outcome, so a silent sync can tell
// up-to-date apart from a check that failed (offline, rate-limited).
// A cached answer logs the same outcome with "(cached)" after it,
// so a fast sync does not look like a check that never ran.
func notifyNewerVersionAvailableVerbose(w io.Writer, log func(string), cachePath string) {
	latest, newer, skipped, cached := checkForNewerVersionCached(w, cachePath)
	cachedNote := ""
	if cached {
		cachedNote = " (cached)"
	}
	switch {
	case newer:
		log(fmt.Sprintf("version check: newer version v%s available%s", latest, cachedNote))
	case skipped != "":
		log(fmt.Sprintf("version check skipped: %s%s", skipped, cachedNote))
	default:
		log(fmt.Sprintf("version check: up to date (latest v%s)%s", latest, cachedNote))
	}
}

// notifyUpgradeCheck runs the sync-time version check the way the
// caller asked: silent unless a newer version is out, or verbose
// (outcome logged) in -v mode. skip is the --no-upgrade-check
// opt-out: logged in verbose mode, silent otherwise, and the API is
// never hit either way.
func notifyUpgradeCheck(w io.Writer, verbose, skip bool, log func(string), cachePath string) {
	if skip {
		if verbose {
			log("version check skipped: --no-upgrade-check given")
		}
		return
	}
	if verbose {
		notifyNewerVersionAvailableVerbose(w, log, cachePath)
		return
	}
	notifyNewerVersionAvailable(w, cachePath)
}
