package commands

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Review cycle 7, area C — installer / uninstall / upgrade /
// release-script findings. Every test here fails before its fix
// and passes after it, proven by the patch round-trip (apply
// fix, test passes; revert the fix only, test fails; re-apply,
// test passes). The sh halves run the real install.sh against
// a scratch HOME and a fake dist; the ps1 and release-script
// halves guard the script text (no PowerShell in this sandbox
// — the CI windows-latest installer job is the live check for
// those — and no live release is ever published).

// TestIsSafeToRemoveRefusesSharedTempDirs (C7-L1, residual of
// C5-L2 / C6-L1): the Go side must refuse the shared temp dirs
// install.sh refuses — /tmp, /var/tmp, /private/tmp, /dev/shm,
// plus the live $TMPDIR — or an uninstall rooted in one would
// RemoveAll the whole shared directory. A subdirectory of one
// stays allowed, like the system-root list.
func TestIsSafeToRemoveRefusesSharedTempDirs(t *testing.T) {
	for _, dir := range []string{"/tmp", "/var/tmp", "/private/tmp", "/dev/shm"} {
		if isSafeToRemove(dir) {
			t.Errorf("isSafeToRemove(%q) = true, want false for a shared temp directory", dir)
		}
	}
	if tmp := os.TempDir(); tmp != "" && isSafeToRemove(tmp) {
		t.Errorf("isSafeToRemove(%q) = true, want false for the live temp dir", tmp)
	}
	// Subdirectories stay allowed (exact-dir refusal only).
	if runtime.GOOS == "windows" {
		t.Skip("subdirectory spellings below are Unix-only; the Windows temp dir is covered by the live os.TempDir() case above")
	}
	for _, dir := range []string{"/tmp/aixfy", "/var/tmp/aixfy"} {
		if !isSafeToRemove(dir) {
			t.Errorf("isSafeToRemove(%q) = false, want true for a subdirectory of a shared temp dir", dir)
		}
	}
}

