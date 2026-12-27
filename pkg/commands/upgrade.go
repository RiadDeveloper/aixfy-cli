package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

// httpClient is used for the small upgrade requests (release API,
// tools manifest, signature, checksums). The default client has no
// timeout, so a hung connection would block the upgrade forever.
var httpClient = &http.Client{Timeout: 30 * time.Second}

// httpDownloadClient is used for the large archive downloads (binary
// zip, tools zip). The 30s API timeout is right for a small JSON
// response but far too short for a ~350 MB tools archive on a normal
// connection. There is no total-request timeout either: the old
// 30-minute cap still killed a slow-but-moving archive (a ~350 MB
// tools zip under ~200 KB/s). What is bounded is a connection
// that never starts (dial / TLS / response headers, below) and a
// body that stops delivering (the no-byte stall watchdog in
// downloadFile, with one bounded retry).
var httpDownloadClient = &http.Client{
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: time.Second,
		IdleConnTimeout:       90 * time.Second,
	},
}

// upgradeDownloadStallTimeout bounds how long an archive download
// may go without receiving any bytes before the watchdog aborts
// it and downloadFile retries once. A var, not a const, so tests
// can lower it.
var upgradeDownloadStallTimeout = 60 * time.Second

// upgradeRepo is the GitHub repo `aixfy upgrade` reads releases from:
// RiadDeveloper/aixfy-cli, the release-files repo — every release is
// published there as well as on aixfy-cli-go. (An older aixfy-cli,
// the Dart CLI, was deleted in 2026-11-19; the current one is the
// release mirror and carries the same releases.)
const upgradeRepo = "RiadDeveloper/aixfy-cli"

// upgradeSourceRepo is the source repo, RiadDeveloper/aixfy-cli-go:
// the fallback when a release is missing from the mirror —
// the installers try the source first and fall back to the
// mirror (the primary release "vanished twice before"), but
// `aixfy upgrade` reads the mirror first, because the mirror is
// the ordered update source (C5-L7 keeps that order and only
// adds the source as a fallback).
const upgradeSourceRepo = "RiadDeveloper/aixfy-cli-go"

// fetchReleaseForRepos fetches a release by tag (or the latest
// release when tag is "") trying each repo in order, and returns
// the release plus the repo that answered it. When no repo
// answers, the first repo's error is returned, so a 404 on the
// mirror still reads as "version not found" rather than a
// fallback error. The caller keeps the repo so error messages
// can name where the release was (not) found.
func fetchReleaseForRepos(repos []string, tag, token string, client *http.Client) (*GitHubRelease, string, error) {
	return fetchReleaseForReposAttempts(repos, tag, token, client, githubAttempts)
}

// fetchReleaseForReposAttempts is fetchReleaseForRepos with the
// retry count spelled out. The explicit upgrade retries a
// dropped request; the sync-time version check passes 1 — it
// already runs against one short shared deadline and must
// never slow a sync down chasing the network.
func fetchReleaseForReposAttempts(repos []string, tag, token string, client *http.Client, attempts int) (*GitHubRelease, string, error) {
	var firstErr error
	for _, repo := range repos {
		url := upgradeAPIBase() + "/repos/" + repo + "/releases/latest"
		if tag != "" {
			url = upgradeAPIBase() + "/repos/" + repo + "/releases/tags/" + tag
		}
		release, err := fetchReleaseAttempts(url, token, client, attempts)
		if err == nil {
			return release, repo, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return nil, "", firstErr
}

// reportReleaseFetchError prints the one clear error line for a
// failed release lookup — shared by the desktop upgrade and the
// in-app APK upgrade, so both name a missing version, a private
// repo and a rate limit the same way.
func (u *UpgradeCommand) reportReleaseFetchError(err error, targetTag, token string) {
	var apiErr *releaseAPIError
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode == http.StatusNotFound && targetTag != "" {
			// Fail loudly and name the version: there is nothing
			// sensible to guess here, and silently falling back
			// to the latest release would install a version the
			// user never asked for. A 404 can also mean the repo
			// is private and no usable token was given, so say
			// that too instead of claiming the version is gone.
			// Both repos were tried (mirror, then source).
			u.lgr.Err(fmt.Sprintf("Version %s not found: no release with tag %q exists in %s or %s, or the repos are private and need a GitHub token that can read them (--access-token or GH_TOKEN). Check the version number and try again (see https://github.com/%s/releases).", targetTag, targetTag, upgradeRepo, upgradeSourceRepo, upgradeRepo))
			return
		}
		// Include the response body hint: a bare status hides the
		// difference between "private repo" (404 — pass --access-token)
		// and "rate limited" (403 — pass --access-token).
		hint := ""
		switch apiErr.StatusCode {
		case http.StatusNotFound:
			hint = " — the repo may be private; pass --access-token with a GitHub token that can read it or set GH_TOKEN"
		case http.StatusForbidden:
			// C1-L6: the old hint assumed no token was set —
			// a user who already set GH_TOKEN and hit a
			// secondary rate limit (or abuse detection) was
			// told to do the thing they already did. Say
			// which side of that line they are on, and add
			// GitHub's own reset guidance when the response
			// carried it.
			hint = forbiddenHint(token != "", apiErr)
		case http.StatusUnauthorized:
			hint = " — the token is missing or invalid; pass --access-token with a valid GitHub token or set GH_TOKEN"
		}
		msg := fmt.Sprintf("GitHub API returned status %d%s", apiErr.StatusCode, hint)
		if apiErr.Body != "" {
			msg += fmt.Sprintf(" (response: %s)", apiErr.Body)
		}
		u.lgr.Err(msg)
		return
	}
	if errors.Is(err, errGitHubUnreachable) {
		u.lgr.Err("Could not reach GitHub to check for updates. " +
			"Check the internet connection, then try again.")
		return
	}
	u.lgr.Err(fmt.Sprintf("Failed to query GitHub: %v", err))
	return
}

// maxArchiveDownloadBytes caps the archive downloads in
// downloadFile (binary zip, tools zip): the small downloads in this
// flow are capped at 1 MiB and the release JSON at 10 MiB, but the
// archives used to copy unbounded — a compromised or hostile API
// base (AIXFY_UPGRADE_API_BASE is user-overridable) could fill the
// disk before the checksum ever runs, and the 30-minute download
// timeout bounds time, not bytes. 2 GiB is far above any legitimate
// archive (the tools zip is ~350 MB) and far below a disk-filling
// stream. A var, not a const, so tests can lower it without
// downloading gigabytes.
var maxArchiveDownloadBytes = int64(2 << 30) // 2 GiB

// maxSmallDownloadBytes caps the small metadata downloads in the
// upgrade flow (tools manifest, its detached signature, checksum
// files). The real ones are a few KB at most; the cap exists so a
// compromised or malicious server (the API base is user-overridable
// via AIXFY_UPGRADE_API_BASE) cannot OOM the upgrader with an
// unbounded body before the Ed25519 signature is ever checked.
const maxSmallDownloadBytes = 1 << 20 // 1 MiB

type GitHubRelease struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
	Assets  []struct {
		Name string `json:"name"`
		// URL is the API asset URL. It works for private repos (with a
		// token) and public ones alike; the browser_download_url only
		// works for public repos, because it needs a browser session,
		// not a token, for private ones.
		URL string `json:"url"`
	} `json:"assets"`
}

