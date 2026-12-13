package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Review cycle 5, area C (installers / upgrade / release scripts).
// Every test here fails before its fix and passes after it.

// startSleepPid starts a sleep process and returns its pid; the
// caller must kill it (t.Cleanup).
func startSleepPid(t *testing.T, secs string) int {
	t.Helper()
	cmd := exec.Command("sleep", secs)
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting sleep: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd.Process.Pid
}

// TestIsSafeToRemoveRefusesSystemDirs (C5-L2, Go half): uninstall
// must never RemoveAll a system directory itself — installing
// into /usr/local used to pass every guard, so a later uninstall
// deleted the whole tree. A subdirectory of a system dir (the
// deliberate system-wide install) stays allowed.
func TestIsSafeToRemoveRefusesSystemDirs(t *testing.T) {
	for _, dir := range []string{
		"/usr", "/usr/local", "/opt", "/var", "/etc", "/bin", "/sbin",
		"/lib", "/lib64", "/System", "/Library", "/private/var",
		`C:\Windows`, `C:\Program Files`, `C:\Program Files (x86)`, `C:\ProgramData`,
	} {
		if isSafeToRemove(dir) {
			t.Errorf("isSafeToRemove(%q) = true, want false for a system directory", dir)
		}
	}
	// A subdirectory of a system dir stays allowed — but the
	// spelling has to be absolute on the running OS:
	// filepath.IsAbs("/usr/local/aixfy") is false on Windows,
	// so isSafeToRemove fail-closes there (cycle-5 CI run
	// 47193584222). Test each platform's own spellings.
	subdirs := []string{"/usr/local/aixfy", "/opt/aixfy", "/etc/aixfy"}
	if runtime.GOOS == "windows" {
		subdirs = []string{`C:\Program Files\aixfy`, `C:\Windows\aixfy`, `C:\ProgramData\aixfy`}
	}
	for _, dir := range subdirs {
		if !isSafeToRemove(dir) {
			t.Errorf("isSafeToRemove(%q) = false, want true for a subdirectory of a system dir", dir)
		}
	}
}

