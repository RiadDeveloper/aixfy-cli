package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

// httpClient is used for all upgrade requests. The default client has no
// timeout, so a hung connection would block the upgrade forever.
var httpClient = &http.Client{Timeout: 30 * time.Second}

// upgradeRepo is the GitHub repo releases are published from. (It used to
// point at RiadDeveloper/aixfy-cli, the old Dart CLI, which has no releases
// for this Go CLI at all.)
const upgradeRepo = "RiadDeveloper/aixfy-cli-go"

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

func (u *UpgradeCommand) Run(force bool, token string) int {
	u.lgr.Info("Checking for new version...")

	req, err := http.NewRequest("GET", "https://api.github.com/repos/"+upgradeRepo+"/releases/latest", nil)
	if err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to build request: %v", err))
		return 1
	}
	if token != "" {
		req.Header.Set("Authorization", "token "+token)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to query GitHub: %v", err))
		return 1
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// Include the response body hint: a bare status hides the
		// difference between "private repo" (404 — pass --token)
		// and "rate limited" (403 — pass --token).
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		hint := ""
		switch resp.StatusCode {
		case http.StatusNotFound:
			hint = " — the repo may be private; pass --token with a GitHub token that can read it"
		case http.StatusForbidden:
			hint = " — you may be rate limited; pass --token with a GitHub token"
		case http.StatusUnauthorized:
			hint = " — the token is missing or invalid; pass --token with a valid GitHub token"
		}
		msg := fmt.Sprintf("GitHub API returned status %d%s", resp.StatusCode, hint)
		if trimmed := strings.TrimSpace(string(body)); trimmed != "" {
			msg += fmt.Sprintf(" (response: %s)", trimmed)
		}
		u.lgr.Err(msg)
		return 1
	}

	var release GitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to decode release JSON: %v", err))
		return 1
	}

	latestVersion := release.TagName
	currentVersion := "v" + utils.PackageVersion

	if latestVersion == currentVersion {
		if !force {
			u.lgr.Info("You're already on the latest version of AIXFY. Use `--force` to upgrade anyway.")
			return 0
		}
	} else {
		u.lgr.Info(fmt.Sprintf("A newer version is available: %s", latestVersion))
	}

	archiveName, err := u.getArchiveName()
	if err != nil {
		u.lgr.Err(err.Error())
		return 1
	}
	var downloadURL, checksumURL string
	for _, asset := range release.Assets {
		if asset.Name == archiveName {
			downloadURL = asset.URL
		}
		if asset.Name == archiveName+".sha256" {
			checksumURL = asset.URL
		}
	}

	if downloadURL == "" {
		u.lgr.Err(fmt.Sprintf("Could not find release asset %s at %s", archiveName, release.HTMLURL))
		return 1
	}

	u.lgr.Info(fmt.Sprintf("Downloading %s...", archiveName))
	tempDir := filepath.Join(u.fs.AIXFYHomeDir, "temp")
	os.MkdirAll(tempDir, 0755)
	archivePath := filepath.Join(tempDir, archiveName)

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

	u.lgr.Info(fmt.Sprintf("Extracting %s...", archiveName))
	extractDir := filepath.Join(tempDir, "extracted")
	os.RemoveAll(extractDir)
	if err := utils.Unzip(archivePath, extractDir); err != nil {
		u.lgr.Err(fmt.Sprintf("Extraction failed: %v", err))
		return 1
	}

	exeName := "aixfy"
	if runtime.GOOS == "windows" {
		exeName = "aixfy.exe"
	}

	newExePath := filepath.Join(extractDir, exeName)
	if _, err := os.Stat(newExePath); os.IsNotExist(err) {
		u.lgr.Err(fmt.Sprintf("Could not locate extracted executable %s", exeName))
		return 1
	}

	currentExe, err := os.Executable()
	if err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to determine running executable: %v", err))
		return 1
	}

	// Rename currently running executable in its same directory to avoid cross-device partition errors
	oldExePath := currentExe + ".old"
	_ = os.Remove(oldExePath) // remove previous leftovers if any
	if err := os.Rename(currentExe, oldExePath); err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to move active binary: %v", err))
		return 1
	}

	// Copy new executable into place
	if err := copyFile(newExePath, currentExe); err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to copy new binary: %v", err))
		// Attempt rollback
		_ = os.Rename(oldExePath, currentExe)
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

	// Clean up
	os.RemoveAll(extractDir)
	os.Remove(archivePath)

	fmt.Printf("%s! AIXFY %s has been installed. 🎉\n\n", color.GreenString("Success"), latestVersion)
	fmt.Printf("Now, run %s to re-sync updated dependencies.\n\n", color.BlueString("aixfy sync"))
	fmt.Printf("Check out the changelog for this release at: %s\n\n", release.HTMLURL)

	return 0
}

// getWithToken fetches a URL, sending the GitHub token when one was
// given. Private repos need it: without it, GitHub answers 404 for both
// the release API and the asset download links. The octet-stream Accept
// header makes the API asset endpoint return the file bytes (via a
// redirect to signed storage) instead of JSON metadata about the asset.
func (u *UpgradeCommand) getWithToken(url, token string) (*http.Response, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "token "+token)
	}
	req.Header.Set("Accept", "application/octet-stream")
	return httpClient.Do(req)
}

func (u *UpgradeCommand) downloadFile(url string, dest string, token string) error {
	resp, err := u.getWithToken(url, token)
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
	defer out.Close()

	// Verify the size before the caller installs anything: a
	// truncated download used to be written and installed as-is.
	n, err := io.Copy(out, resp.Body)
	if err != nil {
		return err
	}
	if resp.ContentLength > 0 && n != resp.ContentLength {
		return fmt.Errorf("download is truncated: got %d bytes, expected %d", n, resp.ContentLength)
	}
	return nil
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
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read checksum: %w", err)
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
	default:
		return "", fmt.Errorf("no AIXFY release for your operating system (%s/%s) — download one from https://github.com/%s/releases", runtime.GOOS, runtime.GOARCH, upgradeRepo)
	}
}