type UpgradeCommand struct {
	fs  *services.FileService
	lgr *services.Logger
}

func NewUpgradeCommand(fs *services.FileService, lgr *services.Logger) *UpgradeCommand {
	return &UpgradeCommand{
		fs:  fs,
		lgr: lgr,
	}
}

// upgradeAPIBase is the GitHub API base for releases. It defaults to
// api.github.com; AIXFY_UPGRADE_API_BASE overrides it (no trailing
// slash) so the upgrade path can be exercised against a local server
// in tests. It is not a user-facing setting.
func upgradeAPIBase() string {
	if base := strings.TrimSuffix(os.Getenv("AIXFY_UPGRADE_API_BASE"), "/"); base != "" {
		return base
	}
	return "https://api.github.com"
}

// resolveGitHubToken picks the token `aixfy upgrade` authenticates
// with: an explicit --access-token first, then the GH_TOKEN
// environment variable, then GITHUB_TOKEN (the gh CLI convention —
// GH_TOKEN wins when both are set, exactly as gh does). Without a
// token the release lookup runs unauthenticated, and GitHub's
// 60-requests-per-hour unauthenticated limit is shared by every
// caller on the same public IP — on a shared/NAT address that budget
// is gone before the user ever runs a command, so `aixfy upgrade`
// fails with a 403 even though the user has a token in their
// environment. A blank value (empty or whitespace-only) counts as
// unset at every step.
func resolveGitHubToken(flagToken string) string {
	if token := strings.TrimSpace(flagToken); token != "" {
		return token
	}
	if token := strings.TrimSpace(os.Getenv("GH_TOKEN")); token != "" {
		return token
	}
	return strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
}

// releaseAPIError is returned by fetchRelease when GitHub answers
// with a non-200 status. Callers that need to tell "private repo"
// (404) from "rate limited" (403) inspect it with errors.As; the
// body is the first 512 bytes of the response, already trimmed.
// RetryAfter / RateLimitReset carry GitHub's own rate-limit reset
// guidance when the response sent it (Retry-After in seconds,
// X-RateLimit-Reset as a Unix epoch), so the 403 hint can say when
// to retry instead of only how (C1-L6).
type releaseAPIError struct {
	StatusCode     int
	Body           string
	RetryAfter     string
	RateLimitReset string
}

func (e *releaseAPIError) Error() string {
	return fmt.Sprintf("GitHub API returned status %d", e.StatusCode)
}

// fetchRelease GETs a GitHub release URL (latest, or one release by
// tag) and decodes the release JSON. It is the one release client:
// the upgrade path passes the shared 30s client (and the user's
// --access-token, when given), while the sync-time upgrade check
// passes a short-timeout client and the GH_TOKEN/GITHUB_TOKEN
// fallback (resolveGitHubToken("")), so an offline sync is never
// slowed down or failed by this lookup.
// maxReleaseJSONBytes caps the release JSON fetchRelease decodes:
// a GitHub release payload is kilobytes even with many assets, so
// a multi-megabyte body is not a release — it is a bad proxy or a
// hostile server trying to exhaust memory through the decoder.
// The cap is checked explicitly (not just a truncated decode) so
// the failure names the cause instead of "unexpected EOF".
const maxReleaseJSONBytes = 10 << 20

func fetchRelease(url, token string, client *http.Client) (*GitHubRelease, error) {
	return fetchReleaseAttempts(url, token, client, githubAttempts)
}

func fetchReleaseAttempts(url, token string, client *http.Client, attempts int) (*GitHubRelease, error) {
	status, header, body, err := githubRequest(client,
		maxReleaseJSONBytes+1, attempts,
		func() (*http.Request, error) {
			req, err := http.NewRequest("GET", url, nil)
			if err != nil {
				return nil, err
			}
			if token != "" {
				req.Header.Set("Authorization", "token "+token)
			}
			return req, nil
		})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		if len(body) > 512 {
			body = body[:512]
		}
		return nil, &releaseAPIError{
			StatusCode:     status,
			Body:           strings.TrimSpace(string(body)),
			RetryAfter:     header.Get("Retry-After"),
			RateLimitReset: header.Get("X-RateLimit-Reset"),
		}
	}
	if len(body) > maxReleaseJSONBytes {
		return nil, fmt.Errorf("GitHub release JSON exceeds %d bytes", maxReleaseJSONBytes)
	}
	var release GitHubRelease
	if err := json.Unmarshal(body, &release); err != nil {
		return nil, fmt.Errorf("GitHub sent an unexpected reply. Try again in a moment")
	}
	return &release, nil
}

// forbiddenHint builds the 403 hint for `aixfy upgrade`: whether a
// token was already set changes the advice (C1-L6) — without one,
// the fix is to supply one; with one, the limit is secondary or
// abuse detection, and the fix is to wait or try another token.
// GitHub's own reset guidance is appended when the response
// carried it.
func forbiddenHint(tokenPresent bool, apiErr *releaseAPIError) string {
	var hint string
	if tokenPresent {
		hint = " — you may be rate limited even with a token set (GitHub secondary limits and abuse detection apply per token too); wait and retry, or try a different token"
	} else {
		hint = " — you may be rate limited; pass --access-token with a GitHub token or set GH_TOKEN"
	}
	return hint + rateLimitResetHint(apiErr)
}

// rateLimitResetHint turns GitHub's rate-limit reset headers into
// user guidance ("retry after 60s", "resets in about 12m"), or ""
// when the response carried neither. Retry-After is seconds;
// X-RateLimit-Reset is a Unix epoch; Retry-After wins when both
// are present (C1-L6).
func rateLimitResetHint(apiErr *releaseAPIError) string {
	if apiErr == nil {
		return ""
	}
	if retryAfter := strings.TrimSpace(apiErr.RetryAfter); retryAfter != "" {
		if secs, err := strconv.Atoi(retryAfter); err == nil && secs > 0 {
			return fmt.Sprintf(" — GitHub says to retry after %ds", secs)
		}
		return fmt.Sprintf(" — GitHub says to retry after %s", retryAfter)
	}
	if reset := strings.TrimSpace(apiErr.RateLimitReset); reset != "" {
		if epoch, err := strconv.ParseInt(reset, 10, 64); err == nil && epoch > 0 {
			if wait := time.Until(time.Unix(epoch, 0)); wait > 0 {
				if wait < time.Minute {
					return fmt.Sprintf(" — GitHub rate limit resets in about %ds", int(wait.Seconds()))
				}
				return fmt.Sprintf(" — GitHub rate limit resets in about %dm", int(wait.Minutes()))
			}
		}
	}
	return ""
}