// TestInstallerLockHeld (C5-L4 helper): the installer lock next to
// the install root is held by a live pid, by a fresh empty pid
// file (the holder has mkdir'd but not written yet), and never by
// a dead pid, an old empty pid file, or a lock older than the
// 7-day live-pid bound (a recycled pid).
func TestInstallerLockHeld(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".aixfy")
	lockDir := root + ".lock"

	// No lock at all: not held.
	if held, _ := installerLockHeld(root); held {
		t.Error("installerLockHeld with no lock dir = held, want not held")
	}

	// Live pid: held.
	pid := startSleepPid(t, "120")
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if held, owner := installerLockHeld(root); !held {
		t.Error("installerLockHeld with a live pid = not held, want held")
	} else if owner != strconv.Itoa(pid) {
		t.Errorf("installerLockHeld owner = %q, want %d", owner, pid)
	}

	// Same live pid, but the lock dir is 8 days old: a recycled
	// pid must not block installs forever.
	old := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(lockDir, old, old); err != nil {
		t.Fatal(err)
	}
	if held, _ := installerLockHeld(root); held {
		t.Error("installerLockHeld with a live pid on an 8-day-old lock = held, want not held (recycled pid)")
	}
	if err := os.Chtimes(lockDir, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}

	// Dead pid: not held.
	if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte("999999999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if held, _ := installerLockHeld(root); held {
		t.Error("installerLockHeld with a dead pid = held, want not held")
	}

	// Empty pid file, fresh lock dir: held (the holder may not
	// have written yet).
	if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if held, _ := installerLockHeld(root); !held {
		t.Error("installerLockHeld with a fresh empty pid file = not held, want held")
	}

	// Empty pid file, lock dir 20 s old: stale, not held.
	if err := os.Chtimes(lockDir, time.Now().Add(-20*time.Second), time.Now().Add(-20*time.Second)); err != nil {
		t.Fatal(err)
	}
	if held, _ := installerLockHeld(root); held {
		t.Error("installerLockHeld with a 20 s old empty pid file = held, want not held")
	}

	// No pid file at all, fresh lock dir: held; old: not held.
	if err := os.Remove(filepath.Join(lockDir, "pid")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(lockDir, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if held, _ := installerLockHeld(root); !held {
		t.Error("installerLockHeld with a fresh lock dir and no pid file = not held, want held")
	}
	if err := os.Chtimes(lockDir, time.Now().Add(-20*time.Second), time.Now().Add(-20*time.Second)); err != nil {
		t.Fatal(err)
	}
	if held, _ := installerLockHeld(root); held {
		t.Error("installerLockHeld with a 20 s old lock dir and no pid file = held, want not held")
	}
}

// uninstallWithLiveLock builds a fake install plus a live lock of
// the given kind and returns the command, the install root and a
// cleanup. kind is "installer" (root.lock with a live pid),
// "upgrade" (root/upgrade.lock with a live pid) or "build"
// (a live build marker in the data dir).
func uninstallWithLiveLock(t *testing.T, kind string) (*UninstallCommand, string) {
	t.Helper()
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pid := startSleepPid(t, "120")
	content := strconv.Itoa(pid) + "\n" + time.Now().UTC().Format(time.RFC3339) + "\n"
	switch kind {
	case "installer":
		lockDir := root + ".lock"
		if err := os.MkdirAll(lockDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	case "upgrade":
		if err := os.WriteFile(filepath.Join(root, upgradeLockFileName), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	case "build":
		if err := os.WriteFile(filepath.Join(dataDir, buildMarkerPrefix+strconv.Itoa(pid)+buildMarkerSuffix), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown lock kind %q", kind)
	}
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	return u, root
}

// TestUninstallRefusesWhileLocked (C5-L4, uninstall half): uninstall
// must refuse while an installer, an upgrade, or a build holds
// the install — it RemoveAlls the root while they mutate it.
// A stale (dead-pid) lock must NOT block the uninstall.
func TestUninstallRefusesWhileLocked(t *testing.T) {
	for _, kind := range []string{"installer", "upgrade", "build"} {
		u, root := uninstallWithLiveLock(t, kind)
		var code int
		out, errOut := captureStdoutStderr(t, func() { code = u.Run(true, false) })
		if code == 0 {
			t.Errorf("uninstall with a live %s lock succeeded, want refusal", kind)
		}
		combined := out + errOut
		if !strings.Contains(strings.ToLower(combined), "already running") && !strings.Contains(combined, "wait for it") {
			t.Errorf("uninstall with a live %s lock did not say another operation is running: %q", kind, combined)
		}
		if _, err := os.Stat(root); err != nil {
			t.Errorf("uninstall with a live %s lock removed the install root: %v", kind, err)
		}
	}

	// Stale installer lock (dead pid): the uninstall proceeds,
	// and the leftover lock goes with the install (C5-L5).
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockDir := root + ".lock"
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte("999999999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	if code := u.Run(true, false); code != 0 {
		t.Fatalf("uninstall with a stale installer lock returned %d, want 0", code)
	}
	waitForRemoval(t, root)
	if _, err := os.Stat(lockDir); !os.IsNotExist(err) {
		t.Errorf("stale installer lock %s survived the uninstall", lockDir)
	}
}

// TestUninstallListsLeftoverInstallLock (C5-L5): collectTargets
// must list <install root>.lock alongside <install root>.tmp —
// since C4-L6 a killed install leaves the lock sibling behind,
// and uninstall removed the root but never its lock.
func TestUninstallListsLeftoverInstallLock(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockDir := root + ".lock"
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte("999999999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	targets, _, err := u.collectTargets(exe)
	if err != nil {
		t.Fatalf("collectTargets: %v", err)
	}
	found := false
	for _, tg := range targets {
		if tg.path == lockDir {
			found = true
			if tg.what != "leftover install lock" {
				t.Errorf("lock target what = %q, want %q", tg.what, "leftover install lock")
			}
		}
	}
	if !found {
		t.Errorf("collectTargets did not list the leftover install lock %s (targets: %v)", lockDir, targets)
	}
}

// twoRepoReleaseServer serves the release endpoints for both the
// source repo (aixfy-cli-go) and the mirror (aixfy-cli) from one
// httptest server, with a per-repo release map, recording every
// path asked for. The upgrade's API base points at it.
type twoRepoReleaseServer struct {
	server   *httptest.Server
	mu       sync.Mutex
	paths    []string
	releases map[string]map[string]GitHubRelease // repo -> tag -> release
}

func newTwoRepoReleaseServer(t *testing.T) *twoRepoReleaseServer {
	t.Helper()
	f := &twoRepoReleaseServer{releases: map[string]map[string]GitHubRelease{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		rest := strings.TrimPrefix(r.URL.Path, "/repos/")
		parts := strings.SplitN(rest, "/releases/", 2)
		if len(parts) != 2 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		repo, tail := parts[0], parts[1]
		byTag, ok := f.releases[repo]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var rel GitHubRelease
		if tail == "latest" {
			rel, ok = byTag["latest"]
		} else if tag, found := strings.CutPrefix(tail, "tags/"); found {
			rel, ok = byTag[tag]
		} else {
			ok = false
		}
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rel)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *twoRepoReleaseServer) saw(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.paths {
		if p == path {
			return true
		}
	}
	return false
}

func (f *twoRepoReleaseServer) pathsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.paths))
	copy(out, f.paths)
	return out
}

// TestUpgradeFallsBackToSourceRepo (C5-L7): `aixfy upgrade` used
// to read releases from the mirror repo only. It must try the
// mirror first (the ordered update source) and fall back to the
// source repo when the mirror has no such release — and the
// other way round it must never ask the source at all.
func TestUpgradeFallsBackToSourceRepo(t *testing.T) {
	// newUpgradeTestCommand only needs the server URL, so the
	// two-repo server is wrapped in a fakeReleaseAPIServer shell.
	wrap := func(api *twoRepoReleaseServer) *UpgradeCommand {
		return newUpgradeTestCommand(t, &fakeReleaseAPIServer{server: api.server})
	}

	// The source has v1.0.1; the mirror does not.
	api := newTwoRepoReleaseServer(t)
	api.releases[upgradeSourceRepo] = map[string]GitHubRelease{
		"v1.0.1": {TagName: "v1.0.1", HTMLURL: api.server.URL + "/v1.0.1"},
	}
	api.releases[upgradeRepo] = map[string]GitHubRelease{}
	u := wrap(api)
	var code int
	_, errOut := captureStdoutStderr(t, func() { code = u.Run(false, "", "1.0.1") })
	if code == 0 {
		t.Fatalf("upgrade --to 1.0.1 succeeded, want failure (fake release has no binary asset):\n%s", errOut)
	}
	if !strings.Contains(errOut, "Could not find release asset") {
		t.Errorf("upgrade --to 1.0.1 did not reach the asset lookup after the fallback:\n%s", errOut)
	}
	if !api.saw("/repos/" + upgradeRepo + "/releases/tags/v1.0.1") {
		t.Errorf("upgrade did not try the mirror repo first; paths seen: %v", api.pathsSnapshot())
	}
	if !api.saw("/repos/" + upgradeSourceRepo + "/releases/tags/v1.0.1") {
		t.Errorf("upgrade did not fall back to the source repo; paths seen: %v", api.pathsSnapshot())
	}

	// Mirror HAS the release: the source must never be asked.
	api2 := newTwoRepoReleaseServer(t)
	api2.releases[upgradeRepo] = map[string]GitHubRelease{
		"v1.0.1": {TagName: "v1.0.1", HTMLURL: api2.server.URL + "/v1.0.1"},
	}
	api2.releases[upgradeSourceRepo] = map[string]GitHubRelease{
		"v1.0.1": {TagName: "v1.0.1", HTMLURL: api2.server.URL + "/v1.0.1"},
	}
	u2 := wrap(api2)
	_, errOut = captureStdoutStderr(t, func() { code = u2.Run(false, "", "1.0.1") })
	if code == 0 {
		t.Fatalf("upgrade --to 1.0.1 (mirror) succeeded, want failure (no binary asset):\n%s", errOut)
	}
	if api2.saw("/repos/" + upgradeSourceRepo + "/releases/tags/v1.0.1") {
		t.Errorf("upgrade asked the source even though the mirror had the release; paths seen: %v", api2.pathsSnapshot())
	}

	// Neither repo has it: the error still names the version,
	// and both repos were tried.
	api3 := newTwoRepoReleaseServer(t)
	api3.releases[upgradeRepo] = map[string]GitHubRelease{}
	api3.releases[upgradeSourceRepo] = map[string]GitHubRelease{}
	u3 := wrap(api3)
	_, errOut = captureStdoutStderr(t, func() { code = u3.Run(false, "", "9.9.9") })
	if code == 0 {
		t.Fatalf("upgrade --to 9.9.9 succeeded, want failure")
	}
	if !strings.Contains(errOut, "v9.9.9") || !strings.Contains(strings.ToLower(errOut), "not found") {
		t.Errorf("upgrade --to 9.9.9 error did not name the missing version: %q", errOut)
	}
	if len(api3.pathsSnapshot()) != 2 {
		t.Errorf("upgrade --to 9.9.9 made %d API calls, want 2 (mirror + source); paths seen: %v", len(api3.pathsSnapshot()), api3.pathsSnapshot())
	}
}

// TestFetchReleaseForRepos (C5-L7, helper half): the repo loop
// returns the first repo that answers, and the first error when
// none does.
func TestFetchReleaseForRepos(t *testing.T) {
	api := newTwoRepoReleaseServer(t)
	t.Setenv("AIXFY_UPGRADE_API_BASE", api.server.URL)
	api.releases[upgradeRepo] = map[string]GitHubRelease{}
	api.releases[upgradeSourceRepo] = map[string]GitHubRelease{
		"v2.0.0": {TagName: "v2.0.0"},
	}
	rel, repo, err := fetchReleaseForRepos([]string{upgradeRepo, upgradeSourceRepo}, "v2.0.0", "", http.DefaultClient)
	if err != nil {
		t.Fatalf("fetchReleaseForRepos: %v", err)
	}
	if rel.TagName != "v2.0.0" || repo != upgradeSourceRepo {
		t.Errorf("fetchReleaseForRepos = (%q, %q), want (v2.0.0, source)", rel.TagName, repo)
	}
	// Mirror has it: the source is never asked.
	api.releases[upgradeRepo] = map[string]GitHubRelease{
		"v2.0.0": {TagName: "v2.0.0"},
	}
	before := len(api.pathsSnapshot())
	rel, repo, err = fetchReleaseForRepos([]string{upgradeRepo, upgradeSourceRepo}, "v2.0.0", "", http.DefaultClient)
	if err != nil {
		t.Fatalf("fetchReleaseForRepos (mirror): %v", err)
	}
	if repo != upgradeRepo {
		t.Errorf("fetchReleaseForRepos repo = %q, want the mirror repo", repo)
	}
	if got := len(api.pathsSnapshot()) - before; got != 1 {
		t.Errorf("fetchReleaseForRepos (mirror) made %d API calls, want 1", got)
	}
	// Neither has it: an error, and both were tried.
	_, _, err = fetchReleaseForRepos([]string{upgradeRepo, upgradeSourceRepo}, "v9.9.9", "", http.DefaultClient)
	if err == nil {
		t.Fatal("fetchReleaseForRepos with no release anywhere succeeded, want an error")
	}
}

// TestUpgradeRefusesWhileInstallerLockHeld (C5-L4, upgrade half):
// an upgrade must refuse while an installer holds the install
// root's lock — it swaps the same binary the installer is
// writing. The refusal comes before any network call.
func TestUpgradeRefusesWhileInstallerLockHeld(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["latest"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
	u := newUpgradeTestCommand(t, api)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exeDir := filepath.Dir(exe)
	lockDir := exeDir + ".lock"
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(lockDir) })
	pid := startSleepPid(t, "120")
	if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var code int
	_, errOut := captureStdoutStderr(t, func() { code = u.Run(false, "", "9.9.9") })
	if code == 0 {
		t.Fatalf("upgrade with a live installer lock succeeded, want refusal:\n%s", errOut)
	}
	if !strings.Contains(strings.ToLower(errOut), "install") || !strings.Contains(strings.ToLower(errOut), "already running") {
		t.Errorf("upgrade refusal did not name the running install: %q", errOut)
	}
	if api.pathCount() != 0 {
		t.Errorf("upgrade with a live installer lock still made %d API calls; paths seen: %v", api.pathCount(), api.pathsSnapshot())
	}
}
