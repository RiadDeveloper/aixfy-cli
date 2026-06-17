package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"

	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

type GitHubRelease struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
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

	req, err := http.NewRequest("GET", "https://api.github.com/repos/RiadDeveloper/aixfy-cli/releases/latest", nil)
	if err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to build request: %v", err))
		return 1
	}
	if token != "" {
		req.Header.Set("Authorization", "token "+token)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to query GitHub: %v", err))
		return 1
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		u.lgr.Err(fmt.Sprintf("GitHub API returned status %d", resp.StatusCode))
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

	archiveName := u.getArchiveName()
	var downloadURL string
	for _, asset := range release.Assets {
		if asset.Name == archiveName {
			downloadURL = asset.BrowserDownloadURL
			break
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

	if err := u.downloadFile(downloadURL, archivePath); err != nil {
		u.lgr.Err(fmt.Sprintf("Failed to download update: %v", err))
		return 1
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
	fmt.Printf("Now, run %s to re-sync updated dev-dependencies.\n\n", color.BlueString("aixfy deps sync --dev-deps"))
	fmt.Printf("Check out the changelog for this release at: %s\n\n", release.HTMLURL)

	return 0
}

func (u *UpgradeCommand) downloadFile(url string, dest string) error {
	resp, err := http.Get(url)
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

	_, err = io.Copy(out, resp.Body)
	return err
}

func (u *UpgradeCommand) getArchiveName() string {
	switch runtime.GOOS {
	case "windows":
		return "AIXFY-x86_64-windows.zip"
	case "linux":
		return "AIXFY-x86_64-linux.zip"
	case "darwin":
		// Standard Mac release format
		return "AIXFY-x86_64-apple-darwin.zip"
	default:
		return "AIXFY-x86_64-linux.zip"
	}
}