// versionShapeRe is what a --to version looks like: digits and dots,
// optionally with a pre-release or build suffix (1.0.1, 1.0.1-rc.1,
// 1.0.1+build). A bare word like "abc" is not a version at all.
var versionShapeRe = regexp.MustCompile(`^\d+(\.\d+)*([-+][0-9A-Za-z.-]+)?$`)

// normalizeReleaseTag turns a user-supplied version ("1.0.1" or
// "v1.0.1") into the release tag form the GitHub API uses
// ("v1.0.1"). An empty string means "no specific version" and a
// bare "v" is rejected instead of silently becoming one.
func normalizeReleaseTag(version string) (string, error) {
	v := strings.TrimSpace(version)
	if v == "" {
		return "", nil
	}
	// Strip at most one leading "v": "v1.0.1" and "V1.0.1" are
	// fine, but "vv1.0" / "vV1.0" are typos, not versions.
	if strings.HasPrefix(v, "v") || strings.HasPrefix(v, "V") {
		v = v[1:]
	}
	if v == "" {
		return "", fmt.Errorf("invalid version %q: a version number is required after the \"v\"", version)
	}
	// A second leading "v" is a typo, not a version: "vv1.0" used to
	// become the tag "vv1.0", which no release ever carries.
	if strings.HasPrefix(v, "v") || strings.HasPrefix(v, "V") {
		return "", fmt.Errorf("invalid version %q: use a plain version number like 1.0.1", version)
	}
	if strings.ContainsAny(v, " /\\") {
		return "", fmt.Errorf("invalid version %q: use a plain version number like 1.0.1", version)
	}
	// The shape itself: "abc" used to become the tag "vabc" and fail
	// at the network lookup with a misleading token hint (P2-04) —
	// no token would help, because "abc" is not a version. Fail
	// locally, before any network call.
	if !versionShapeRe.MatchString(v) {
		return "", fmt.Errorf("invalid version %q: use a plain version number like 1.0.1", version)
	}
	return "v" + v, nil
}

