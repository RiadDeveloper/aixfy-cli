package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Review cycle 5, area C — installer / upgrade / release-script
// findings. Every test here fails before its fix and passes after
// it. The sh halves run the real install.sh against a scratch
// HOME and a fake dist; the ps1 halves guard the script text (no
// PowerShell in this sandbox — the CI windows-latest installer
// job is the live check for those).

// noRealpathBinDir returns a bin dir holding symlinks to every
// tool in /usr/local/bin, /usr/bin and /bin EXCEPT realpath —
// the stock-macOS shape (no realpath) simulated on Linux.
func noRealpathBinDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	seen := map[string]bool{}
	for _, srcDir := range []string{"/usr/local/bin", "/usr/bin", "/bin"} {
		entries, err := os.ReadDir(srcDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if name == "realpath" || seen[name] {
				continue
			}
			seen[name] = true
			src := filepath.Join(srcDir, name)
			info, err := os.Lstat(src)
			if err != nil || info.IsDir() {
				continue
			}
			if err := os.Symlink(src, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

// TestInstallShC5M1EmptyPidLock (C5-M1): the installer lock must
// not be stolen while its pid file is empty or missing — the
// holder mkdir'd the lock dir but has not written its pid yet.
// A fresh empty lock is held (refuse); an old empty lock is a
// torn write from a crashed run (steal and install); and a live
// pid on a lock older than 7 days is a recycled pid (steal).
func TestInstallShC5M1EmptyPidLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	installDir := filepath.Join(home, ".aixfy")
	lockDir := installDir + ".lock"

	// Fresh lock dir, no pid file at all: refuse, do not steal.
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallShDir(t, home, dist, installDir, "--no-modify-path")
	if err == nil {
		t.Fatalf("install with a fresh empty lock succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "already running") {
		t.Errorf("fresh-empty-lock refusal does not say another install is already running:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); !os.IsNotExist(err) {
		t.Errorf("fresh-empty-lock install left a binary behind")
	}
	if _, err := os.Stat(lockDir); err != nil {
		t.Errorf("refusing run removed a lock it does not own: %v", err)
	}

	// Same lock, 20 s old and still empty: stale — steal it and
	// install, leaving no lock behind.
	old := time.Now().Add(-20 * time.Second)
	if err := os.Chtimes(lockDir, old, old); err != nil {
		t.Fatal(err)
	}
	out, err = runInstallShDir(t, home, dist, installDir, "--no-modify-path")
	if err != nil {
		t.Fatalf("install with a 20 s old empty lock failed, want it to steal the lock and proceed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); err != nil {
		t.Errorf("installed binary missing after stale-empty-lock install: %v", err)
	}
	if _, err := os.Stat(lockDir); !os.IsNotExist(err) {
		t.Errorf("install left its lock dir behind")
	}

	// Live pid, but the lock dir is 8 days old: a recycled pid
	// must not block installs forever — steal and install.
	sleepCmd := exec.Command("sleep", "120")
	if err := sleepCmd.Start(); err != nil {
		t.Fatalf("starting sleep: %v", err)
	}
	defer func() { _ = sleepCmd.Process.Kill() }()
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte(strconv.Itoa(sleepCmd.Process.Pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ancient := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(lockDir, ancient, ancient); err != nil {
		t.Fatal(err)
	}
	_ = sleepCmd.Process.Kill()
	_ = sleepCmd.Wait()
	// Re-start: the pid must be live at install time.
	sleepCmd = exec.Command("sleep", "120")
	if err := sleepCmd.Start(); err != nil {
		t.Fatalf("starting sleep: %v", err)
	}
	defer func() { _ = sleepCmd.Process.Kill() }()
	if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte(strconv.Itoa(sleepCmd.Process.Pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(lockDir, ancient, ancient); err != nil {
		t.Fatal(err)
	}
	out, err = runInstallShDir(t, home, dist, installDir, "--no-modify-path")
	if err != nil {
		t.Fatalf("install with an 8-day-old lock held by a live pid failed, want it to steal the lock (recycled pid) and proceed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); err != nil {
		t.Errorf("installed binary missing after recycled-pid-lock install: %v", err)
	}
}

// TestInstallShC5M2SymlinkWithoutRealpath (C5-M2): on a machine
// without realpath (stock macOS), a symlinked install dir
// pointing at a refused dir must still be refused — the lexical
// canonicaliser cannot see through the link. With realpath the
// control refuses too; a link to an ordinary dir installs fine.
func TestInstallShC5M2SymlinkWithoutRealpath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	shared := filepath.Join(home, "sharedtmp")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "link")
	if err := os.Symlink(shared, link); err != nil {
		t.Fatal(err)
	}
	// Control: realpath on PATH refuses the link to the shared
	// temp dir.
	out, err := runInstallShDirEnv(t, home, dist, link, []string{"TMPDIR=" + shared}, "--no-modify-path")
	if err == nil {
		t.Fatalf("symlinked install dir into $TMPDIR succeeded with realpath present, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "shared temp directory") {
		t.Errorf("control refusal does not name the shared temp directory:\n%s", out)
	}

	// The finding: without realpath on PATH the same install
	// must still refuse.
	fakeBin := noRealpathBinDir(t)
	env := []string{"TMPDIR=" + shared, "PATH=" + fakeBin}
	out, err = runInstallShDirEnv(t, home, dist, link, env, "--no-modify-path")
	if err == nil {
		t.Fatalf("symlinked install dir into $TMPDIR succeeded without realpath, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "shared temp directory") {
		t.Errorf("no-realpath refusal does not name the shared temp directory:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(shared, "aixfy")); !os.IsNotExist(err) {
		t.Errorf("refused install left a binary in the link target")
	}

	// Positive control: a link to an ordinary dir installs fine
	// without realpath (the resolver must not refuse every link).
	ordinary := filepath.Join(home, "ordinary")
	if err := os.MkdirAll(ordinary, 0o755); err != nil {
		t.Fatal(err)
	}
	olink := filepath.Join(home, "olink")
	if err := os.Symlink(ordinary, olink); err != nil {
		t.Fatal(err)
	}
	out, err = runInstallShDirEnv(t, home, dist, olink, env, "--no-modify-path")
	if err != nil {
		t.Fatalf("symlinked install dir into an ordinary dir failed without realpath, want success: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(ordinary, "aixfy")); err != nil {
		t.Errorf("installed binary missing in the ordinary link target: %v", err)
	}
}

// TestInstallShC5L1SpacedTmpdir (C5-L1): a $TMPDIR containing a
// space must still be refused — the $TMPDIR entry used to be
// word-split in the shared-temp loop, so installing into exactly
// $TMPDIR proceeded.
func TestInstallShC5L1SpacedTmpdir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	tmpdir := filepath.Join(home, "my tmp")
	if err := os.MkdirAll(tmpdir, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallShDirEnv(t, home, dist, tmpdir, []string{"TMPDIR=" + tmpdir}, "--no-modify-path")
	if err == nil {
		t.Fatalf("install into a spaced $TMPDIR succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "shared temp directory") {
		t.Errorf("spaced-$TMPDIR refusal does not name the shared temp directory:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(tmpdir, "aixfy")); !os.IsNotExist(err) {
		t.Errorf("refused install left a binary in the spaced $TMPDIR")
	}
}

// TestInstallShC5L2SystemDirs (C5-L2, sh half): installing into a
// system directory itself must be refused in the installer — a
// later uninstall would RemoveAll the whole tree. A
// subdirectory of one stays allowed (guarded by the text half:
// the denylist compares exactly, never by prefix).
func TestInstallShC5L2SystemDirs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	for _, dir := range []string{"/usr/local", "/usr", "/opt", "/var", "/etc"} {
		out, err := runInstallShDir(t, home, dist, dir, "--no-modify-path")
		if err == nil {
			t.Errorf("install into %s succeeded, want a loud refusal:\n%s", dir, out)
			continue
		}
		if !strings.Contains(out, "refusing to install into") || !strings.Contains(out, "system directory") {
			t.Errorf("install into %s: refusal does not name the system directory:\n%s", dir, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "aixfy")); !os.IsNotExist(err) {
			t.Errorf("refused install left a binary in %s", dir)
		}
	}
	repoRoot := c5RepoRoot(t)
	data, err := os.ReadFile(filepath.Join(repoRoot, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	// The denylist must compare the resolved dir for exact
	// equality with each system root — a prefix match would
	// refuse the legitimate /usr/local/aixfy subdir install too.
	if !strings.Contains(text, `for _sys in /usr /usr/local /opt /var /etc /bin /sbin /lib /lib64 /System /Library /private /private/var /private/etc; do`) {
		t.Error("install.sh must refuse an exact system-root denylist (/usr, /usr/local, /opt, /var, /etc, /bin, /sbin, /lib, /lib64, /System, /Library, /private, /private/var, /private/etc)")
	}
	if !strings.Contains(text, `[ "$_cmp_install_dir" = "$(_guard_fold "$_sys")" ]`) {
		t.Error("install.sh system-dir denylist must compare for exact equality (a subdirectory of a system dir stays allowed)")
	}
}

// TestInstallShC5L3NewlineVersion (C5-L3): a newline-padded
// --version must normalise like the space-padded one —
// normalizeReleaseTag and install.ps1 strip newlines, but the
// install.sh sed trim could not strip a leading newline.
func TestInstallShC5L3NewlineVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")
	curlLog := filepath.Join(home, "curl.log")
	curlDir := fakeCurlDir(t)
	env := []string{
		"PATH=" + curlDir + ":/usr/local/bin:/usr/bin:/bin",
		"FAKE_CURL_LOG=" + curlLog,
	}
	for _, version := range []string{"\n1.0.0", "1.0.0\n", "\n 1.0.0 \n", "\n\n1.0.0"} {
		before, _ := os.ReadFile(curlLog)
		out, err := runInstallShArgs(t, home, env, "--install-dir", installDir, "--version", version)
		if err == nil {
			t.Fatalf("--version %q unexpectedly succeeded (the fake curl must fail every API call):\n%s", version, out)
		}
		if !strings.Contains(out, "Installing v1.0.0") {
			t.Errorf("--version %q: installer did not normalise to v1.0.0:\n%s", version, out)
		}
		if strings.Contains(out, "invalid version") {
			t.Errorf("--version %q: installer rejected a valid version:\n%s", version, out)
		}
		after, _ := os.ReadFile(curlLog)
		if added := string(after[len(before):]); !strings.Contains(added, "/releases/tags/v1.0.0") {
			t.Errorf("--version %q: no API call used the normalised tag (curl saw):\n%s", version, added)
		}
	}
}

// TestInstallShC5L4RefusesWhileUpgradeOrBuildRuns (C5-L4, sh
// half): the installer must refuse while an upgrade holds
// upgrade.lock or a build holds a marker in the install root —
// the locks are disjoint files, so neither side saw the other.
// A stale (dead-pid) upgrade lock must not block the install.
func TestInstallShC5L4RefusesWhileUpgradeOrBuildRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	installDir := filepath.Join(home, ".aixfy")
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pid := startSleepPid(t, "120")
	content := strconv.Itoa(pid) + "\n" + time.Now().UTC().Format(time.RFC3339) + "\n"

	// Live upgrade lock: refuse.
	if err := os.WriteFile(filepath.Join(installDir, "upgrade.lock"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallShDir(t, home, dist, installDir, "--no-modify-path")
	if err == nil {
		t.Fatalf("install with a live upgrade.lock succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "upgrade") || !strings.Contains(out, "already running") {
		t.Errorf("upgrade-lock refusal does not name the running upgrade:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); !os.IsNotExist(err) {
		t.Errorf("install refused by upgrade.lock left a binary behind")
	}

	// Stale upgrade lock (dead pid): proceed.
	if err := os.WriteFile(filepath.Join(installDir, "upgrade.lock"), []byte("999999999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = runInstallShDir(t, home, dist, installDir, "--no-modify-path")
	if err != nil {
		t.Fatalf("install with a stale upgrade.lock failed, want it to proceed: %v\n%s", err, out)
	}
	if err := os.Remove(filepath.Join(installDir, "upgrade.lock")); err != nil {
		t.Fatal(err)
	}

	// Live build marker: refuse.
	if err := os.WriteFile(filepath.Join(installDir, "aixfy-build-"+strconv.Itoa(pid)+".lock"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = runInstallShDir(t, home, dist, installDir, "--no-modify-path")
	if err == nil {
		t.Fatalf("install with a live build marker succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "build") || !strings.Contains(out, "already running") {
		t.Errorf("build-marker refusal does not name the running build:\n%s", out)
	}
}

// TestInstallShC5L10ZdotdirFreshShell (C5-L10, zsh half): with
// ZDOTDIR set elsewhere, the installer edits $ZDOTDIR/.zshrc —
// and the fresh-shell verification must read that file too, not
// $HOME/.zshrc (env -i used to drop ZDOTDIR, so a correct
// install printed a false "not on PATH yet" note).
func TestInstallShC5L10ZdotdirFreshShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh is not installed; the text half below already covers C5-L10")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	zdot := filepath.Join(home, "zdot")
	if err := os.MkdirAll(zdot, 0o755); err != nil {
		t.Fatal(err)
	}
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"SHELL=" + zsh, "ZDOTDIR=" + zdot}
	out, err := runInstallShDirEnv(t, home, dist, filepath.Join(home, ".aixfy"), env, "-y")
	if err != nil {
		t.Fatalf("install with ZDOTDIR set failed: %v\n%s", err, out)
	}
	rcData, err := os.ReadFile(filepath.Join(zdot, ".zshrc"))
	if err != nil {
		t.Fatalf("installer did not write $ZDOTDIR/.zshrc: %v", err)
	}
	if !strings.Contains(string(rcData), ".aixfy") {
		t.Errorf("$ZDOTDIR/.zshrc has no aixfy PATH line:\n%s", rcData)
	}
	if !strings.Contains(out, "Verified: 'aixfy' works from a fresh shell.") {
		t.Errorf("fresh-shell verification did not pass under ZDOTDIR (false-negative note?):\n%s", out)
	}
}

// TestInstallShC5L10FishXdgAndZshText (C5-L10, text halves): the
// fish rc file must honour $XDG_CONFIG_HOME, and the zsh
// fresh-shell check must pass ZDOTDIR through env -i.
func TestInstallShC5L10FishXdgAndZshText(t *testing.T) {
	repoRoot := c5RepoRoot(t)
	data, err := os.ReadFile(filepath.Join(repoRoot, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, `RC_FILE="${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish"`) {
		t.Error("install.sh fish rc file must honour $XDG_CONFIG_HOME (${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish)")
	}
	if !strings.Contains(text, `ZDOTDIR="$ZDOTDIR"`) {
		t.Error("install.sh zsh fresh-shell verification must pass ZDOTDIR through env -i")
	}
}

// TestInstallShC5L11ParentIsFile (C5-L11): when a parent
// component of --install-dir is a regular file, the installer
// must fail loudly naming the install dir — not die on a bare
// mkdir error under set -e.
func TestInstallShC5L11ParentIsFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	afile := filepath.Join(home, "afile")
	if err := os.WriteFile(afile, []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallShDir(t, home, dist, filepath.Join(afile, "aixfy"), "--no-modify-path")
	if err == nil {
		t.Fatalf("install under a regular file succeeded, want a loud refusal:\n%s", out)
	}
	if !strings.Contains(out, "cannot create the parent directory") {
		t.Errorf("parent-is-a-file failure does not name the parent directory:\n%s", out)
	}
	if !strings.Contains(out, afile) {
		t.Errorf("parent-is-a-file failure does not name the install dir:\n%s", out)
	}
}

// TestInstallShC5L6ReleaseJsonCapped (C5-L6, sh half): the
// release-JSON fetch (github_api) must carry the same 10 MiB cap
// as the other small downloads — it was the one small download
// left uncapped.
func TestInstallShC5L6ReleaseJsonCapped(t *testing.T) {
	fn := installShGuardFunc(t, "github_api")
	if strings.Count(fn, "--max-filesize 10485760") != 1 {
		t.Errorf("github_api must cap its curl_github call at 10 MiB (--max-filesize 10485760), found %d in:\n%s", strings.Count(fn, "--max-filesize 10485760"), fn)
	}
}

// repoRoot returns the repo root (two levels up from pkg/commands).
func c5RepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// TestInstallPs1C5Guards (C5-M1, C5-M2, C5-L2, C5-L6, C5-L9,
// C5-L12, and the C5-L4 probe): the Windows installer has no
// PowerShell in this sandbox, so these guard the script text
// (the live check is the CI windows-latest installer job) — the
// same pattern as TestInstallPs1Cycle3Guards.
func TestInstallPs1C5Guards(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// C5-M1: the lock's pid file carries pid + epoch, an
	// empty/missing pid file gets a grace sleep + re-read before
	// it may be stolen, a live pid on a lock older than 7 days
	// is stale (recycled pid), and the steal re-reads the pid
	// immediately before removing the lock.
	for _, want := range []string{
		`$([DateTimeOffset]::UtcNow.ToUnixTimeSeconds())`,
		"Start-Sleep -Seconds 1",
		"New-TimeSpan -Days 7",
		"New-TimeSpan -Seconds 10",
		"already running",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 install lock (C5-M1) is missing %q", want)
		}
	}
	// C5-M2: reparse points on the install dir are resolved
	// before the guard compares (GetFullPath never follows one).
	for _, want := range []string{
		"function Resolve-LinkPath",
		"Resolve-LinkPath $InstallDir",
		".LinkType",
		".Target",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 symlink resolution (C5-M2) is missing %q", want)
		}
	}
	// C5-L2: the system-dir denylist.
	for _, want := range []string{`C:\Windows`, `C:\Program Files`, "system directory"} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 system-dir denylist (C5-L2) is missing %q", want)
		}
	}
	// C5-L4: the installer probes the upgrade lock and live
	// build markers before taking its own lock.
	for _, want := range []string{
		"upgrade.lock",
		"aixfy-build-",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 cross-lock probe (C5-L4) is missing %q", want)
		}
	}
	// C5-L6: the release JSON is fetched to a file and
	// size-checked at 10 MiB instead of held unbounded in
	// memory by Invoke-RestMethod.
	if strings.Contains(text, "Invoke-RestMethod -Uri") {
		t.Error("install.ps1 must not fetch the release JSON with Invoke-RestMethod (C5-L6: unbounded in memory)")
	}
	if !strings.Contains(text, "Invoke-WebRequest -Uri $uri -Headers (Get-ApiHeaders) -UseBasicParsing -TimeoutSec 30 -OutFile $releaseFile") {
		t.Error("install.ps1 Get-Release must fetch the release JSON to a file with a 30 s bound (C5-L6)")
	}
	if !strings.Contains(text, `Test-DownloadSize -File $releaseFile -MaxBytes 10485760 -Label "release JSON"`) {
		t.Error("install.ps1 Get-Release must size-check the release JSON at 10 MiB (C5-L6)")
	}
	// C5-L9: the final PATH verification must compare entries
	// exactly (the FIMP-24 fix covered the session-add check,
	// not this one) — no substring -like on $env:Path remains.
	if strings.Contains(text, `$env:Path -like "*$InstallDir*"`) {
		t.Error("install.ps1 final PATH verification must not use the substring -like check (C5-L9)")
	}
	if !strings.Contains(text, "$sessionVerifyEntries -contains $InstallDir") {
		t.Error("install.ps1 final PATH verification must compare PATH entries exactly (C5-L9)")
	}
	// C5-L12: a stage symlink scan on both paths, refusing like
	// install.sh's check_stage_symlinks.
	for _, want := range []string{
		"function Test-NoStageSymlinks",
		".LinkType",
		"Test-NoStageSymlinks",
		"Refusing to install",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 stage symlink check (C5-L12) is missing %q", want)
		}
	}
	// Both call sites: the -FromDir path and the download path
	// (after Expand-Archive).
	if strings.Count(text, "Test-NoStageSymlinks") < 3 {
		t.Errorf("install.ps1 must call Test-NoStageSymlinks on both the -FromDir path and the download path, found %d mentions", strings.Count(text, "Test-NoStageSymlinks"))
	}
}

// TestInstallShC5M2ResolverUnit pins resolve_path_symlinks
// directly: a link, a link followed by "..", and a relative
// link target all resolve through the link; a plain path is
// unchanged; a symlink loop fails closed.
func TestInstallShC5M2ResolverUnit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only")
	}
	fn := installShGuardFunc(t, "resolve_path_symlinks")
	base := t.TempDir()
	// On macOS the temp dir lives under /var/folders/..., and
	// /var is a symlink to /private/var — the resolver resolves
	// every symlink component, so the expectations must be built
	// from the resolved base, not the lexical one. (On Linux the
	// resolved base is the same path, so this is a no-op there.)
	resolvedBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	wantReal := filepath.Join(resolvedBase, "real")
	wantEvil := filepath.Join(resolvedBase, "evil")
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	relLink := filepath.Join(base, "rellink")
	if err := os.Symlink("real", relLink); err != nil {
		t.Fatal(err)
	}
	loopA := filepath.Join(base, "loopA")
	loopB := filepath.Join(base, "loopB")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}
	run := func(path string) (string, error) {
		script := fn + "\nresolve_path_symlinks " + strconv.Quote(path) + "\n"
		cmd := exec.Command("bash", "-c", script)
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if got, err := run(link); err != nil || got != wantReal {
		t.Errorf("resolve_path_symlinks(%q) = %q, err %v; want %q", link, got, err, wantReal)
	}
	if got, err := run(link + "/../evil"); err != nil || got != wantEvil {
		t.Errorf("resolve_path_symlinks(%q) = %q, err %v; want %q (the .. must resolve through the link)", link+"/../evil", got, err, wantEvil)
	}
	if got, err := run(relLink); err != nil || got != wantReal {
		t.Errorf("resolve_path_symlinks(%q) = %q, err %v; want %q", relLink, got, err, wantReal)
	}
	if got, err := run(real); err != nil || got != wantReal {
		t.Errorf("resolve_path_symlinks(%q) = %q, err %v; want %q (a plain path resolves only through its own parents)", real, got, err, wantReal)
	}
	if _, err := run(loopA); err == nil {
		t.Errorf("resolve_path_symlinks(%q) succeeded on a symlink loop, want failure", loopA)
	}
}
