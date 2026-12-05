package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// Review cycle 8, round 4, area C: installer / release scripts +
// jar security, plus the matrix M8R4-01 build-tools gap. Each test
// pins one C8R4 finding; see
// ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-r4-c.md
// and matrix-cycle-8-r4.md §7.

// ---------------------------------------------------------------------------
// C8R4-01: release.sh interpolates the unvalidated hmac-kid into the
// manifest JSON.
// ---------------------------------------------------------------------------

// TestReleaseShC8R4UnsafeKidRefused (C8R4-01, live bash): the
// release-manifest gate used to check only that the hmac-kid file
// exists, so a kid with a quote, a backslash or a newline passed
// it and the manifest writer stamped it verbatim into JSON — a
// signed-but-unparseable manifest. The gate must now refuse
// unsafe kids (same [A-Za-z0-9_.-] charset the token functions
// enforce), while a normal kid still passes and an empty kid
// still passes (the Go verifier treats an empty key_id as
// "verify against the single embedded key").
func TestReleaseShC8R4UnsafeKidRefused(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	script := filepath.Join(c5RepoRoot(t), "scripts", "jar-security-keys.sh")
	gate := c8r3ReleaseGateFunc(t)
	if gate != "jarsec_check_release_manifest_keys" {
		t.Fatalf("release.sh manifest gate calls %q, want jarsec_check_release_manifest_keys (C8R4-01)", gate)
	}

	runGate := func(t *testing.T, kid string) (string, error) {
		t.Helper()
		keyDir := c8r2Ed25519OnlyKeyDir(t)
		if err := os.WriteFile(filepath.Join(keyDir, "hmac-kid"), []byte(kid), 0o600); err != nil {
			t.Fatal(err)
		}
		check := "set -euo pipefail\nsource \"$1\"\n" + gate + "\n"
		cmd := exec.Command("bash", "-c", check, "gate-check", script)
		cmd.Env = c8r2MissingKeystoreEnv(t, keyDir)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Normal kid: pass. Empty kid: pass (documented, not unsafe).
	for _, kid := range []string{"k1", "ci-test-kid", "k1.2_3-4", ""} {
		if out, err := runGate(t, kid); err != nil {
			t.Errorf("release manifest gate failed with kid %q, want pass: %v\n%s (C8R4-01)", kid, err, out)
		}
	}

	// Hostile kids: refuse, naming the kid file.
	for _, kid := range []string{`k"1`, `k1\x`, "k1\ninjected\n", "k 1", "k1/k2"} {
		if out, err := runGate(t, kid); err == nil {
			t.Errorf("release manifest gate passed with unsafe kid %q, want failure (C8R4-01)", kid)
		} else if !strings.Contains(out, "unsafe hmac-kid") {
			t.Errorf("release manifest gate failure for kid %q does not name the unsafe kid:\n%s (C8R4-01)", kid, out)
		}
	}
}

// ---------------------------------------------------------------------------
// C8R4-02: the installers conflate 404 with auth failure.
// ---------------------------------------------------------------------------

// fakeCurlStatusDir returns a directory holding a fake `curl` that
// prints the HTTP status from FAKE_CURL_STATUS (as curl -w
// '%{http_code}' would) and always fails with exit 22 (like an
// HTTP error). install.sh's github_api captures the printed status
// in GITHUB_API_STATUS; the test drives the 404 / 401 / 000 cases
// through it without touching the network.
func fakeCurlStatusDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"printf '%s' \"$FAKE_CURL_STATUS\"\n" +
		"exit 22\n"
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestInstallShC8R4Version404NamesVersion (C8R4-02, live sh): a
// mistyped version used to be misdiagnosed as an auth problem —
// both repos 404 and the installer still said "is the repo
// private? set GH_TOKEN". With both repos 404 the error must say
// the release does not exist and to check the version number,
// with no token hint; with a 401 it must keep the token hint;
// with no HTTP status at all it must say the API could not be
// reached. The latest-release path gets the same distinction (a
// 404 there means neither repo has any release yet).
func TestInstallShC8R4Version404NamesVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	curlDir := fakeCurlStatusDir(t)
	run := func(t *testing.T, status string, args ...string) (string, error) {
		t.Helper()
		return runInstallShArgs(t, home, []string{
			"PATH=" + curlDir + ":/usr/local/bin:/usr/bin:/bin",
			"FAKE_CURL_STATUS=" + status,
		}, args...)
	}

	// 404 on both repos: name the missing version, no token hint.
	out, err := run(t, "404", "--version", "v9.9.9", "--install-dir", filepath.Join(home, ".aixfy"), "--no-modify-path")
	if err == nil {
		t.Fatalf("--version v9.9.9 unexpectedly succeeded with a 404ing curl:\n%s", out)
	}
	if !strings.Contains(out, "no release v9.9.9 exists on either repo") {
		t.Errorf("404 install must say the release does not exist, got:\n%s (C8R4-02)", out)
	}
	if !strings.Contains(out, "Check the version number") {
		t.Errorf("404 install must tell the user to check the version number, got:\n%s (C8R4-02)", out)
	}
	if strings.Contains(out, "is the repo private") {
		t.Errorf("404 install must not blame auth (a token cannot help), got:\n%s (C8R4-02)", out)
	}

	// 401 on both repos: the token hint stays.
	out, err = run(t, "401", "--version", "v9.9.9", "--install-dir", filepath.Join(home, ".aixfy"), "--no-modify-path")
	if err == nil {
		t.Fatalf("--version v9.9.9 unexpectedly succeeded with a 401ing curl:\n%s", out)
	}
	if !strings.Contains(out, "is the repo private") {
		t.Errorf("401 install must keep the token hint, got:\n%s (C8R4-02)", out)
	}
	if strings.Contains(out, "does not exist") {
		t.Errorf("401 install must not claim the release does not exist, got:\n%s (C8R4-02)", out)
	}

	// No HTTP status at all (000): a reachability failure.
	out, err = run(t, "000", "--version", "v9.9.9", "--install-dir", filepath.Join(home, ".aixfy"), "--no-modify-path")
	if err == nil {
		t.Fatalf("--version v9.9.9 unexpectedly succeeded with a 000ing curl:\n%s", out)
	}
	if !strings.Contains(out, "could not reach the GitHub release API") {
		t.Errorf("000 install must report the API as unreachable, got:\n%s (C8R4-02)", out)
	}

	// Latest-release path, 404 on both: neither repo has a release.
	out, err = run(t, "404", "--install-dir", filepath.Join(home, ".aixfy"), "--no-modify-path")
	if err == nil {
		t.Fatalf("latest install unexpectedly succeeded with a 404ing curl:\n%s", out)
	}
	if !strings.Contains(out, "has any release yet") {
		t.Errorf("404 latest install must say neither repo has any release, got:\n%s (C8R4-02)", out)
	}
	if strings.Contains(out, "is the repo private") {
		t.Errorf("404 latest install must not blame auth, got:\n%s (C8R4-02)", out)
	}
}

