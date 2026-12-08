package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// P1-1 (audit 2026-11-23 cross-platform): the Windows default
// Android SDK location %LOCALAPPDATA%\Android\Sdk was never
// searched for the NDK or for aidl, so a stock Android Studio
// install on Windows (no ANDROID_HOME set) reported "no Android
// NDK found" / "aidl not found" despite a complete SDK sitting in
// the default location. The GOOS-parameterised finders let these
// tests exercise the Windows branch on Linux by passing
// "windows" explicitly.

// makeFakeWindowsSDK lays out a fake default SDK root under
// LOCALAPPDATA: <local>/Android/Sdk/ndk/<ndkVer>/source.properties
// and <local>/Android/Sdk/build-tools/<btVer>/aidl.
func makeFakeWindowsSDK(t *testing.T, local, ndkVer, btVer string) string {
	t.Helper()
	sdk := filepath.Join(local, "Android", "Sdk")
	ndkDir := filepath.Join(sdk, "ndk", ndkVer)
	if err := os.MkdirAll(ndkDir, 0755); err != nil {
		t.Fatalf("mkdir fake NDK: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ndkDir, "source.properties"), []byte("Pkg.Revision = "+ndkVer+"\n"), 0644); err != nil {
		t.Fatalf("write source.properties: %v", err)
	}
	btDir := filepath.Join(sdk, "build-tools", btVer)
	if err := os.MkdirAll(btDir, 0755); err != nil {
		t.Fatalf("mkdir fake build-tools: %v", err)
	}
	if err := os.WriteFile(filepath.Join(btDir, aidlExeName()), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write fake aidl: %v", err)
	}
	return sdk
}

func clearSDKEnvs(t *testing.T) {
	t.Helper()
	t.Setenv("ANDROID_NDK_HOME", "")
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	// An empty HOME so no home-based SDK/NDK can be found.
	// os.UserHomeDir reads USERPROFILE on Windows, not HOME,
	// so the fake home must be set there too or the real
	// profile (and any SDK under it) stays in play.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
}

func TestDefaultWindowsSDKRoot(t *testing.T) {
	t.Setenv("LOCALAPPDATA", "")
	if got := defaultWindowsSDKRoot(); got != "" {
		t.Fatalf("defaultWindowsSDKRoot with LOCALAPPDATA unset = %q, want empty", got)
	}
	local := filepath.Join(t.TempDir(), "Local")
	t.Setenv("LOCALAPPDATA", local)
	want := filepath.Join(local, "Android", "Sdk")
	if got := defaultWindowsSDKRoot(); got != want {
		t.Fatalf("defaultWindowsSDKRoot = %q, want %q", got, want)
	}
}

func TestFindNDKWithPathWindowsDefaultSDK(t *testing.T) {
	clearSDKEnvs(t)
	local := t.TempDir()
	sdk := makeFakeWindowsSDK(t, local, "28.2.13676358", "36.0.0")
	t.Setenv("LOCALAPPDATA", local)

	dir, ver := findNDKWithPathForGOOS("", "windows")
	want := filepath.Join(sdk, "ndk", "28.2.13676358")
	if dir != want || ver != "28.2.13676358" {
		t.Fatalf("findNDKWithPathForGOOS(windows) = (%q, %q), want (%q, 28.2.13676358)", dir, ver, want)
	}

	// The same SDK must NOT be probed on Linux/macOS — the
	// default root is a Windows-only location.
	if dir, _ := findNDKWithPathForGOOS("", "linux"); dir != "" {
		t.Fatalf("findNDKWithPathForGOOS(linux) found %q in the Windows default SDK, want nothing", dir)
	}
}

func TestFindNDKWithPathWindowsDefaultSDKLosesToEnv(t *testing.T) {
	clearSDKEnvs(t)
	local := t.TempDir()
	makeFakeWindowsSDK(t, local, "28.2.13676358", "36.0.0")
	t.Setenv("LOCALAPPDATA", local)

	// An explicit ANDROID_NDK_HOME still wins over the default SDK.
	envNDK := filepath.Join(t.TempDir(), "env-ndk")
	if err := os.MkdirAll(envNDK, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envNDK, "source.properties"), []byte("Pkg.Revision = 27.0.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANDROID_NDK_HOME", envNDK)
	dir, ver := findNDKWithPathForGOOS("", "windows")
	if dir != envNDK || ver != "27.0.0" {
		t.Fatalf("ANDROID_NDK_HOME must win over the default SDK, got (%q, %q)", dir, ver)
	}
}

func TestFindAidlToolWindowsDefaultSDK(t *testing.T) {
	clearSDKEnvs(t)
	local := t.TempDir()
	sdk := makeFakeWindowsSDK(t, local, "28.2.13676358", "36.0.0")
	t.Setenv("LOCALAPPDATA", local)
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}

	got, err := findAidlToolForGOOS(fs, "windows")
	if err != nil {
		t.Fatalf("findAidlToolForGOOS(windows): %v", err)
	}
	want := filepath.Join(sdk, "build-tools", "36.0.0", aidlExeName())
	if got != want {
		t.Fatalf("findAidlToolForGOOS(windows) = %q, want %q", got, want)
	}

	// On Linux the default SDK is not probed, so the same setup
	// fails loudly (and names the Windows root in the checked
	// list only when probed — here it must not be).
	if _, err := findAidlToolForGOOS(fs, "linux"); err == nil {
		t.Fatal("findAidlToolForGOOS(linux) must not find aidl in the Windows default SDK")
	} else if strings.Contains(err.Error(), "LOCALAPPDATA") {
		t.Fatalf("linux lookup must not mention LOCALAPPDATA: %v", err)
	}
}