// TestUninstallCleansFishConfigUnderCustomXdg (C7-L3,
// residual of C5-L10, fish half, uninstall): the installer
// writes the fish PATH line to
// ${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish, so under
// a custom XDG_CONFIG_HOME the line must still be cleaned on
// uninstall, and unrelated lines kept — mirroring the ZDOTDIR
// zsh case. A second, list-level check pins the dedup: with
// XDG_CONFIG_HOME pointing at $HOME/.config the XDG entry must
// not duplicate the default one.
func TestUninstallCleansFishConfigUnderCustomXdg(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	xdg := filepath.Join(home, "xdg")
	t.Setenv("XDG_CONFIG_HOME", xdg)
	root := filepath.Join(home, ".aixfy")
	exe := makeFakeInstall(t, root)
	overrideExe(t, exe)
	dataDir := filepath.Join(home, ".config", "aixfy")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(xdg, "fish", "config.fish")
	if err := os.MkdirAll(filepath.Dir(rc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rc, []byte("set -gx PATH \"$HOME/.aixfy\" $PATH\n# my own line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := newUninstallTestCommand(t, t.TempDir(), dataDir)
	if code := u.Run(true, false); code != 0 {
		t.Fatalf("Run(force) = %d, want 0", code)
	}
	after, err := os.ReadFile(rc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), ".aixfy") {
		t.Errorf("XDG fish config still has the installer line: %q", after)
	}
	if !strings.Contains(string(after), "# my own line") {
		t.Errorf("XDG fish config lost unrelated lines: %q", after)
	}

	// Dedup: XDG_CONFIG_HOME=$HOME/.config must not list the
	// fish config twice.
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	rcs := uninstallRcFiles(home)
	want := filepath.Join(home, ".config", "fish", "config.fish")
	if count := countStrings(rcs, want); count != 1 {
		t.Errorf("uninstallRcFiles with XDG_CONFIG_HOME=$HOME/.config lists %q %d times, want exactly once: %v", want, count, rcs)
	}
}

// TestSyncUpgradeCheckSourceFallback (C7-L6, residual of
// C5-L7, check path): the sync-time check must query the source
// repo as a fallback when the mirror has no release — the
// C5-L7 mirror-first/source-fallback order lives in `aixfy
// upgrade` itself, but this check was left on the mirror alone,
// so a source-only release never produced the "newer version
// available" notice. Mirror stays first: when it answers, the
// source must never be queried.
func TestSyncUpgradeCheckSourceFallback(t *testing.T) {
	twoRepoServer := func(t *testing.T, mirrorTag, sourceTag string) (*httptest.Server, *[]string) {
		t.Helper()
		var mu sync.Mutex
		var paths []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			var tag string
			switch {
			case strings.HasPrefix(r.URL.Path, "/repos/"+upgradeRepo+"/releases/"):
				tag = mirrorTag
			case strings.HasPrefix(r.URL.Path, "/repos/"+upgradeSourceRepo+"/releases/"):
				tag = sourceTag
			default:
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if tag == "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(GitHubRelease{TagName: tag})
		}))
		t.Cleanup(srv.Close)
		return srv, &paths
	}

	// Mirror has no release, source has v9.9.9: the notice must
	// still appear (this is the failing-before case — the old
	// mirror-only check stayed silent here).
	srv, paths := twoRepoServer(t, "", "v9.9.9")
	t.Setenv("AIXFY_UPGRADE_API_BASE", srv.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")
	var out bytes.Buffer
	notifyNewerVersionAvailable(&out, "")
	if !strings.Contains(out.String(), "A newer version v9.9.9 is available") {
		t.Errorf("source-only release: want upgrade notice, got %q", out.String())
	}
	if !slices.Contains(*paths, "/repos/"+upgradeRepo+"/releases/latest") {
		t.Errorf("source-only release: mirror was never queried (paths %v) — the mirror must stay first", *paths)
	}
	if !slices.Contains(*paths, "/repos/"+upgradeSourceRepo+"/releases/latest") {
		t.Errorf("source-only release: source was never queried as fallback (paths %v)", *paths)
	}

	// Mirror answers v9.9.9, source would say v8.8.8: the notice
	// must name the mirror's version and the source must never
	// be queried (mirror-first order, C5-L7 — do not reverse it).
	srv2, paths2 := twoRepoServer(t, "v9.9.9", "v8.8.8")
	t.Setenv("AIXFY_UPGRADE_API_BASE", srv2.URL)
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")
	out.Reset()
	notifyNewerVersionAvailable(&out, "")
	if !strings.Contains(out.String(), "A newer version v9.9.9 is available") {
		t.Errorf("mirror release: want notice for v9.9.9, got %q", out.String())
	}
	if slices.Contains(*paths2, "/repos/"+upgradeSourceRepo+"/releases/latest") {
		t.Errorf("mirror release: source was queried even though the mirror answered (paths %v) — mirror stays first", *paths2)
	}
}

func countStrings(list []string, want string) int {
	n := 0
	for _, s := range list {
		if s == want {
			n++
		}
	}
	return n
}

// TestInstallShC7L2FishXdgFreshShell (C7-L2, residual of C5-L10,
// fish half): with XDG_CONFIG_HOME set elsewhere, the installer
// writes the fish PATH line to the XDG config — and the
// fresh-shell verification must read that file too, not
// $HOME/.config/fish/config.fish (env -i used to drop
// XDG_CONFIG_HOME, so a correct install printed a false "not on
// PATH yet" note). Three pins: the text passthrough (the
// failing-before half), the live env -i mechanism pair with a
// fake fish that mimics real fish config resolution, and a live
// end-to-end run asserting the write side. No real fish is
// installed in this sandbox, so the full-installer half asserts
// the write side only — with fish unresolvable under env -i the
// note outcome there cannot distinguish fixed from unfixed.
// The mechanism pair and the end-to-end run are Unix-only
// (skipped on Windows — a C:\... temp dir breaks the PATH
// element GNU env is given, so fish is never found there);
// the text pin still runs on every platform.
func TestInstallShC7L2FishXdgFreshShell(t *testing.T) {
	// Text pin: the fish fresh-shell check must pass
	// XDG_CONFIG_HOME through env -i, like ZDOTDIR below it.
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `XDG_CONFIG_HOME="$XDG_CONFIG_HOME"`) {
		t.Error("install.sh fish fresh-shell verification must pass XDG_CONFIG_HOME through env -i (C7-L2)")
	}

	// The env -i fish mechanism below and the install.sh
	// end-to-end run are Unix-only (see the doc comment above).
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}

	// Fake fish: resolves its config the way real fish does
	// (${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish),
	// takes the dir from the `set -gx PATH "<dir>" $PATH`
	// line, and succeeds iff <dir>/aixfy is executable.
	// PATH is set inside: env -i drops it for the child.
	fakeBin := t.TempDir()
	fakeFish := "#!/bin/sh\n" +
		"PATH=/usr/bin:/bin\n" +
		"cfg=\"${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish\"\n" +
		"dir=\"$(sed -n 's/^set -gx PATH \"\\(.*\\)\" $PATH$/\\1/p' \"$cfg\" 2>/dev/null | head -n 1)\"\n" +
		"prefix='$HOME/'\n" +
		"case \"$dir\" in \"$prefix\"*) dir=\"$HOME/${dir#$prefix}\" ;; esac\n" +
		"if [ -n \"$dir\" ] && [ -x \"$dir/aixfy\" ]; then exit 0; else exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "fish"), []byte(fakeFish), 0o755); err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	xdg := filepath.Join(home, "xdg")
	if err := os.MkdirAll(filepath.Join(xdg, "fish"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "fish", "config.fish"), []byte("set -gx PATH \"$HOME/.aixfy\" $PATH\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".aixfy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".aixfy", "aixfy"), []byte(""), 0o755); err != nil {
		t.Fatal(err)
	}
	// The installer runs `env -i` itself, which drops PATH for
	// the child — but env's own lookup of `fish` uses the PATH
	// it was started with, so the fake fish must be on the env
	// process's PATH here, exactly as in the installer run.
	// (GNU env resolves the command from the post-`-i`
	// environment, not its own: PATH must be among the `-i`
	// args, or even a fake fish on env's own PATH is not
	// found. The real installer passes no PATH and relies on
	// execvp's default /bin:/usr/bin for the lookup; PATH here
	// only makes the fake fish resolvable, and the ONLY
	// difference between the two runs below is XDG_CONFIG_HOME.)
	envPath := "PATH=" + fakeBin + ":/usr/bin:/bin"
	runFishCheck := func(withXDG bool) error {
		args := []string{"-i", "HOME=" + home, envPath}
		if withXDG {
			args = append(args, "XDG_CONFIG_HOME="+xdg)
		}
		args = append(args, "fish", "-ic", "aixfy --help")
		cmd := exec.Command("env", args...)
		cmd.Env = []string{envPath}
		return cmd.Run()
	}
	// B1: the old shape (XDG dropped) fails even though the
	// install is correct — the false negative.
	if err := runFishCheck(false); err == nil {
		t.Error("fish check with XDG_CONFIG_HOME dropped under env -i succeeded, want failure (it reads $HOME/.config/fish/config.fish, which has no line)")
	}
	// B2: the fixed shape (XDG passed through) succeeds.
	if err := runFishCheck(true); err != nil {
		t.Errorf("fish check with XDG_CONFIG_HOME passed through under env -i failed (%v), want success", err)
	}

	// End to end, write side: the installer with SHELL=fake-fish
	// and XDG_CONFIG_HOME set writes the PATH line to the XDG
	// config, not to $HOME/.config.
	home2 := t.TempDir()
	dist := fakeDist(t)
	xdg2 := filepath.Join(home2, "xdg")
	env := []string{"SHELL=" + filepath.Join(fakeBin, "fish"), "XDG_CONFIG_HOME=" + xdg2}
	out, err := runInstallShDirEnv(t, home2, dist, filepath.Join(home2, ".aixfy"), env, "-y")
	if err != nil {
		t.Fatalf("install with XDG_CONFIG_HOME set failed: %v\n%s", err, out)
	}
	rcData, err := os.ReadFile(filepath.Join(xdg2, "fish", "config.fish"))
	if err != nil {
		t.Fatalf("installer did not write $XDG_CONFIG_HOME/fish/config.fish: %v", err)
	}
	if !strings.Contains(string(rcData), ".aixfy") {
		t.Errorf("$XDG_CONFIG_HOME/fish/config.fish has no aixfy PATH line:\n%s", rcData)
	}
	if _, err := os.Stat(filepath.Join(home2, ".config", "fish", "config.fish")); !os.IsNotExist(err) {
		t.Error("installer wrote $HOME/.config/fish/config.fish even though XDG_CONFIG_HOME is set")
	}
}

