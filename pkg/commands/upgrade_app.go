package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aixfy/pkg/resolver"
	"aixfy/pkg/utils"
)

// `aixfy upgrade` inside the Android app: the CLI binary lives in
// the APK and cannot swap itself, so the app upgrade is a whole
// new APK. This path reads the same GitHub releases the desktop
// upgrade reads (mirror first, source fallback), downloads the
// release's aixfy-android-<version>.apk asset with the same
// progress/retry/stall handling, verifies it against the release
// .sha256, and leaves an install request for the app shell
// (app_request.go), which opens the Android installer. Version
// semantics mirror the desktop exactly: a bare upgrade already on
// the latest version is a successful no-op, --to the running
// version is refused without --force, and --force reinstalls —
// which is also how a same-version replace release is picked up.
//
// The downloaded APK is kept in filesDir/updates: if Android first
// sends the user to allow installs from Aixfy, the re-run finds
// the verified APK already there and does not download it again.

// appApkAssetName is the release asset for the app APK of a tag:
// scripts/release.sh publishes aixfy-android-<tag>.apk (+ .sha256)
// next to the OS archives.
func appApkAssetName(tag string) string {
	return "aixfy-android-" + tag + ".apk"
}

// findAppApkAsset picks the APK asset (and its checksum asset)
// from a release: the exact aixfy-android-<tag>.apk name first,
// else any aixfy-android-*.apk the release carries. The bundle
// zip (aixfy-android-bundle.zip) never matches — it is not
// installable. Returns "" names when the release has no APK.
func findAppApkAsset(release *GitHubRelease) (apkName, apkURL, checksumURL string) {
	want := appApkAssetName(release.TagName)
	for _, asset := range release.Assets {
		if asset.Name == want {
			apkName, apkURL = asset.Name, asset.URL
			break
		}
	}
	if apkName == "" {
		for _, asset := range release.Assets {
			if strings.HasPrefix(asset.Name, "aixfy-android-") &&
				strings.HasSuffix(asset.Name, ".apk") {
				apkName, apkURL = asset.Name, asset.URL
				break
			}
		}
	}
	if apkName == "" {
		return "", "", ""
	}
	for _, asset := range release.Assets {
		if asset.Name == apkName+".sha256" {
			checksumURL = asset.URL
			break
		}
	}
	return apkName, apkURL, checksumURL
}