// M-4 (review 2026-12-02 late): the macOS default Android SDK
// location ~/Library/Android/sdk was never searched for the NDK,
// aidl, or build-tools, so a stock Android Studio install on
// macOS (no ANDROID_HOME set) reported "no NDK" / "aidl not
// found" despite a complete SDK sitting in the default location
// — the exact gap the Windows probe above was added to fix. The
// GOOS-parameterised finders let these tests exercise the darwin
// branch on Linux by passing "darwin" explicitly. macOS itself
// is never run-tested here (no macOS runner in the sandbox or
// for non-release CI); these tests pin the probe path, not a
// live macOS run.

// makeFakeDarwinSDK lays out a fake default SDK root under HOME:
// <home>/Library/Android/sdk/ndk/<ndkVer>/source.properties and
// <home>/Library/Android/sdk/build-tools/<btVer>/aidl + aapt2.
func makeFakeDarwinSDK(t *testing.T, home, ndkVer, btVer string) string {
	t.Helper()
	sdk := filepath.Join(home, "Library", "Android", "sdk")
	ndkDir := filepath.Join(sdk, "ndk", ndkVer)
	if err := os.MkdirAll(ndkDir, 0755); err != nil {
		t.Fatalf("mkdir fake NDK: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ndkDir, "source.properties"), []byte("Pkg.Revision = "+ndkVer+"\n"), 0644); err != nil {
		t.Fatalf("write source.properties: %v", err)
	}
	btDir := filepath.Join(sdk, "build-tools", btVer)
	if err := os.MkdirAll(btDir, 0755); err != nil {
		t.Fatalf("mkdir fake build-tools: %v", err)
	}
	for _, tool := range []string{aidlExeName(), "aapt2"} {
		if err := os.WriteFile(filepath.Join(btDir, tool), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
			t.Fatalf("write fake %s: %v", tool, err)
		}
	}
	return sdk
}

func TestDefaultDarwinSDKRoot(t *testing.T) {
	// os.UserHomeDir reads USERPROFILE on Windows, so the
	// unset case must clear that too or the real profile
	// answers instead of "".
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	if got := defaultDarwinSDKRoot(); got != "" {
		t.Fatalf("defaultDarwinSDKRoot with HOME unset = %q, want empty", got)
	}
	home := t.TempDir()
	setTestHome(t, home)
	want := filepath.Join(home, "Library", "Android", "sdk")
	if got := defaultDarwinSDKRoot(); got != want {
		t.Fatalf("defaultDarwinSDKRoot = %q, want %q", got, want)
	}
}

func TestFindNDKWithPathDarwinDefaultSDK(t *testing.T) {
	clearSDKEnvs(t)
	t.Setenv("LOCALAPPDATA", "")
	home := t.TempDir()
	sdk := makeFakeDarwinSDK(t, home, "28.2.13676358", "36.0.0")
	setTestHome(t, home)

	dir, ver := findNDKWithPathForGOOS("", "darwin")
	want := filepath.Join(sdk, "ndk", "28.2.13676358")
	if dir != want || ver != "28.2.13676358" {
		t.Fatalf("findNDKWithPathForGOOS(darwin) = (%q, %q), want (%q, 28.2.13676358)", dir, ver, want)
	}

	// The same SDK must NOT be probed on Linux or Windows — the
	// default root is a macOS-only location.
	if dir, _ := findNDKWithPathForGOOS("", "linux"); dir != "" {
		t.Fatalf("findNDKWithPathForGOOS(linux) found %q in the macOS default SDK, want nothing", dir)
	}
	if dir, _ := findNDKWithPathForGOOS("", "windows"); dir != "" {
		t.Fatalf("findNDKWithPathForGOOS(windows) found %q in the macOS default SDK, want nothing", dir)
	}
}

func TestFindAidlToolDarwinDefaultSDK(t *testing.T) {
	clearSDKEnvs(t)
	t.Setenv("LOCALAPPDATA", "")
	home := t.TempDir()
	sdk := makeFakeDarwinSDK(t, home, "28.2.13676358", "36.0.0")
	setTestHome(t, home)
	t.Setenv("AIXFY_HOME", t.TempDir())
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}

	got, err := findAidlToolForGOOS(fs, "darwin")
	if err != nil {
		t.Fatalf("findAidlToolForGOOS(darwin): %v", err)
	}
	want := filepath.Join(sdk, "build-tools", "36.0.0", aidlExeName())
	if got != want {
		t.Fatalf("findAidlToolForGOOS(darwin) = %q, want %q", got, want)
	}

	// On Linux the default SDK is not probed, so the same setup
	// fails loudly (and must not name the macOS root).
	if _, err := findAidlToolForGOOS(fs, "linux"); err == nil {
		t.Fatal("findAidlToolForGOOS(linux) must not find aidl in the macOS default SDK")
	} else if strings.Contains(err.Error(), "Library/Android/sdk") {
		t.Fatalf("linux lookup must not mention the macOS default SDK: %v", err)
	}
}