func (u *UpgradeCommand) Run(force bool, token string, target string) int {
	// Inside the Android app the binary lives in the APK and
	// cannot swap itself, so the upgrade is a whole new APK:
	// download it, verify it, and let the app shell open the
	// Android installer (upgrade_app.go).
	if isAppTermuxEnv() {
		return u.runAppUpgrade(force, token, target)
	}
	// Plain Termux (Android without the app): no app shell to
	// install through, and the binary swap below cannot replace
	// a running Android binary in place either — refuse loudly
	// instead of downloading a binary it can never install.
	if runtime.GOOS == "android" {
		u.lgr.Err("`aixfy upgrade` is not available on Android outside the Aixfy app: the CLI cannot replace itself there. Install the new release from GitHub instead.")
		return 1
	}

	// --access-token wins; otherwise GH_TOKEN, then GITHUB_TOKEN
	// (see resolveGitHubToken). Resolved once, here, so the release
	// lookup and every asset download use the same token.
	token = resolveGitHubToken(token)

	targetTag, err := normalizeReleaseTag(target)
	if err != nil {
		u.lgr.Err(err.Error())
		return 1
	}

	currentVersion := "v" + utils.PackageVersion
	if targetTag != "" && !force {
		// Refuse a reinstall of the running version BEFORE any
		// network call, so the refusal also works offline or
		// rate-limited. Compare with the Maven comparator, not
		// strings: "1.0" and "1.0.0" are the same version.
		targetVer := resolver.ParseMavenVersion(strings.TrimPrefix(targetTag, "v"))
		if targetVer.Equal(resolver.ParseMavenVersion(utils.PackageVersion)) {
			// B8-07: an explicit --to install that is refused
			// as already-installed exits non-zero — a scripted
			// `upgrade --to X && echo installed` must not
			// proceed as if X were installed when nothing was.
			u.lgr.Info(fmt.Sprintf("You're already on version %s. Use `--force` to reinstall it.", currentVersion))
			return 1
		}
	}

	// One upgrade at a time: the swap below renames the running
	// binary, so a second upgrade must fail loudly instead of
	// racing it. The lock is taken after the same-version refusal
	// above, so a refused reinstall never blocks anyone.
	releaseLock, err := u.acquireUpgradeLock()
	if err != nil {
		u.lgr.Err(err.Error())
		return 1
	}
	defer releaseLock()

	// B4-L7: the upgrade swaps tool files one by one while any
	// project's build shells out to those jars, and the build lock
	// is per-project — it never sees the upgrade. The other half
	// of the protocol is in acquireBuildLock (a build registers a
	// marker, then refuses while this lock is held); this half
	// refuses the upgrade while any build marker is live, checked
	// here — after the lock is held, before any file is swapped
	// or any network call is made.
	if err := checkNoLiveBuildMarkers(u.fs.AIXFYHomeDir, "upgrading the tool tree"); err != nil {
		u.lgr.Err(err.Error())
		return 1
	}

	// C5-L4: refuse while an installer holds this install's
	// lock — the installer swaps the same binary and tool tree
	// the upgrade is about to swap. The installer probes the
	// upgrade lock the same way, and uninstall refuses while
	// either lock is held; what none of the three does is take
	// a single global lock, so two mutators started at the same
	// instant can still both pass their probes — the probes
	// catch sequential overlap, not a simultaneous start.
	if exePath, exeErr := os.Executable(); exeErr == nil {
		if held, owner := installerLockHeld(filepath.Dir(exePath)); held {
			lockDir := filepath.Dir(exePath) + ".lock"
			if owner != "" {
				u.lgr.Err(fmt.Sprintf("Another aixfy install is already running (lock %s, pid %s); wait for it to finish before upgrading, or delete %s if that install crashed", lockDir, owner, lockDir))
			} else {
				u.lgr.Err(fmt.Sprintf("Another aixfy install is already running (lock %s, no owner pid yet); wait for it to finish before upgrading, or delete %s if that install crashed", lockDir, lockDir))
			}
			return 1
		}
	}

	if targetTag != "" {
		u.lgr.Info(fmt.Sprintf("Checking for version %s...", targetTag))
	} else {
		u.lgr.Info("Checking for new version...")
	}

	// A specific version is fetched by tag; otherwise the latest
	// release, exactly as before. The mirror repo is tried first
	// and the source second (C5-L7) — the mirror is the ordered
	// update source, the source is only the fallback — so a
	// release missing from one repo still upgrades from the
	// other instead of failing as "not found".
	release, releaseRepo, err := fetchReleaseForRepos([]string{upgradeRepo, upgradeSourceRepo}, targetTag, token, httpClient)
	if err != nil {
		u.reportReleaseFetchError(err, targetTag, token)
		return 1
	}

	releaseVersion := release.TagName
	// Say which repo answered, so a source fallback is visible
	// instead of silent (C5-L7).
	if releaseRepo != upgradeRepo {
		u.lgr.Info(fmt.Sprintf("Using the release from %s (not found on %s).", releaseRepo, upgradeRepo))
	}
	releaseVer := resolver.ParseMavenVersion(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(releaseVersion), "v"), "V"))
	currentVer := resolver.ParseMavenVersion(utils.PackageVersion)

	if targetTag != "" {
		// GitHub tags are exact, so the returned tag should
		// always be the one asked for — but trust what was
		// asked, not a surprise, and say so if they differ.
		if releaseVersion != targetTag {
			u.lgr.Warn(fmt.Sprintf("Requested version %s but the API returned release %s — installing the returned release.", targetTag, releaseVersion))
		}
		// Compare versions, not tag strings: "1.0" and "1.0.0"
		// are the same version, and a requested older version
		// is a downgrade, not an upgrade.
		switch {
		case releaseVer.Equal(currentVer):
			if !force {
				// B8-07: same as the pre-network refusal above
				// — a --to install refused as already-installed
				// exits non-zero. This is the backstop for a
				// lookup that returns the running version
				// despite the pre-network check.
				u.lgr.Info(fmt.Sprintf("You're already on version %s. Use `--force` to reinstall it.", releaseVersion))
				return 1
			}
			u.lgr.Info(fmt.Sprintf("Reinstalling AIXFY %s (--force given).", releaseVersion))
		case releaseVer.LessThan(currentVer):
			u.lgr.Info(fmt.Sprintf("Installing AIXFY %s (downgrading from %s).", releaseVersion, currentVersion))
		default:
			u.lgr.Info(fmt.Sprintf("Installing AIXFY %s (current version is %s).", releaseVersion, currentVersion))
		}
	} else if releaseVer.Equal(currentVer) {
		// Deliberate, documented: a bare `upgrade` that finds
		// the running version already the latest is a successful
		// no-op (exit 0) — nothing was asked to install, so there
		// is nothing to refuse. Only an explicit `--to` refusal
		// (above) exits non-zero, because the user named a version
		// to install and nothing was installed.
		if !force {
			u.lgr.Info("You're already on the latest version of AIXFY. Use `--force` to upgrade anyway.")
			return 0
		}
	} else if releaseVer.LessThan(currentVer) {
		if !force {
			u.lgr.Info(fmt.Sprintf("The latest release %s is older than your current version %s — nothing to install. Use --to to install a specific version.", releaseVersion, currentVersion))
			return 0
		}
		u.lgr.Info(fmt.Sprintf("Installing AIXFY %s, which is older than your current version %s (--force given).", releaseVersion, currentVersion))
	} else {
		u.lgr.Info(fmt.Sprintf("A newer version is available: %s", releaseVersion))
	}

	archiveName, err := u.getArchiveName()
	if err != nil {
		u.lgr.Err(err.Error())
		return 1
	}
	manifestName := toolsManifestName(releaseVersion)
	toolsName := toolsArchiveName(releaseVersion)
	var downloadURL, checksumURL, manifestURL, manifestSigURL, toolsURL, toolsChecksumURL string
	for _, asset := range release.Assets {
		switch asset.Name {
		case archiveName:
			downloadURL = asset.URL
		case archiveName + ".sha256":
			checksumURL = asset.URL
		case manifestName:
			manifestURL = asset.URL
		case manifestName + ".sig":
			manifestSigURL = asset.URL
		case toolsName:
			toolsURL = asset.URL
		case toolsName + ".sha256":
			toolsChecksumURL = asset.URL
		}
	}

	if downloadURL == "" {
		if release.HTMLURL == "" {
			u.lgr.Err(fmt.Sprintf("Could not find release asset %s", archiveName))
		} else {
			u.lgr.Err(fmt.Sprintf("Could not find release asset %s at %s", archiveName, release.HTMLURL))
		}
		return 1
	}

	// Signed-era gate: when the installed tree carries a signed
	// tools manifest, a release shipping no manifest — or a
	// manifest with no signature — would silently strip the
	// layer-1 jar enforcement the install currently has. That
	// is a downgrade of the trust posture, so it needs the
	// same explicit --force an unverified checksum does. (The
	// version is frozen at 1.0.0 across replace releases, so
	// the installed signature, not the version number, is what
	// marks the signed era.)
	if _, err := os.Stat(filepath.Join(installLibRoot(u.fs), installedToolsManifestSigFile)); err == nil {
		if manifestURL == "" || manifestSigURL == "" {
			missing := manifestName
			if manifestURL != "" {
				missing = manifestName + ".sig"
			}
			if !force {
				u.lgr.Err(fmt.Sprintf("This release ships no %s, but the installed tree is signed — refusing to strip jar-security enforcement. Re-run with --force to install it anyway.", missing))
				return 1
			}
			u.lgr.Warn(fmt.Sprintf("This release ships no %s — installing over a signed tree because --force was given; jar-security enforcement will be reduced.", missing))
		}
	}

	u.lgr.Info(fmt.Sprintf("Downloading %s...", archiveName))
	tempDir := filepath.Join(u.fs.AIXFYHomeDir, "temp")
	if err := os.MkdirAll(tempDir, 0755); err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to create temp dir %s: %v", tempDir, err))
		return 1
	}
	archivePath := filepath.Join(tempDir, archiveName)
	extractDir := filepath.Join(tempDir, "extracted")
	// A failed upgrade must not leave the downloaded archive (or
	// the extracted tree) behind in the temp dir: the failure
	// paths below — extraction, missing executable, binary swap —
	// used to return without removing them, leaking a multi-MB
	// archive per failed run. downloadFile already removes a
	// partial download itself; this covers everything after it.
	// (The pattern mirrors downloadFile's failed-flag defer.)
	upgradeFailed := true
	defer func() {
		if upgradeFailed {
			os.Remove(archivePath)
			os.RemoveAll(extractDir)
		}
	}()

	if err := u.downloadFile(downloadURL, archivePath, token); err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to download update: %v", err))
		return 1
	}

	// Verify the download against the release's SHA-256 checksum file
	// before replacing the running binary. A mismatch means the download
	// is corrupt or tampered with — abort instead of installing it.
	// With no checksum file at all, refuse to install silently: the
	// user must opt in with --force, knowing it is unverified.
	if checksumURL != "" {
		if err := u.verifyChecksum(archivePath, checksumURL, token); err != nil {
			u.lgr.Err(fmt.Sprintf("Checksum verification failed: %v", err))
			os.Remove(archivePath)
			return 1
		}
	} else if !force {
		u.lgr.Err(fmt.Sprintf("No %s checksum found in the release — refusing to install an unverified download. Re-run with --force to install it anyway.", archiveName+".sha256"))
		os.Remove(archivePath)
		return 1
	} else {
		u.lgr.Warn(fmt.Sprintf("No %s checksum found in the release — installing UNVERIFIED because --force was given.", archiveName+".sha256"))
	}

	// Tool files: the manifest (a few KB) says whether anything under
	// the install root changed at all, so the ~300 MB tools archive is only
	// downloaded when it must be. The tool update runs BEFORE the
	// binary swap, and every replaced file is backed up first, so a
	// failure at any point rolls the whole update back — binary and
	// tools together — instead of leaving a new binary on old tools
	// (or vice versa).
	libRoot := installLibRoot(u.fs)
	// An unmigrated old-layout install (tool dirs under lib/) is
	// moved to the new layout first, so the manifest comparison
	// below sees the new tree. The migration is idempotent and
	// never clobbers: see migrateOldLayout. The root is
	// re-resolved afterwards — it changes when the tree moves.
	if manifestURL != "" {
		if migrated, err := migrateOldLayout(u.fs.AIXFYHomeDir); err != nil {
			u.lgr.Err(fmt.Sprintf("Failed to migrate the old install layout: %v", err))
			os.Remove(archivePath)
			return 1
		} else if migrated {
			u.lgr.Info("Migrated the install to the new layout (platform/, runtime/, compilers/, optimizers/, tools/).")
			libRoot = installLibRoot(u.fs)
		}
	}
	// Unique backup dir per run: the fixed name meant a backup
	// left by a crashed upgrade sat in temp/ indefinitely and a
	// later rollback could restore those stale files over the
	// current tree. MkdirTemp makes the name unguessable and
	// collision-free; the defer cleans it on every path (the
	// explicit RemoveAll calls below stay as early cleanup).
	toolsBackupDir, err := os.MkdirTemp(tempDir, "tools-backup-*")
	if err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to create tools backup dir: %v", err))
		os.Remove(archivePath)
		return 1
	}
	defer os.RemoveAll(toolsBackupDir)
	var toolChanges *toolChangeSet
	var appliedTools []string
	if manifestURL == "" {
		// Releases predating the tools manifest carry the binary
		// only: leave the tool files exactly as they are.
		u.lgr.Info("This release has no tools manifest — tool files left as-is.")
	} else {
		// The manifest signature is verified inside
		// downloadToolsManifest before the manifest is trusted at
		// all: a bad signature refuses the upgrade outright. A
		// missing .sig (old release) only warns — the jars are
		// still hash-checked against the manifest itself, and the
		// download was checksum-verified above.
		manifest, manifestRaw, manifestSig, manifestSigPresent, err := u.downloadToolsManifest(manifestURL, manifestSigURL, token, releaseVersion)
		if err != nil {
			u.lgr.Err(fmt.Sprintf("Failed to download tools manifest: %v", err))
			os.Remove(archivePath)
			return 1
		}
		toolChanges, err = selectToolChanges(libRoot, manifest)
		if err != nil {
			u.lgr.Err(fmt.Sprintf("Failed to compare tool files: %v", err))
			os.Remove(archivePath)
			return 1
		}
		if len(toolChanges.Changed) == 0 && len(toolChanges.Stale) == 0 {
			u.lgr.Info(fmt.Sprintf("Tool files already up to date (%d file(s) unchanged).", toolChanges.Unchanged))
			// FP1-3: a fresh install has every tool file the
			// manifest lists but no installed manifest (+sig) at
			// all, so layer-1 jar enforcement never activates.
			// Install the manifest whenever the installed one is
			// missing or differs from the downloaded one, even
			// with zero file changes — no tools archive download
			// is needed for it, and applyToolUpdateWithSig with
			// the empty change set writes exactly the manifest
			// (+sig) and nothing else (its rollback below covers
			// the manifest too).
			if installedManifestDiffers(libRoot, manifestRaw, manifestSig, manifestSigPresent) {
				u.lgr.Info("Installing the tools manifest (tool files unchanged, manifest missing or outdated)...")
				appliedTools, err = applyToolUpdateWithSig(libRoot, "", toolsBackupDir, manifest, manifestRaw, toolChanges, manifestSig, manifestSigPresent)
				if err != nil {
					u.lgr.Err(fmt.Sprintf("Tool manifest install failed: %v", err))
					restoreToolBackup(libRoot, toolsBackupDir, appliedTools)
					os.RemoveAll(toolsBackupDir)
					os.Remove(archivePath)
					return 1
				}
			}
		} else {
			if toolsURL == "" {
				u.lgr.Err(fmt.Sprintf("Tool files changed in %s but the release has no %s asset — aborting before anything is replaced.", releaseVersion, toolsName))
				os.Remove(archivePath)
				return 1
			}
			u.lgr.Info(fmt.Sprintf("Downloading %s (%d tool file(s) changed)...", toolsName, len(toolChanges.Changed)))
			toolsPath := filepath.Join(tempDir, toolsName)
			if err := u.downloadFile(toolsURL, toolsPath, token); err != nil {
				u.lgr.Err(fmt.Sprintf("Failed to download tool files: %v", err))
				os.Remove(archivePath)
				return 1
			}
			if toolsChecksumURL != "" {
				if err := u.verifyChecksum(toolsPath, toolsChecksumURL, token); err != nil {
					u.lgr.Err(fmt.Sprintf("Tool archive checksum verification failed: %v", err))
					os.Remove(toolsPath)
					os.Remove(archivePath)
					return 1
				}
			} else if !force {
				u.lgr.Err(fmt.Sprintf("No %s checksum found in the release — refusing to install unverified tool files. Re-run with --force to install them anyway.", toolsName+".sha256"))
				os.Remove(toolsPath)
				os.Remove(archivePath)
				return 1
			} else {
				u.lgr.Warn(fmt.Sprintf("No %s checksum found in the release — installing UNVERIFIED tool files because --force was given.", toolsName+".sha256"))
			}
			toolsExtractDir := filepath.Join(tempDir, "tools-extracted")
			os.RemoveAll(toolsExtractDir)
			if err := utils.Unzip(toolsPath, toolsExtractDir); err != nil {
				u.lgr.Err(fmt.Sprintf("Tool archive extraction failed: %v", err))
				os.Remove(toolsPath)
				os.Remove(archivePath)
				return 1
			}
			appliedTools, err = applyToolUpdateWithSig(libRoot, toolsExtractDir, toolsBackupDir, manifest, manifestRaw, toolChanges, manifestSig, manifestSigPresent)
			os.Remove(toolsPath)
			os.RemoveAll(toolsExtractDir)
			if err != nil {
				u.lgr.Err(fmt.Sprintf("Tool update failed: %v", err))
				restoreToolBackup(libRoot, toolsBackupDir, appliedTools)
				os.RemoveAll(toolsBackupDir)
				os.Remove(archivePath)
				return 1
			}
		}
	}

	u.lgr.Info(fmt.Sprintf("Extracting %s...", archiveName))
	os.RemoveAll(extractDir)
	if err := utils.Unzip(archivePath, extractDir); err != nil {
		u.lgr.Err(fmt.Sprintf("Extraction failed: %v", err))
		if toolChanges != nil {
			restoreToolBackup(libRoot, toolsBackupDir, appliedTools)
			os.RemoveAll(toolsBackupDir)
		}
		return 1
	}

	exeName := "aixfy"
	if runtime.GOOS == "windows" {
		exeName = "aixfy.exe"
	}

	newExePath := filepath.Join(extractDir, exeName)
	if _, err := os.Stat(newExePath); os.IsNotExist(err) {
		u.lgr.Err(fmt.Sprintf("Could not locate extracted executable %s", exeName))
		if toolChanges != nil {
			restoreToolBackup(libRoot, toolsBackupDir, appliedTools)
			os.RemoveAll(toolsBackupDir)
		}
		return 1
	}

	currentExe, err := os.Executable()
	if err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to determine running executable: %v", err))
		if toolChanges != nil {
			restoreToolBackup(libRoot, toolsBackupDir, appliedTools)
			os.RemoveAll(toolsBackupDir)
		}
		return 1
	}

	// Rename currently running executable in its same directory to avoid cross-device partition errors
	oldExePath := currentExe + ".old"
	_ = os.Remove(oldExePath) // remove previous leftovers if any
	if err := os.Rename(currentExe, oldExePath); err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to move active binary: %v", err))
		if toolChanges != nil {
			restoreToolBackup(libRoot, toolsBackupDir, appliedTools)
			os.RemoveAll(toolsBackupDir)
		}
		return 1
	}

	// Copy new executable into place
	if err := copyFile(newExePath, currentExe); err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to copy new binary: %v", err))
		// Attempt rollback
		_ = os.Rename(oldExePath, currentExe)
		if toolChanges != nil {
			restoreToolBackup(libRoot, toolsBackupDir, appliedTools)
			os.RemoveAll(toolsBackupDir)
		}
		return 1
	}

	if runtime.GOOS != "windows" {
		if err := os.Chmod(currentExe, 0755); err != nil {
			u.lgr.Warn(fmt.Sprintf("Warning: failed to set executable permissions: %v", err))
		}
	}

	// Attempt to clean up old binary. On Windows, this will fail because it is currently executing, which is expected.
	// On Unix, it will succeed immediately.
	_ = os.Remove(oldExePath)

	// The update succeeded: the tool backup is no longer needed.
	os.RemoveAll(toolsBackupDir)

	// Clean up
	os.RemoveAll(extractDir)
	os.Remove(archivePath)
	upgradeFailed = false

	fmt.Printf("%s! AIXFY %s has been installed. 🎉\n\n", color.GreenString("Success"), releaseVersion)
	if len(appliedTools) > 0 {
		fmt.Printf("Updated tool files:\n")
		for _, name := range appliedTools {
			fmt.Printf("  - %s\n", name)
		}
		fmt.Printf("\n")
	} else if toolChanges != nil {
		fmt.Printf("Tool files: already up to date (%d file(s) unchanged).\n\n", toolChanges.Unchanged)
	}
	fmt.Printf("Now, run %s to re-sync updated dependencies.\n\n", color.BlueString("aixfy sync"))
	if release.HTMLURL != "" {
		fmt.Printf("Check out the changelog for this release at: %s\n\n", release.HTMLURL)
	}

	return 0
}

