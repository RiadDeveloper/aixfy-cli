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
// noticeably slowed down. Tests lower it to prove a hung API does
// not stall the check.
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

// notifyNewerVersionAvailable checks the latest release and, only
// when it is newer than the running version, prints one line telling
// the user to run `aixfy upgrade`. It reuses the upgrade path's
// release client (fetchRelease, same releases API endpoint and
// AIXFY_UPGRADE_API_BASE override) with a short timeout and no
// token. It never downloads anything and it never fails: no
// network, a private repo without a token, an API error or a
// timeout all stay silent, so the sync that just succeeded is never
// spoiled by this check. The comparison reuses the Maven
// ComparableVersion logic (resolver.ParseMavenVersion) — no new
// semver comparator.
func notifyNewerVersionAvailable(w io.Writer) {
	if upgradeCheckDisabled() {
		return
	}
	client := &http.Client{Timeout: upgradeCheckTimeout}
	release, err := fetchRelease(upgradeAPIBase()+"/repos/"+upgradeRepo+"/releases/latest", "", client)
	if err != nil {
		return
	}
	latest := strings.TrimPrefix(strings.TrimSpace(release.TagName), "v")
	latest = strings.TrimPrefix(latest, "V")
	if latest == "" {
		return
	}
	if resolver.ParseMavenVersion(latest).GreaterThan(resolver.ParseMavenVersion(utils.PackageVersion)) {
		fmt.Fprintf(w, "A newer version v%s is available — run 'aixfy upgrade' to update.\n", latest)
	}
}
