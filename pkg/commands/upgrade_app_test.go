package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// In-app upgrade tests: a fake GitHub release API (the same fake
// the desktop --to tests use) plus a tiny fake APK asset server.
// Nothing downloads a real APK and nothing touches GitHub.

type fakeApkAssets struct {
	server   *httptest.Server
	apkBytes []byte
	shaText  string
	apkHits  atomic.Int32
	shaHits  atomic.Int32
	serveApk bool
	serveSha bool
}

func newFakeApkAssets(t *testing.T, apkBytes []byte) *fakeApkAssets {
	t.Helper()
	sum := sha256.Sum256(apkBytes)
	f := &fakeApkAssets{
		apkBytes: apkBytes,
		shaText:  hex.EncodeToString(sum[:]),
		serveApk: true,
		serveSha: true,
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ".apk.sha256"):
			f.shaHits.Add(1)
			if !f.serveSha {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			fmt.Fprintf(w, "%s  %s\n", f.shaText, strings.TrimSuffix(filepath.Base(r.URL.Path), ".sha256"))
		case strings.HasSuffix(r.URL.Path, ".apk"):
			f.apkHits.Add(1)
			if !f.serveApk {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(f.apkBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

// releaseWithApk builds a release whose assets are the app APK
// (and its checksum) served by the fake asset server, plus the
// bundle zip a real release also carries — which must never be
// picked as the installable package.
func (f *fakeApkAssets) releaseWithApk(tag string) GitHubRelease {
	apkName := appApkAssetName(tag)
	return GitHubRelease{
		TagName: tag,
		HTMLURL: "https://example.invalid/releases/" + tag,
		Assets: []struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		}{
			{Name: "aixfy-android-bundle.zip", URL: f.server.URL + "/aixfy-android-bundle.zip"},
			{Name: apkName, URL: f.server.URL + "/" + apkName},
			{Name: apkName + ".sha256", URL: f.server.URL + "/" + apkName + ".sha256"},
		},
	}
}

// newAppUpgradeTestCommand points the upgrade at the fake API and
// puts the app request/updates dirs under a throwaway files dir.
func newAppUpgradeTestCommand(t *testing.T, api *fakeReleaseAPIServer) (*UpgradeCommand, string) {
	t.Helper()
	t.Setenv("AIXFY_TERMUX_ENV", "1")
	filesDir := t.TempDir()
	t.Setenv(appRequestDirEnv, filepath.Join(filesDir, ".aixfy-app-requests"))
	return newUpgradeTestCommand(t, api), filesDir
}

func readAppRequest(t *testing.T, filesDir string) appRequest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(filesDir, ".aixfy-app-requests", appRequestFileName))
	if err != nil {
		t.Fatalf("read app request: %v", err)
	}
	var req appRequest
	if err := json.Unmarshal(data, &req); err != nil {
		t.Fatalf("parse app request %q: %v", data, err)
	}
	return req
}

func TestAppUpgradeDownloadsApkAndRequestsInstall(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	assets := newFakeApkAssets(t, []byte("fake-apk-bytes"))
	api.releases["latest"] = assets.releaseWithApk("v9.9.9")

	u, filesDir := newAppUpgradeTestCommand(t, api)
	var code int
	out, errOut := captureStdoutStderr(t, func() { code = u.Run(false, "", "") })
	if code != 0 {
		t.Fatalf("app upgrade exit %d, stderr %q", code, errOut)
	}
	if assets.apkHits.Load() != 1 {
		t.Errorf("APK downloaded %d times, want 1", assets.apkHits.Load())
	}
	apkPath := filepath.Join(filesDir, "updates", "aixfy-android-v9.9.9.apk")
	got, err := os.ReadFile(apkPath)
	if err != nil || string(got) != "fake-apk-bytes" {
		t.Errorf("downloaded APK at %s: %q, err %v", apkPath, got, err)
	}
	if _, err := os.Stat(apkPath + ".part"); !os.IsNotExist(err) {
		t.Errorf("partial download left behind")
	}
	req := readAppRequest(t, filesDir)
	if req.Action != appActionInstallApk || req.ApkPath != apkPath || req.Version != "v9.9.9" {
		t.Errorf("app request = %+v, want install-apk %s v9.9.9", req, apkPath)
	}
	if !strings.Contains(out, "Checksum verified") ||
		!strings.Contains(out, "Opening the Android installer") {
		t.Errorf("output missing verification/installer lines:\n%s", out)
	}
}

func TestAppUpgradeAlreadyLatestDownloadsNothing(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	assets := newFakeApkAssets(t, []byte("fake-apk-bytes"))
	api.releases["latest"] = assets.releaseWithApk("v" + utils.PackageVersion)

	u, filesDir := newAppUpgradeTestCommand(t, api)
	var code int
	out, _ := captureStdoutStderr(t, func() { code = u.Run(false, "", "") })
	if code != 0 {
		t.Fatalf("already-latest app upgrade exit %d, want 0 (desktop no-op)", code)
	}
	if assets.apkHits.Load() != 0 {
		t.Errorf("APK downloaded on already-latest, want no download")
	}
	if _, err := os.Stat(filepath.Join(filesDir, ".aixfy-app-requests", appRequestFileName)); !os.IsNotExist(err) {
		t.Errorf("install request written on already-latest")
	}
	if !strings.Contains(out, "already on the latest version") {
		t.Errorf("output missing already-latest line:\n%s", out)
	}
}

func TestAppUpgradeForceReusesVerifiedDownload(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	assets := newFakeApkAssets(t, []byte("fake-apk-bytes"))
	api.releases["latest"] = assets.releaseWithApk("v" + utils.PackageVersion)

	u, filesDir := newAppUpgradeTestCommand(t, api)
	var code int
	captureStdoutStderr(t, func() { code = u.Run(true, "", "") })
	if code != 0 || assets.apkHits.Load() != 1 {
		t.Fatalf("first --force run: code %d, downloads %d", code, assets.apkHits.Load())
	}
	// The install-permission detour: the user grants it and
	// re-runs — the kept APK verifies, so nothing re-downloads.
	out, _ := captureStdoutStderr(t, func() { code = u.Run(true, "", "") })
	if code != 0 {
		t.Fatalf("second --force run exit %d", code)
	}
	if assets.apkHits.Load() != 1 {
		t.Errorf("APK re-downloaded on re-run (%d downloads), want reuse", assets.apkHits.Load())
	}
	if !strings.Contains(out, "already-downloaded") {
		t.Errorf("output missing reuse line:\n%s", out)
	}
	if req := readAppRequest(t, filesDir); req.Action != appActionInstallApk {
		t.Errorf("app request = %+v, want install-apk", req)
	}
}

func TestAppUpgradeChecksumMismatchFailsClean(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	assets := newFakeApkAssets(t, []byte("fake-apk-bytes"))
	assets.shaText = strings.Repeat("0", 64) // release checksum lies
	api.releases["latest"] = assets.releaseWithApk("v9.9.9")

	u, filesDir := newAppUpgradeTestCommand(t, api)
	var code int
	_, errOut := captureStdoutStderr(t, func() { code = u.Run(false, "", "") })
	if code == 0 {
		t.Fatal("checksum mismatch upgrade succeeded")
	}
	if !strings.Contains(errOut, "Checksum verification failed") {
		t.Errorf("stderr missing checksum failure: %q", errOut)
	}
	if _, err := os.Stat(filepath.Join(filesDir, "updates", "aixfy-android-v9.9.9.apk")); !os.IsNotExist(err) {
		t.Errorf("bad APK kept after checksum failure")
	}
	if _, err := os.Stat(filepath.Join(filesDir, ".aixfy-app-requests", appRequestFileName)); !os.IsNotExist(err) {
		t.Errorf("install request written after checksum failure")
	}
}

func TestAppUpgradeMissingApkAssetFails(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	// A release with no APK asset (built without the bundle).
	api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")

	u, filesDir := newAppUpgradeTestCommand(t, api)
	var code int
	_, errOut := captureStdoutStderr(t, func() { code = u.Run(false, "", "") })
	if code == 0 {
		t.Fatal("upgrade with no APK asset succeeded")
	}
	if !strings.Contains(errOut, "aixfy-android-v9.9.9.apk") {
		t.Errorf("stderr does not name the missing APK asset: %q", errOut)
	}
	if _, err := os.Stat(filepath.Join(filesDir, ".aixfy-app-requests", appRequestFileName)); !os.IsNotExist(err) {
		t.Errorf("install request written with no APK asset")
	}
}

func TestAppUpgradeToRunningVersionRefusedBeforeNetwork(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	u, _ := newAppUpgradeTestCommand(t, api)
	var code int
	out, _ := captureStdoutStderr(t, func() { code = u.Run(false, "", utils.PackageVersion) })
	if code == 0 {
		t.Fatal("--to the running version without --force succeeded")
	}
	if api.pathCount() != 0 {
		t.Errorf("refusal made %d API calls, want none", api.pathCount())
	}
	if !strings.Contains(out, "already on version") {
		t.Errorf("output missing refusal line:\n%s", out)
	}
}

func TestFindAppApkAsset(t *testing.T) {
	mk := func(tag string, names ...string) *GitHubRelease {
		rel := &GitHubRelease{TagName: tag}
		for _, n := range names {
			rel.Assets = append(rel.Assets, struct {
				Name string `json:"name"`
				URL  string `json:"url"`
			}{Name: n, URL: "u/" + n})
		}
		return rel
	}
	// Exact name wins over another APK; bundle zip never matches.
	name, url, sha := findAppApkAsset(mk("v1.0.0",
		"aixfy-android-bundle.zip", "aixfy-android-v0.9.0.apk",
		"aixfy-android-v1.0.0.apk", "aixfy-android-v1.0.0.apk.sha256"))
	if name != "aixfy-android-v1.0.0.apk" || url != "u/aixfy-android-v1.0.0.apk" ||
		sha != "u/aixfy-android-v1.0.0.apk.sha256" {
		t.Errorf("exact pick = %q %q %q", name, url, sha)
	}
	// Fallback: any aixfy-android-*.apk.
	name, _, sha = findAppApkAsset(mk("v1.0.0", "aixfy-android-1.0.0.apk"))
	if name != "aixfy-android-1.0.0.apk" || sha != "" {
		t.Errorf("fallback pick = %q sha %q", name, sha)
	}
	// No APK at all.
	if name, _, _ := findAppApkAsset(mk("v1.0.0", "aixfy-android-bundle.zip")); name != "" {
		t.Errorf("bundle zip picked as APK: %q", name)
	}
}

// `aixfy uninstall` in the app: writes the uninstall request,
// deletes nothing itself; --dry-run writes nothing.
func TestAppUninstallRequestsScreenAndDeletesNothing(t *testing.T) {
	t.Setenv("AIXFY_TERMUX_ENV", "1")
	filesDir := t.TempDir()
	t.Setenv(appRequestDirEnv, filepath.Join(filesDir, ".aixfy-app-requests"))
	sentinel := filepath.Join(filesDir, "keep-me.txt")
	if err := os.WriteFile(sentinel, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	u := NewUninstallCommand(fs, services.NewLogger())

	var code int
	out, _ := captureStdoutStderr(t, func() { code = u.Run(false, true) })
	if code != 0 {
		t.Fatalf("app uninstall --dry-run exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(filesDir, ".aixfy-app-requests", appRequestFileName)); !os.IsNotExist(err) {
		t.Error("dry run wrote an uninstall request")
	}
	if !strings.Contains(out, "Dry run") {
		t.Errorf("dry-run output:\n%s", out)
	}

	out, _ = captureStdoutStderr(t, func() { code = u.Run(false, false) })
	if code != 0 {
		t.Fatalf("app uninstall exit %d", code)
	}
	if req := readAppRequest(t, filesDir); req.Action != appActionUninstallApp {
		t.Errorf("app request = %+v, want uninstall-app", req)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("app uninstall deleted files itself: %v", err)
	}
	if !strings.Contains(out, "Android uninstall screen") {
		t.Errorf("output missing uninstall-screen line:\n%s", out)
	}
}

// The request file is written atomically: request.json only, no
// temp leftovers, and the updates dir is its sibling.
func TestWriteAppRequestAtomic(t *testing.T) {
	filesDir := t.TempDir()
	t.Setenv(appRequestDirEnv, filepath.Join(filesDir, ".aixfy-app-requests"))
	if err := writeAppRequest(appRequest{Action: appActionUninstallApp}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(filesDir, ".aixfy-app-requests"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != appRequestFileName {
		t.Errorf("request dir entries = %v, want only %s", entries, appRequestFileName)
	}
	updates, err := appUpdatesDir()
	if err != nil || updates != filepath.Join(filesDir, "updates") {
		t.Errorf("appUpdatesDir = %q, %v", updates, err)
	}
}