// downloadToolsManifest fetches and parses a release's tools manifest.
// It also fetches the detached manifest signature (sigURL, empty when
// the release ships none) and verifies it over the exact manifest
// bytes before trusting the manifest at all. It returns the manifest,
// the raw signature bytes, and whether a signature was present:
//   - signature present and valid → trusted, sig returned for storage.
//   - signature present and INVALID → error, the upgrade refuses.
//   - signature absent (old release) → a loud warning, and the caller
//     proceeds: the jars are still hash-checked against the manifest,
//     and the download itself was checksum-verified by the caller.
//
// downloadToolsManifest fetches the release tools manifest and,
// when the release ships one, its detached Ed25519 signature.
// The signature is verified over the exact downloaded bytes
// before the manifest is trusted at all. It returns the parsed
// manifest, the raw downloaded bytes (installed verbatim by
// applyToolUpdateWithSig — the .sig covers those exact bytes),
// the signature bytes, and whether the release shipped one.
func (u *UpgradeCommand) downloadToolsManifest(url, sigURL, token, expectedVersion string) (*toolsManifest, []byte, []byte, bool, error) {
	resp, err := u.getWithToken(url, token)
	if err != nil {
		return nil, nil, nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, nil, false, fmt.Errorf("bad status: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSmallDownloadBytes+1))
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("the tools manifest download did not finish — check the connection and try the upgrade again")
	}
	if int64(len(data)) > maxSmallDownloadBytes {
		return nil, nil, nil, false, fmt.Errorf("tools manifest exceeds the %d-byte limit", maxSmallDownloadBytes)
	}
	var m toolsManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, nil, nil, false, fmt.Errorf("failed to decode tools manifest: %w", err)
	}
	if len(m.Files) == 0 {
		return nil, nil, nil, false, fmt.Errorf("tools manifest lists no files")
	}
	// R2-J5: the downloaded manifest's version must match the
	// release tag being installed. A validly-signed wrong-version
	// manifest used to install the wrong tool tree under the new
	// binary with zero complaint. Compare versions, not tag
	// strings ("1.0" == "1.0.0"), like the release-version
	// comparison in Run. A manifest with no version at all (old
	// release) only warns: there is nothing to compare against.
	if strings.TrimSpace(m.Version) == "" {
		u.lgr.Warn("Downloaded tools manifest carries no version — cannot check it against the release being installed; proceeding with the manifest as-is.")
	} else if !toolsManifestVersionMatches(m.Version, expectedVersion) {
		return nil, nil, nil, false, fmt.Errorf("tools manifest version %q does not match the release being installed (%s) — refusing to install the wrong tool tree", m.Version, expectedVersion)
	}
	if sigURL == "" {
		u.lgr.Warn("This release ships no tools-manifest signature (.sig) — the manifest is UNVERIFIED (jars are still hash-checked against it). Upgrade to a signed release when one is available.")
		return &m, data, nil, false, nil
	}
	sigResp, err := u.getWithToken(sigURL, token)
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("failed to download tools manifest signature: %w", err)
	}
	defer sigResp.Body.Close()
	if sigResp.StatusCode != http.StatusOK {
		return nil, nil, nil, false, fmt.Errorf("tools manifest signature download returned status %s", sigResp.Status)
	}
	sig, err := io.ReadAll(io.LimitReader(sigResp.Body, maxSmallDownloadBytes+1))
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("the tools manifest signature download did not finish — check the connection and try the upgrade again")
	}
	if int64(len(sig)) > maxSmallDownloadBytes {
		return nil, nil, nil, false, fmt.Errorf("tools manifest signature exceeds the %d-byte limit", maxSmallDownloadBytes)
	}
	if err := jarsecurity.VerifyManifestSignature(data, string(sig)); err != nil {
		return nil, nil, nil, false, fmt.Errorf("tools manifest signature verification failed — refusing an untrusted manifest: %w", err)
	}
	return &m, data, sig, true, nil
}

