package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The app request seam: how the CLI inside the Android app asks the
// app shell to do the two things only Android can do — open the
// package installer for a downloaded update APK (`aixfy upgrade`)
// and open the system uninstall screen (`aixfy uninstall`). The CLI
// is a child process with no Android APIs; the shell is the parent
// that owns intents. So the CLI writes one small JSON request file
// and exits, and the shell consumes it right after the CLI process
// ends (CliBridge.consumeAppRequests) and fires the intent.
//
// The request directory is the app files dir's .aixfy-app-requests:
// the shell passes it explicitly as AIXFY_APP_REQUEST_DIR on every
// CLI run (and clears any stale request before starting, so a
// request can only ever fire for the run that wrote it). Without
// the env var — the desktop app-env simulation — it defaults to
// $HOME/.aixfy-app-requests, HOME being the files dir in the app.
//
// Downloaded update APKs live in the sibling updates/ directory
// (filesDir/updates): the shell's ApkFileProvider serves exactly
// that directory to the installer, and a kept APK lets a re-run
// after granting the install permission skip the re-download.

const (
	appRequestDirEnv   = "AIXFY_APP_REQUEST_DIR"
	appRequestFileName = "request.json"
	appUpdatesDirName  = "updates"

	appActionInstallApk   = "install-apk"
	appActionUninstallApp = "uninstall-app"
)

// appRequest is the JSON the shell reads. ApkPath/Version are set
// for install-apk only.
type appRequest struct {
	Action  string `json:"action"`
	ApkPath string `json:"apk_path,omitempty"`
	Version string `json:"version,omitempty"`
}

// appRequestDir resolves the request directory: the shell's
// explicit env var first, else $HOME/.aixfy-app-requests.
func appRequestDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv(appRequestDirEnv)); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", fmt.Errorf("cannot find the app files directory (no %s, no HOME)", appRequestDirEnv)
	}
	return filepath.Join(home, ".aixfy-app-requests"), nil
}

// appUpdatesDir is where downloaded update APKs are kept: the
// updates/ sibling of the request directory (filesDir/updates).
func appUpdatesDir() (string, error) {
	reqDir, err := appRequestDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(reqDir), appUpdatesDirName), nil
}

// writeAppRequest leaves one request for the shell, atomically
// (temp file + rename in the same directory) so the shell can
// never read a half-written request.
func writeAppRequest(req appRequest) error {
	dir, err := appRequestDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("could not create the app request directory %s: %w", dir, err)
	}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "request-*.tmp")
	if err != nil {
		return fmt.Errorf("could not write the app request in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("could not write the app request in %s: %w", dir, err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("could not write the app request in %s: %w", dir, err)
	}
	if err := os.Rename(tmpName, filepath.Join(dir, appRequestFileName)); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("could not write the app request in %s: %w", dir, err)
	}
	return nil
}
