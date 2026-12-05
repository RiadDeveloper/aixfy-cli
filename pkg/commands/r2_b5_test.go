package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/services"
)

// TestAidlToolVersion (R2-B5): the fingerprint must cover the aidl
// build-tools version, so aidlToolVersion reports the version
// directory of the aidl findAidlTool resolves — "36.0.0", not the
// tool path — and "" when no versioned aidl exists.
func TestAidlToolVersion(t *testing.T) {
	mkSDK := func(t *testing.T, versions ...string) string {
		t.Helper()
		sdk := t.TempDir()
		for _, v := range versions {
			dir := filepath.Join(sdk, "build-tools", v)
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatalf("mkdir %s: %v", dir, err)
			}
			if err := os.WriteFile(filepath.Join(dir, aidlExeName()), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
				t.Fatalf("write fake aidl: %v", err)
			}
		}
		return sdk
	}
	newFS := func(t *testing.T) *services.FileService {
		t.Helper()
		fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
		if err != nil {
			t.Fatalf("NewFileService: %v", err)
		}
		return fs
	}

	// Highest build-tools version wins, same as findAidlTool.
	t.Setenv("ANDROID_HOME", mkSDK(t, "35.0.0", "36.0.0", "9.0.0"))
	t.Setenv("ANDROID_SDK_ROOT", "")
	if got := aidlToolVersion(newFS(t)); got != "36.0.0" {
		t.Fatalf("aidlToolVersion with 35/36/9 SDK = %q, want %q", got, "36.0.0")
	}

	// Single version reports itself.
	t.Setenv("ANDROID_HOME", mkSDK(t, "35.0.0"))
	if got := aidlToolVersion(newFS(t)); got != "35.0.0" {
		t.Fatalf("aidlToolVersion with 35-only SDK = %q, want %q", got, "35.0.0")
	}

	// No aidl anywhere: "" — never an error, never a stale
	// fingerprint contribution.
	t.Setenv("ANDROID_HOME", t.TempDir())
	t.Setenv("ANDROID_SDK_ROOT", "")
	t.Setenv("AIXFY_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // a PATH with no aidl in it
	// Point HOME at an empty dir too: findAidlTool also probes
	// the Android Studio default SDK roots under the home dir
	// (~/Android/Sdk, and ~/Library/Android/sdk on macOS), so a
	// real SDK installed on the machine (a macOS runner's
	// ~/Library/Android/sdk with aidl 37.0.0, say) would
	// otherwise leak in and report its version here.
	setTestHome(t, t.TempDir())
	if got := aidlToolVersion(newFS(t)); got != "" {
		t.Fatalf("aidlToolVersion with no aidl = %q, want empty", got)
	}
}