func (u *UpgradeCommand) runAppUpgrade(force bool, token string, target string) int {
	token = resolveGitHubToken(token)

	targetTag, err := normalizeReleaseTag(target)
	if err != nil {
		u.lgr.Err(err.Error())
		return 1
	}

	currentVersion := "v" + utils.PackageVersion
	if targetTag != "" && !force {
		// Same pre-network refusal as the desktop: reinstalling
		// the running version needs --force, and the refusal
		// exits non-zero (B8-07).
		targetVer := resolver.ParseMavenVersion(strings.TrimPrefix(targetTag, "v"))
		if targetVer.Equal(resolver.ParseMavenVersion(utils.PackageVersion)) {
			u.lgr.Info(fmt.Sprintf("You're already on version %s. Use `--force` to reinstall it.", currentVersion))
			return 1
		}
	}

	// One upgrade at a time, same lock as the desktop: two runs
	// would race on the same downloaded APK file.
	releaseLock, err := u.acquireUpgradeLock()
	if err != nil {
		u.lgr.Err(err.Error())
		return 1
	}
	defer releaseLock()

	if targetTag != "" {
		u.lgr.Info(fmt.Sprintf("Checking for version %s...", targetTag))
	} else {
		u.lgr.Info("Checking for new version...")
	}
	release, releaseRepo, err := fetchReleaseForRepos(
		[]string{upgradeRepo, upgradeSourceRepo}, targetTag, token, httpClient)
	if err != nil {
		u.reportReleaseFetchError(err, targetTag, token)
		return 1
	}
	if releaseRepo != upgradeRepo {
		u.lgr.Info(fmt.Sprintf("Using the release from %s (not found on %s).", releaseRepo, upgradeRepo))
	}

	releaseVersion := release.TagName
	releaseVer := resolver.ParseMavenVersion(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(releaseVersion), "v"), "V"))
	currentVer := resolver.ParseMavenVersion(utils.PackageVersion)
	switch {
	case targetTag != "" && releaseVer.Equal(currentVer):
		if !force {
			u.lgr.Info(fmt.Sprintf("You're already on version %s. Use `--force` to reinstall it.", releaseVersion))
			return 1
		}
		u.lgr.Info(fmt.Sprintf("Reinstalling AIXFY %s (--force given).", releaseVersion))
	case targetTag == "" && releaseVer.Equal(currentVer):
		if !force {
			u.lgr.Info("You're already on the latest version of AIXFY. Use `--force` to upgrade anyway.")
			return 0
		}
		u.lgr.Info(fmt.Sprintf("Reinstalling AIXFY %s (--force given).", releaseVersion))
	case releaseVer.LessThan(currentVer):
		if targetTag == "" && !force {
			u.lgr.Info(fmt.Sprintf("The latest release %s is older than your current version %s — nothing to install. Use --to to install a specific version.", releaseVersion, currentVersion))
			return 0
		}
		u.lgr.Info(fmt.Sprintf("Installing AIXFY %s (downgrading from %s) — Android may refuse a downgrade.", releaseVersion, currentVersion))
	default:
		u.lgr.Info(fmt.Sprintf("A newer version is available: %s (current version is %s).", releaseVersion, currentVersion))
	}

	apkName, apkURL, checksumURL := findAppApkAsset(release)
	if apkName == "" {
		want := appApkAssetName(releaseVersion)
		if release.HTMLURL == "" {
			u.lgr.Err(fmt.Sprintf("Release %s has no Android app package (%s) — nothing to install in the app.", releaseVersion, want))
		} else {
			u.lgr.Err(fmt.Sprintf("Release %s has no Android app package (%s) at %s — nothing to install in the app.", releaseVersion, want, release.HTMLURL))
		}
		return 1
	}
	if checksumURL == "" && !force {
		u.lgr.Err(fmt.Sprintf("No %s checksum found in the release — refusing to install an unverified download. Re-run with --force to install it anyway.", apkName+".sha256"))
		return 1
	}

	updatesDir, err := appUpdatesDir()
	if err != nil {
		u.lgr.Err(err.Error())
		return 1
	}
	if err := os.MkdirAll(updatesDir, 0755); err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to create the updates directory %s: %v", updatesDir, err))
		return 1
	}
	apkPath := filepath.Join(updatesDir, apkName)

	// A kept APK from an earlier run (the install-permission
	// detour, or a cancelled installer) is reused when it still
	// verifies against the release checksum — no second download
	// of a several-hundred-MB file. A kept file that does not
	// verify is deleted and downloaded fresh.
	reuse := false
	if _, err := os.Stat(apkPath); err == nil {
		if checksumURL != "" {
			if err := u.verifyChecksum(apkPath, checksumURL, token); err == nil {
				reuse = true
			} else {
				u.lgr.Warn(fmt.Sprintf("The already-downloaded %s does not match the release checksum — downloading it again.", apkName))
				os.Remove(apkPath)
			}
		} else {
			// No checksum to verify against, and --force was
			// given (checked above): reuse is as unverified as
			// a fresh download would be.
			reuse = true
		}
	}
	if reuse {
		u.lgr.Info(fmt.Sprintf("Using the already-downloaded %s.", apkName))
	} else {
		u.lgr.Info(fmt.Sprintf("Downloading %s...", apkName))
		partPath := apkPath + ".part"
		if err := u.downloadFile(apkURL, partPath, token); err != nil {
			u.lgr.Err(fmt.Sprintf("Failed to download update: %v", err))
			return 1
		}
		if checksumURL != "" {
			if err := u.verifyChecksum(partPath, checksumURL, token); err != nil {
				u.lgr.Err(fmt.Sprintf("Checksum verification failed: %v", err))
				os.Remove(partPath)
				return 1
			}
			u.lgr.Info("Checksum verified (SHA-256).")
		} else {
			u.lgr.Warn(fmt.Sprintf("No %s checksum found in the release — installing UNVERIFIED because --force was given.", apkName+".sha256"))
		}
		if err := os.Rename(partPath, apkPath); err != nil {
			u.lgr.Err(fmt.Sprintf("Failed to save the downloaded update to %s: %v", apkPath, err))
			os.Remove(partPath)
			return 1
		}
	}

	// Hand over to the shell: it opens the Android installer for
	// this APK when this process exits. Exit 0 here means the
	// request was handed over, not that the install finished —
	// Android's installer screen is the confirmation.
	if err := writeAppRequest(appRequest{
		Action:  appActionInstallApk,
		ApkPath: apkPath,
		Version: releaseVersion,
	}); err != nil {
		u.lgr.Err(fmt.Sprintf("Downloaded %s but could not ask the app to install it: %v", apkName, err))
		return 1
	}
	u.lgr.Info(fmt.Sprintf("Opening the Android installer for AIXFY %s — tap Install to finish.", releaseVersion))
	u.lgr.Info("If Android asks to allow installs from Aixfy, allow it, then run `aixfy upgrade` again — the downloaded update is kept, so nothing downloads twice.")
	return 0
}