// TestInstallShC7L4StaleLivePidProbes (C7-L4): the installer
// probes refused on any live pid with no age bound — a crashed
// upgrade/build leaves its lock/marker behind, the pid is later
// recycled by an unrelated process, and every install into that
// dir refuses forever, while the Go side treats a >7-day-old
// lock as stale. A live pid on a lock/marker older than 7 days
// must let the install proceed; a live pid on a fresh one must
// still refuse.
func TestInstallShC7L4StaleLivePidProbes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	// A live pid from a process this test owns — no assumption
	// about pid 1 or any other recycled pid.
	pid := startSleepPid(t, "120")

	plant := func(t *testing.T, installDir, name string, old bool) {
		t.Helper()
		if err := os.MkdirAll(installDir, 0o755); err != nil {
			t.Fatal(err)
		}
		content := strconv.Itoa(pid) + "\n" + time.Now().UTC().Format(time.RFC3339) + "\n"
		if err := os.WriteFile(filepath.Join(installDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if old {
			when := time.Now().Add(-14 * 24 * time.Hour)
			if err := os.Chtimes(filepath.Join(installDir, name), when, when); err != nil {
				t.Fatal(err)
			}
		}
	}
	install := func(t *testing.T, home, installDir string) (string, error) {
		t.Helper()
		return runInstallShDir(t, home, fakeDist(t), installDir, "--no-modify-path")
	}

	// Stale upgrade lock (live pid, 14 days old): install proceeds.
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")
	plant(t, installDir, "upgrade.lock", true)
	if out, err := install(t, home, installDir); err != nil {
		t.Errorf("install with a stale live-pid upgrade lock failed, want success:\n%s\n%v", out, err)
	}

	// Stale build marker (live pid, 14 days old): install proceeds.
	home = t.TempDir()
	installDir = filepath.Join(home, ".aixfy")
	plant(t, installDir, "aixfy-build-"+strconv.Itoa(pid)+".lock", true)
	if out, err := install(t, home, installDir); err != nil {
		t.Errorf("install with a stale live-pid build marker failed, want success:\n%s\n%v", out, err)
	}

	// Fresh upgrade lock (live pid): still refused.
	home = t.TempDir()
	installDir = filepath.Join(home, ".aixfy")
	plant(t, installDir, "upgrade.lock", false)
	out, err := install(t, home, installDir)
	if err == nil {
		t.Errorf("install with a fresh live-pid upgrade lock succeeded, want refusal:\n%s", out)
	} else if !strings.Contains(out, "another aixfy upgrade is already running") {
		t.Errorf("fresh upgrade-lock refusal does not name the running upgrade:\n%s", out)
	}

	// Fresh build marker (live pid): still refused.
	home = t.TempDir()
	installDir = filepath.Join(home, ".aixfy")
	plant(t, installDir, "aixfy-build-"+strconv.Itoa(pid)+".lock", false)
	out, err = install(t, home, installDir)
	if err == nil {
		t.Errorf("install with a fresh live-pid build marker succeeded, want refusal:\n%s", out)
	} else if !strings.Contains(out, "another aixfy build is already running") {
		t.Errorf("fresh build-marker refusal does not name the running build:\n%s", out)
	}
}

// TestInstallPs1C7L4StaleLivePidProbes (C7-L4, ps1 half): the
// Windows installer's probes must apply the same >7-day
// recycled-pid bound as the sh probes and the Go locks —
// text-level only (no PowerShell in this sandbox; the CI
// windows-latest installer job is the live check).
func TestInstallPs1C7L4StaleLivePidProbes(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	upStart := strings.Index(text, `$upgradeLock = Join-Path $InstallDir "upgrade.lock"`)
	if upStart < 0 {
		t.Fatal("install.ps1 has no upgrade-lock probe")
	}
	markerStart := strings.Index(text[upStart:], "foreach ($marker")
	if markerStart < 0 {
		t.Fatal("install.ps1 upgrade-lock probe has no following build-marker scan")
	}
	upgradeProbe := text[upStart : upStart+markerStart]
	lockParent := strings.Index(text[upStart+markerStart:], "$lockParent")
	if lockParent < 0 {
		t.Fatal("install.ps1 build-marker probe has no following lock acquisition")
	}
	markerProbe := text[upStart+markerStart : upStart+markerStart+lockParent]
	for _, want := range []string{
		"New-TimeSpan -Days 7",
		"LastWriteTime",
	} {
		if !strings.Contains(upgradeProbe, want) {
			t.Errorf("install.ps1 upgrade-lock probe (C7-L4) is missing %q — a live pid on a lock older than 7 days must be stale", want)
		}
		if !strings.Contains(markerProbe, want) {
			t.Errorf("install.ps1 build-marker probe (C7-L4) is missing %q — a live pid on a marker older than 7 days must be stale", want)
		}
	}
}

// TestInstallShC7L5FromDirNeedsNoUnzipOrMktemp (C7-L5):
// install.sh required `unzip` and `mktemp` unconditionally,
// but the --from-dir path never invokes either (unzip is only
// used on the download path; mktemp nowhere) — so a --from-dir
// install on a minimal machine failed up front for no reason.
// With both missing from PATH, the --from-dir install must
// succeed; the text pin keeps `need unzip` in the download
// branch and `need mktemp` gone.
func TestInstallShC7L5FromDirNeedsNoUnzipOrMktemp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, "need mktemp") {
		t.Error("install.sh must not require mktemp — nothing in the script invokes it (C7-L5)")
	}
	if !strings.Contains(text, "if [ -z \"$FROM_DIR\" ]; then\n  need curl\n  need unzip\nfi") {
		t.Error("install.sh must require unzip only on the download path, next to the conditional need curl (C7-L5)")
	}

	// A PATH with everything except unzip and mktemp: symlink
	// every tool in /usr/bin and /bin except those two.
	restricted := t.TempDir()
	for _, dir := range []string{"/usr/bin", "/bin"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Name() == "unzip" || e.Name() == "mktemp" {
				continue
			}
			link := filepath.Join(restricted, e.Name())
			if _, err := os.Lstat(link); err == nil {
				continue
			}
			if err := os.Symlink(filepath.Join(dir, e.Name()), link); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Sanity: the restricted PATH really lacks both.
	for _, tool := range []string{"unzip", "mktemp"} {
		if _, err := os.Stat(filepath.Join(restricted, tool)); !os.IsNotExist(err) {
			t.Fatalf("restricted PATH still has %s", tool)
		}
	}
	home := t.TempDir()
	dist := fakeDist(t)
	out, err := runInstallShDirEnv(t, home, dist, filepath.Join(home, ".aixfy"), []string{"PATH=" + restricted}, "--no-modify-path")
	if err != nil {
		t.Fatalf("from-dir install without unzip/mktemp on PATH failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(home, ".aixfy", "aixfy")); err != nil {
		t.Errorf("from-dir install without unzip/mktemp left no binary: %v\n%s", err, out)
	}
}

// TestReleaseShC7L7EmptyBundleAssets (C7-L7): release.sh
// expanded "${BUNDLE_ASSETS[@]}" under `set -u` on an empty
// array — fatal on bash 3.2 (stock macOS /bin/bash) — on the
// normal non---android-bundle path, dying at the first `gh
// release create` after both tags were pushed. No bash 3.2
// exists in this sandbox, so this guards the script text; the
// hazard itself is proven by reasoning plus the repo's own
// documented 4.4 threshold (install.sh's canonical_install_dir
// comment): the bundle assets may only be expanded behind a
// length check, and the array actually expanded in the `gh
// release create` calls must be non-empty by construction.
func TestReleaseShC7L7EmptyBundleAssets(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "scripts", "release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	// The bundle assets are expanded exactly once, behind the
	// length guard (safe on an empty array on every bash) —
	// never as a bare argument to `gh release create`.
	if !strings.Contains(text, "if [ \"${#BUNDLE_ASSETS[@]}\" -gt 0 ]; then\n  RELEASE_ASSETS+=(\"${BUNDLE_ASSETS[@]}\")\nfi") {
		t.Error("release.sh must expand BUNDLE_ASSETS only behind a length check (C7-L7)")
	}
	if n := strings.Count(text, `"${BUNDLE_ASSETS[@]}" \`); n != 0 {
		t.Errorf("release.sh still passes \"${BUNDLE_ASSETS[@]}\" bare to a gh release create call (%d occurrences) — fatal under set -u on bash 3.2 when the array is empty (C7-L7)", n)
	}
	// Both `gh release create` calls take the built list, which
	// is non-empty by construction (seven archives + tools
	// files), so its expansion is safe on 3.2 too.
	if n := strings.Count(text, `"${RELEASE_ASSETS[@]}" \`); n != 2 {
		t.Errorf("release.sh must pass \"${RELEASE_ASSETS[@]}\" to both gh release create calls, found %d", n)
	}
}

// TestReleaseShC7L8GuardedSuccessUrls (C7-L8): release.sh printed
// the success URLs with unguarded `$(gh release view ...)` after
// disarming the ERR trap — a transient failure there exited the
// script under `set -e` and reported failure after a successful
// publish. The view calls must tolerate failure, and the echoes
// must print the captured values, not embed a bare command
// substitution. No live release is published here; this guards
// the script text.
func TestReleaseShC7L8GuardedSuccessUrls(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "scripts", "release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, `echo "Done: $(gh release view`) || strings.Contains(text, `echo "Mirror: $(gh release view`) {
		t.Error("release.sh must not print the success URLs with an unguarded $(gh release view ...) — a transient failure there fails the run after a successful publish (C7-L8)")
	}
	for _, want := range []string{
		`gh release view "$VERSION" --repo "$SOURCE_REPO" --json url -q .url || true`,
		`gh release view "$VERSION" --repo "$MIRROR_REPO" --json url -q .url || true`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("release.sh success-URL lookup (C7-L8) is missing %q", want)
		}
	}
	// The guarded lookups are reporting, not publishing: they
	// must come after the ERR trap is disarmed, and the echoes
	// must print the captured (possibly fallback) URLs.
	trapOff := strings.Index(text, "trap - ERR")
	done := strings.Index(text, `echo "Done: `)
	if trapOff < 0 || done < 0 || done < trapOff {
		t.Error("release.sh success-URL echoes must come after `trap - ERR` (C7-L8)")
	}
	if !strings.Contains(text, `echo "Done: ${src_url:-`) || !strings.Contains(text, `echo "Mirror: ${mirror_url:-`) {
		t.Error("release.sh success-URL echoes must print the captured (possibly fallback) URLs (C7-L8)")
	}
}
