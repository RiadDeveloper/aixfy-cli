package commands

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"aixfy/pkg/resolver"
	"aixfy/pkg/utils"
)

// upgradeCheckTimeout bounds the version check `aixfy sync` runs
// after a successful sync. A few seconds: long enough for a normal
// GitHub round-trip, short enough that an offline sync is not
// noticeably slowed down. The bound covers the mirror + source
// pair together (C8-07), not each attempt: the client's Timeout is
// per request, so without the shared deadline two sequential
// black-holed attempts stalled a sync by up to twice this long.
// Tests lower it to prove a hung API does not stall the check.
var upgradeCheckTimeout = 5 * time.Second

// upgradeCheckDisabled reports whether the user opted out of the
// sync-time version check with AIXFY_NO_UPGRADE_CHECK=1. The
// --no-upgrade-check flag is the same opt-out, checked by the
// command wiring before this is even called.
func upgradeCheckDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AIXFY_NO_UPGRADE_CHECK"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// checkForNewerVersion asks the releases API for the latest
// version and classifies the outcome. It returns the latest version
// and whether it is newer than the running one, or a short reason
// the check was skipped (disabled, unreachable, API error, timeout,
// empty tag) when it could not tell. It never fails the caller:
// no network, a private repo without a token, an API error or a
// timeout all come back as a skipped reason.
func checkForNewerVersion() (latest string, newer bool, skipped string) {
	if upgradeCheckDisabled() {
		return "", false, "upgrade check disabled (AIXFY_NO_UPGRADE_CHECK=1)"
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
		release, _, err := fetchReleaseForRepos([]string{upgradeRepo, upgradeSourceRepo}, "", resolveGitHubToken(""), client)
		done <- lookupResult{release, err}
	}()
	var release *GitHubRelease
	var err error
	select {
	case res := <-done:
		release, err = res.release, res.err
	case <-time.After(upgradeCheckTimeout):
		return "", false, "upgrade check timed out"
	}
	if err != nil {
		return "", false, err.Error()
	}
	latest = strings.TrimPrefix(strings.TrimSpace(release.TagName), "v")
	latest = strings.TrimPrefix(latest, "V")
	if latest == "" {
		return "", false, "latest release has an empty tag"
	}
	if resolver.ParseMavenVersion(latest).GreaterThan(resolver.ParseMavenVersion(utils.PackageVersion)) {
		return latest, true, ""
	}
	return latest, false, ""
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
func notifyNewerVersionAvailable(w io.Writer) {
	latest, newer, _ := checkForNewerVersion()
	if newer {
		fmt.Fprintf(w, "A newer version v%s is available — run 'aixfy upgrade' to update.\n", latest)
	}
}

// notifyNewerVersionAvailableVerbose is notifyNewerVersionAvailable
// for -v mode: it also logs the outcome, so a silent sync can tell
// up-to-date apart from a check that failed (offline, rate-limited).
func notifyNewerVersionAvailableVerbose(w io.Writer, log func(string)) {
	latest, newer, skipped := checkForNewerVersion()
	switch {
	case newer:
		fmt.Fprintf(w, "A newer version v%s is available — run 'aixfy upgrade' to update.\n", latest)
		log(fmt.Sprintf("version check: newer version v%s available", latest))
	case skipped != "":
		log(fmt.Sprintf("version check skipped: %s", skipped))
	default:
		log(fmt.Sprintf("version check: up to date (latest v%s)", latest))
	}
}

// notifyUpgradeCheck runs the sync-time version check the way the
// caller asked: silent unless a newer version is out, or verbose
// (outcome logged) in -v mode. skip is the --no-upgrade-check
// opt-out: logged in verbose mode, silent otherwise, and the API is
// never hit either way.
func notifyUpgradeCheck(w io.Writer, verbose, skip bool, log func(string)) {
	if skip {
		if verbose {
			log("version check skipped: --no-upgrade-check given")
		}
		return
	}
	if verbose {
		notifyNewerVersionAvailableVerbose(w, log)
		return
	}
	notifyNewerVersionAvailable(w)
}