// toolsManifestVersionMatches compares a downloaded tools
// manifest's version against the release tag being installed.
// Versions are compared, not tag strings: "v1.0" and "1.0.0" are
// the same version. An empty expected tag means "nothing to
// compare against" and matches (the caller always passes the
// release tag; this only guards a future caller that does not).
func toolsManifestVersionMatches(manifestVersion, expectedTag string) bool {
	if strings.TrimSpace(expectedTag) == "" {
		return true
	}
	want := resolver.ParseMavenVersion(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(expectedTag), "v"), "V"))
	got := resolver.ParseMavenVersion(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(manifestVersion), "v"), "V"))
	return got.Equal(want)
}

// getWithToken fetches a URL, sending the GitHub token when one was
// given. Private repos need it: without it, GitHub answers 404 for both
// the release API and the asset download links. The octet-stream Accept
// header makes the API asset endpoint return the file bytes (via a
// redirect to signed storage) instead of JSON metadata about the asset.
func (u *UpgradeCommand) getWithToken(url, token string) (*http.Response, error) {
	// The small downloads (manifest, signature, checksums)
	// retry a dropped request or a temporary GitHub 5xx like
	// every other GitHub call.
	return u.getWithTokenAttempts(url, token, httpClient, githubAttempts)
}

// getWithTokenClient is getWithToken with an explicit HTTP client: the
// small requests use the 30s API client, the large archive downloads
// use the long-timeout download client (see httpDownloadClient).
// Archive downloads pass through here with one try: downloadFile
// already retries the whole transfer once, body included.
func (u *UpgradeCommand) getWithTokenClient(url, token string, client *http.Client) (*http.Response, error) {
	return u.getWithTokenAttempts(url, token, client, 1)
}