func TestFindBuildToolsDarwinDefaultSDK(t *testing.T) {
	clearSDKEnvs(t)
	t.Setenv("LOCALAPPDATA", "")
	home := t.TempDir()
	sdk := makeFakeDarwinSDK(t, home, "28.2.13676358", "36.0.0")
	setTestHome(t, home)
	// Isolate PATH: some machines carry aapt2 on PATH (e.g. a
	// Debian android-sdk install), and the linux lookup below
	// must fail — it must not find the tool anywhere at all.
	t.Setenv("PATH", filepath.Join(home, "nopath"))
	t.Setenv("AIXFY_HOME", t.TempDir())
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}

	got, err := findBuildToolsBinary(fs, "aapt2", "darwin")
	if err != nil {
		t.Fatalf("findBuildToolsBinary(darwin): %v", err)
	}
	want := filepath.Join(sdk, "build-tools", "36.0.0", "aapt2")
	if got != want {
		t.Fatalf("findBuildToolsBinary(darwin) = %q, want %q", got, want)
	}

	// On Linux the default SDK is not probed, so the same setup
	// fails loudly (and must not name the macOS root).
	if _, err := findBuildToolsBinary(fs, "aapt2", "linux"); err == nil {
		t.Fatal("findBuildToolsBinary(linux) must not find aapt2 in the macOS default SDK")
	} else if strings.Contains(err.Error(), "Library/Android/sdk") {
		t.Fatalf("linux lookup must not mention the macOS default SDK: %v", err)
	}
}