// TestInstallPs1C8R4ReleaseStatusAndDoctorGuard (C8R4-02 + C8R4-03,
// text pins): no PowerShell in this sandbox, so these guard the
// script text (the live check is the CI windows-latest installer
// job) -- the same pattern as TestInstallPs1Cycle3Guards.
func TestInstallPs1C8R4ReleaseStatusAndDoctorGuard(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// C8R4-02: Get-Release records the HTTP status instead of
	// swallowing every failure as $null, and the two throw sites
	// distinguish 404 (no such release) from 401/403 (auth).
	for _, want := range []string{
		"$script:GetReleaseStatus = 200",
		"$script:GetReleaseStatus = 0",
		"[int]$_.Exception.Response.StatusCode",
		"function Get-ReleaseFetchError",
		"if (($PrimaryStatus -eq 404) -and ($MirrorStatus -eq 404)) { return $NotFound }",
		"Neither $Repo nor $MirrorRepo has any release yet -- there is no latest release to install.",
		"Could not fetch release $Version from GitHub -- no release $Version exists on either repo ($Repo or $MirrorRepo). Check the version number; a token cannot help, the tag does not exist.",
		"Get-ReleaseFetchError $primaryStatus $script:GetReleaseStatus",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 404/auth distinction (C8R4-02) is missing %q", want)
		}
	}
	// The token hint survives for the auth case (both sites).
	if strings.Count(text, "is the repo private? set `$env:GH_TOKEN or `$env:GITHUB_TOKEN") < 2 {
		t.Error("install.ps1 must keep the token hint for the 401/403 case (C8R4-02)")
	}

	// C8R4-03: the R-22 doctor call is guarded -- a binary that
	// cannot launch must land in the blind branch (refuse +
	// Restore-Install), not abort in the trap. The exact call
	// appears once, inside try/catch, and the catch empties the
	// output so the gate below reads it as "no manifest check".
	call := "$doctorOut = & $installedExe doctor 2>&1 | Out-String"
	if strings.Count(text, call) != 1 {
		t.Errorf("install.ps1 R-22 doctor call must appear exactly once (guarded), found %d (C8R4-03)", strings.Count(text, call))
	}
	callIdx := strings.Index(text, call)
	tryIdx := strings.LastIndex(text[:callIdx], "try {")
	catchIdx := strings.Index(text[callIdx:], "} catch {")
	if tryIdx < 0 || catchIdx < 0 {
		t.Error("install.ps1 R-22 doctor call must sit inside try/catch (C8R4-03)")
	}
	if !strings.Contains(text, "$doctorOut = \"\"") {
		t.Error("install.ps1 doctor-call catch must empty $doctorOut so the blind branch refuses + rolls back (C8R4-03)")
	}
	// The file-level trap restores the previous install too, so
	// a terminating error after the swap cannot leave the broken
	// tree in place with .old backups behind.
	trapIdx := strings.Index(text, "trap {")
	restoreIdx := strings.Index(text, "if (Get-Command Restore-Install -ErrorAction SilentlyContinue) { Restore-Install }")
	if trapIdx < 0 || restoreIdx < 0 || restoreIdx < trapIdx {
		t.Error("install.ps1 trap must call Restore-Install (C8R4-03)")
	}
}