func (u *UpgradeCommand) getWithTokenAttempts(url, token string, client *http.Client, attempts int) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequest("GET", url, nil)
		if err != nil {
			return nil, err
		}
		if token != "" {
			req.Header.Set("Authorization", "token "+token)
		}
		req.Header.Set("Accept", "application/octet-stream")
		resp, err := client.Do(req)
		if err != nil {
			if attempt+1 < attempts && transientNetworkError(err) {
				githubWaitBeforeRetry(attempt, nil)
				continue
			}
			if transientNetworkError(err) {
				return nil, errGitHubUnreachable
			}
			return nil, err
		}
		if attempt+1 < attempts && retryableGitHubStatus(resp.StatusCode) {
			header := resp.Header
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			githubWaitBeforeRetry(attempt, header)
			continue
		}
		return resp, nil
	}
}

// downloadFile downloads one archive with a no-byte stall
// watchdog and one bounded retry: a stalled or truncated
// transfer is retried once from scratch, and a second failure
// surfaces loudly. Bytes flowing steadily never trip the
// watchdog, however slow the link.
func (u *UpgradeCommand) downloadFile(url string, dest string, token string) error {
	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		err := u.downloadFileOnce(url, dest, token)
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt == 1 && u.lgr != nil {
			u.lgr.Warn(fmt.Sprintf("Download of %s failed (%v) — retrying once.", filepath.Base(dest), err))
		}
	}
	return lastErr
}

func (u *UpgradeCommand) downloadFileOnce(url string, dest string, token string) error {
	// Large archives (the tools zip is ~350 MB) download through
	// the download client: the 30s API client cannot fetch them
	// on a normal connection (see httpDownloadClient).
	resp, err := u.getWithTokenClient(url, token, httpDownloadClient)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bad status: %s", resp.Status)
	}

	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	// A failed download must not leave a partial archive behind for
	// a later step to mistake for a good one.
	failed := true
	defer func() {
		out.Close()
		if failed {
			_ = os.Remove(dest)
		}
	}()

	// The download used to run in total silence: a ~350 MB archive
	// on a slow link showed one "Downloading ..." line and then
	// nothing — no progress, no time, not even a heartbeat (this
	// runs outside any task). The progress reader below renders
	// one throttled live line while it reads ("Downloading <name>
	// · X/Y MB (P%) · Z/s", the sync trackers' shape) and the
	// finish line names the size and the time it took. A nil
	// logger disables it entirely (tests build UpgradeCommand
	// without one); on failure the caller's error line ends the
	// live line, and no finish line prints.
	name := filepath.Base(dest)
	progress := newUpgradeDownloadProgress(u.lgr, name, resp.ContentLength)
	// Stall watchdog: track the last byte's arrival and close
	// the body when it is older than the stall timeout — the
	// close unblocks the copy, and the error names the stall
	// instead of hanging on a silent connection.
	stall := &stallWatchReader{r: resp.Body}
	stall.lastByteNano.Store(time.Now().UnixNano())
	stallTimeout := upgradeDownloadStallTimeout
	done := make(chan struct{})
	defer close(done)
	var stallFired atomic.Bool
	go func() {
		interval := stallTimeout / 4
		if interval > time.Second {
			interval = time.Second
		}
		if interval < 10*time.Millisecond {
			interval = 10 * time.Millisecond
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if time.Since(time.Unix(0, stall.lastByteNano.Load())) > stallTimeout {
					stallFired.Store(true)
					resp.Body.Close()
					return
				}
			}
		}
	}()
	body := io.Reader(stall)
	if progress != nil {
		body = progress.reader(body)
	}
	started := time.Now()

	// Verify the size before the caller installs anything: a
	// truncated download used to be written and installed as-is.
	// C3-L6: cap the total bytes read, even when the length is
	// unknown (a chunked response skips the Content-Length check
	// below entirely) — the LimitReader stops the copy at the cap
	// instead of filling the disk first.
	n, err := io.Copy(out, io.LimitReader(body, maxArchiveDownloadBytes+1))
	if err != nil {
		if stallFired.Load() {
			return fmt.Errorf("download stalled: %s — no bytes received for %s (%s received)", name, stallTimeout, formatBytes(n))
		}
		return err
	}
	if n > maxArchiveDownloadBytes {
		return fmt.Errorf("download exceeds the %d-byte limit", maxArchiveDownloadBytes)
	}
	if resp.ContentLength > 0 && n != resp.ContentLength {
		return fmt.Errorf("download is truncated: got %d bytes, expected %d", n, resp.ContentLength)
	}
	if progress != nil {
		progress.finish(n, time.Since(started))
	}
	failed = false
	return nil
}

// stallWatchReader records when the last byte arrived, for the
// downloadFile stall watchdog.
type stallWatchReader struct {
	r            io.Reader
	lastByteNano atomic.Int64
}

func (s *stallWatchReader) Read(b []byte) (int, error) {
	n, err := s.r.Read(b)
	if n > 0 {
		s.lastByteNano.Store(time.Now().UnixNano())
	}
	return n, err
}

// upgradeDownloadProgress renders one archive download's live
// progress and its finish line: the sync trackers' shape, for the
// upgrade path that never had a tracker. The live line shows the
// file name, MB so far over the total (when the server sent a
// Content-Length), the percent, and the speed so far; the finish
// line names the size and the time the download took, so a slow
// archive is visible at a glance instead of hidden inside the
// upgrade's total time.
type upgradeDownloadProgress struct {
	lgr        *services.Logger
	live       bool // lgr.LiveProgress()
	name       string
	total      int64 // -1/0 when the server sent no Content-Length
	started    time.Time
	downloaded int64
	lastRender time.Time
}

func newUpgradeDownloadProgress(lgr *services.Logger, name string, total int64) *upgradeDownloadProgress {
	if lgr == nil {
		return nil
	}
	return &upgradeDownloadProgress{
		lgr:     lgr,
		live:    lgr.LiveProgress(),
		name:    name,
		total:   total,
		started: time.Now(),
	}
}

// reader wraps the response body: each Read counts the bytes and
// refreshes the live line at most every ~200ms (a TTY rewrite) —
// on a pipe the logger throttles it further to one full line per
// ~2s, so a fast download never floods the terminal.
func (p *upgradeDownloadProgress) reader(r io.Reader) io.Reader {
	return &upgradeProgressReader{p: p, r: r}
}

type upgradeProgressReader struct {
	p *upgradeDownloadProgress
	r io.Reader
}

func (pr *upgradeProgressReader) Read(b []byte) (int, error) {
	n, err := pr.r.Read(b)
	if n > 0 {
		pr.p.downloaded += int64(n)
		pr.p.render()
	}
	return n, err
}

// render refreshes the live line, throttled: the same ~200ms
// floor the sync trackers use, so a TTY rewrite stays readable
// and a pipe stays at the logger's own ~2s throttle.
func (p *upgradeDownloadProgress) render() {
	now := time.Now()
	if !p.lastRender.IsZero() && now.Sub(p.lastRender) < 200*time.Millisecond {
		return
	}
	p.lastRender = now
	var sb strings.Builder
	fmt.Fprintf(&sb, "Downloading %s", p.name)
	if p.total > 0 {
		// Clamped: a server sending more than Content-Length
		// (the download then fails the truncation check) must
		// never show 105% on the live line first.
		pct := p.downloaded * 100 / p.total
		if pct > 100 {
			pct = 100
		}
		fmt.Fprintf(&sb, " · %s/%s (%d%%)", formatBytes(p.downloaded), formatBytes(p.total), pct)
	} else if p.downloaded > 0 {
		fmt.Fprintf(&sb, " · %s", formatBytes(p.downloaded))
	}
	if elapsed := time.Since(p.started); elapsed >= 100*time.Millisecond && p.downloaded > 0 {
		fmt.Fprintf(&sb, " · %s/s", formatBytes(p.downloaded*int64(time.Second)/int64(elapsed)))
	}
	if p.live {
		p.lgr.Progress(sb.String())
		return
	}
	p.lgr.ProgressThrottled(sb.String())
}

// finish ends the download: it clears the live line and prints
// the one-line summary — size and time — on both TTY and pipe.
func (p *upgradeDownloadProgress) finish(n int64, took time.Duration) {
	summary := fmt.Sprintf("Downloaded %s (%s) in %s", p.name, formatBytes(n), took.Round(100*time.Millisecond))
	if p.live {
		p.lgr.ProgressDone(summary)
		return
	}
	p.lgr.Info(summary)
}

// verifyChecksum downloads the expected SHA-256 (a "<sha256>  <filename>"
// or bare "<sha256>" text file) and compares it against the file at path.
func (u *UpgradeCommand) verifyChecksum(path, checksumURL, token string) error {
	resp, err := u.getWithToken(checksumURL, token)
	if err != nil {
		return fmt.Errorf("failed to download checksum: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("checksum download returned status %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSmallDownloadBytes+1))
	if err != nil {
		return fmt.Errorf("the checksum download did not finish — check the connection and try the upgrade again")
	}
	if int64(len(data)) > maxSmallDownloadBytes {
		return fmt.Errorf("checksum file exceeds the %d-byte limit", maxSmallDownloadBytes)
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return fmt.Errorf("checksum file is empty")
	}
	expectedHash := strings.ToLower(fields[0])

	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("failed to hash download: %w", err)
	}
	actualHash := hex.EncodeToString(h.Sum(nil))
	if actualHash != expectedHash {
		return fmt.Errorf("SHA-256 mismatch: expected %s, got %s", expectedHash, actualHash)
	}
	return nil
}

// getArchiveName returns the release asset for this machine, e.g.
// AIXFY-arm64-apple-darwin.zip on Apple Silicon. It errors on an
// unknown OS/arch instead of silently handing out a wrong binary (the
// old code returned the Linux x86_64 zip for everything else, which
// cannot execute on e.g. Linux arm64).
func (u *UpgradeCommand) getArchiveName() (string, error) {
	var archName string
	switch runtime.GOARCH {
	case "amd64":
		archName = "x86_64"
	case "arm64":
		archName = "arm64"
	default:
		return "", fmt.Errorf("no AIXFY release for your architecture (%s/%s) — download one from https://github.com/%s/releases", runtime.GOOS, runtime.GOARCH, upgradeRepo)
	}
	switch runtime.GOOS {
	case "windows":
		return "AIXFY-" + archName + "-windows.zip", nil
	case "linux":
		return "AIXFY-" + archName + "-linux.zip", nil
	case "darwin":
		// Standard Mac release format
		return "AIXFY-" + archName + "-apple-darwin.zip", nil
	case "android":
		// Termux on Android (arm64): the release script builds
		// AIXFY-arm64-android.zip with GOOS=android for it.
		return "AIXFY-" + archName + "-android.zip", nil
	default:
		return "", fmt.Errorf("no AIXFY release for your operating system (%s/%s) — download one from https://github.com/%s/releases", runtime.GOOS, runtime.GOARCH, upgradeRepo)
	}
}