// ---------------------------------------------------------------------------
// M8R4-01: `aixfy apk` cannot find aapt2 from a default SDK install;
// doctor stays silent about build-tools.
// ---------------------------------------------------------------------------

// m8r4HomeSDK builds a fake SDK root under a temp HOME: fake
// build-tools/<version>/ binaries, nothing on PATH, no
// ANDROID_HOME — the stock-Studio-install shape.
func m8r4HomeSDK(t *testing.T, versions map[string][]string) string {
	t.Helper()
	home := t.TempDir()
	for v, tools := range versions {
		dir := filepath.Join(home, "Android", "Sdk", "build-tools", v)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		for _, tool := range tools {
			if err := os.WriteFile(filepath.Join(dir, tool), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
				t.Fatal(err)
			}
			// On Windows the build-tools lookup wants tool.exe
			// (buildToolsExeName), and checkBuildTools runs on
			// the host GOOS — so the fake SDK must hold the
			// .exe spelling too, or the doctor check never sees
			// the fake aapt2 on windows-latest (CI re-run
			// 47479272945). The bare name stays for the
			// goos="linux" callers; findInBuildTools matches
			// the exact name, so the extra file is inert there.
			// aidlExeName() already carries its own .exe, so
			// the suffix guard keeps it from doubling.
			if runtime.GOOS == "windows" && !strings.HasSuffix(tool, ".exe") {
				if err := os.WriteFile(filepath.Join(dir, tool+".exe"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	t.Setenv("HOME", home)
	// os.UserHomeDir reads USERPROFILE, not HOME, on Windows —
	// without this the finders below consult the real profile
	// there and never see the fake SDK (same pattern as
	// native_cpp_test.go / test_fake_exe_test.go).
	t.Setenv("USERPROFILE", home)
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	t.Setenv("PATH", t.TempDir())
	return home
}

func m8r4FileService(t *testing.T) *services.FileService {
	t.Helper()
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

// TestFindBuildToolsHomeSDKRoot (M8R4-01): the build-tools lookup
// must probe the Android Studio default SDK root ~/Android/Sdk —
// the same root NDK discovery already probes — so a stock Studio
// install's aapt2 is found with no ANDROID_HOME and no PATH entry.
// An ANDROID_HOME SDK still wins over the default root, and the
// highest version holding the tool wins.
func TestFindBuildToolsHomeSDKRoot(t *testing.T) {
	m8r4HomeSDK(t, map[string][]string{
		"35.0.0": {"aapt2", "zipalign"},
		"36.0.0": {"aapt2"},
	})
	fs := m8r4FileService(t)

	got, err := findBuildToolsBinary(fs, "aapt2", "linux")
	if err != nil {
		t.Fatalf("findBuildToolsBinary(aapt2) with build-tools only under ~/Android/Sdk: %v (M8R4-01)", err)
	}
	if !strings.Contains(got, filepath.Join("Android", "Sdk", "build-tools", "36.0.0", "aapt2")) {
		t.Errorf("aapt2 resolved to %q, want the 36.0.0 one under ~/Android/Sdk (M8R4-01)", got)
	}
	// Only 35.0.0 holds zipalign: the highest version WITH the
	// tool wins, not the highest version dir.
	got, err = findBuildToolsBinary(fs, "zipalign", "linux")
	if err != nil {
		t.Fatalf("findBuildToolsBinary(zipalign) with build-tools only under ~/Android/Sdk: %v (M8R4-01)", err)
	}
	if !strings.Contains(got, filepath.Join("Android", "Sdk", "build-tools", "35.0.0", "zipalign")) {
		t.Errorf("zipalign resolved to %q, want the 35.0.0 one under ~/Android/Sdk (M8R4-01)", got)
	}

	// An ANDROID_HOME SDK still wins over ~/Android/Sdk.
	envSdk := t.TempDir()
	envDir := filepath.Join(envSdk, "build-tools", "36.0.0")
	if err := os.MkdirAll(envDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envDir, "aapt2"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANDROID_HOME", envSdk)
	got, err = findBuildToolsBinary(fs, "aapt2", "linux")
	if err != nil {
		t.Fatalf("findBuildToolsBinary(aapt2) with ANDROID_HOME set: %v", err)
	}
	if !strings.HasPrefix(got, envSdk) {
		t.Errorf("aapt2 resolved to %q, want the ANDROID_HOME one under %s (M8R4-01)", got, envSdk)
	}
}

// TestFindBuildToolsBundledSDKRoot (final verification 2026-12-05):
// the build-tools lookup must probe aixfy's bundled-SDK location
// (~/workspace/tools/android-sdk) — the same root NDK discovery
// already probes — so doctor stops warning "aapt2 not found" while
// a working aapt2 sits in the same SDK root the NDK came from.
// An ANDROID_HOME SDK still wins over it, and the highest version
// holding the tool wins.
func TestFindBuildToolsBundledSDKRoot(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "workspace", "tools", "android-sdk", "build-tools", "36.0.0")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "aapt2"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	// os.UserHomeDir reads USERPROFILE, not HOME, on Windows —
	// without this the finder consults the real profile there
	// and never sees the fake SDK (see m8r4HomeSDK).
	t.Setenv("USERPROFILE", home)
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	t.Setenv("PATH", t.TempDir())
	fs := m8r4FileService(t)

	got, err := findBuildToolsBinary(fs, "aapt2", "linux")
	if err != nil {
		t.Fatalf("findBuildToolsBinary(aapt2) with build-tools only under ~/workspace/tools/android-sdk: %v", err)
	}
	if !strings.Contains(got, filepath.Join("workspace", "tools", "android-sdk", "build-tools", "36.0.0", "aapt2")) {
		t.Errorf("aapt2 resolved to %q, want the 36.0.0 one under ~/workspace/tools/android-sdk", got)
	}

	// An ANDROID_HOME SDK still wins over the bundled-SDK root.
	envSdk := t.TempDir()
	envDir := filepath.Join(envSdk, "build-tools", "36.0.0")
	if err := os.MkdirAll(envDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envDir, "aapt2"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANDROID_HOME", envSdk)
	got, err = findBuildToolsBinary(fs, "aapt2", "linux")
	if err != nil {
		t.Fatalf("findBuildToolsBinary(aapt2) with ANDROID_HOME set: %v", err)
	}
	if !strings.HasPrefix(got, envSdk) {
		t.Errorf("aapt2 resolved to %q, want the ANDROID_HOME one under %s", got, envSdk)
	}
}

// TestFindAidlToolHomeSDKRoot (M8R4-01): the same probe-order gap
// in findAidlTool — a stock Studio install's aidl under
// ~/Android/Sdk/build-tools must be found with no ANDROID_HOME
// and no PATH entry.
func TestFindAidlToolHomeSDKRoot(t *testing.T) {
	m8r4HomeSDK(t, map[string][]string{
		"36.0.0": {aidlExeName()},
	})
	fs := m8r4FileService(t)
	got, err := findAidlTool(fs)
	if err != nil {
		t.Fatalf("findAidlTool with aidl only under ~/Android/Sdk: %v (M8R4-01)", err)
	}
	if !strings.Contains(got, filepath.Join("Android", "Sdk", "build-tools", "36.0.0", aidlExeName())) {
		t.Errorf("aidl resolved to %q, want the 36.0.0 one under ~/Android/Sdk (M8R4-01)", got)
	}
}

// TestCheckBuildTools (M8R4-01): doctor must report build-tools
// presence — ok with the resolved aapt2 (naming its version) when
// the tools exist under a default SDK root, and a warning naming
// `aixfy apk` when no build-tools exist anywhere, so doctor never
// passes fully while `apk` cannot run.
func TestCheckBuildTools(t *testing.T) {
	m8r4HomeSDK(t, map[string][]string{
		"36.0.0": {"aapt2"},
	})
	dir := t.TempDir()
	check := testDoctorCommand(t, dir).checkBuildTools()
	if check.status != "ok" {
		t.Fatalf("checkBuildTools with aapt2 under ~/Android/Sdk: status = %q, want ok: %+v (M8R4-01)", check.status, check)
	}
	if !strings.Contains(check.detail, "36.0.0") {
		t.Fatalf("checkBuildTools ok detail %q does not name the build-tools version (M8R4-01)", check.detail)
	}

	// Nothing anywhere: warn, naming `aixfy apk`. USERPROFILE
	// must move too — m8r4HomeSDK pointed it at the fake home
	// above, and on Windows os.UserHomeDir reads it, not HOME,
	// so leaving it would still find that aapt2.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	check = testDoctorCommand(t, dir).checkBuildTools()
	if check.status != "warn" {
		t.Fatalf("checkBuildTools with no build-tools anywhere: status = %q, want warn: %+v (M8R4-01)", check.status, check)
	}
	if !strings.Contains(check.detail, "aixfy apk") {
		t.Fatalf("checkBuildTools warn detail %q does not say `aixfy apk` cannot run (M8R4-01)", check.detail)
	}
	if check.fix == "" || !strings.Contains(check.fix, "sdkmanager") {
		t.Fatalf("checkBuildTools warn fix %q must name the sdkmanager install (M8R4-01)", check.fix)
	}
}
