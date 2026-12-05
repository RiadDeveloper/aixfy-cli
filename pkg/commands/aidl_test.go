package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// findAidlTool must pick the highest build-tools version, not the
// first directory listed: a lexical sort would put "9.0.0" above
// "36.0.0".
func TestFindAidlToolPicksHighestBuildTools(t *testing.T) {
	sdk := t.TempDir()
	for _, v := range []string{"35.0.0", "36.0.0", "9.0.0"} {
		dir := filepath.Join(sdk, "build-tools", v)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		tool := filepath.Join(dir, aidlExeName())
		if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
			t.Fatalf("write fake aidl: %v", err)
		}
	}
	t.Setenv("ANDROID_HOME", sdk)
	t.Setenv("ANDROID_SDK_ROOT", "")
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	got, err := findAidlTool(fs)
	if err != nil {
		t.Fatalf("findAidlTool: %v", err)
	}
	if !strings.HasSuffix(got, filepath.Join("build-tools", "36.0.0", aidlExeName())) {
		t.Fatalf("expected the 36.0.0 aidl, got %s", got)
	}
}

// findAidlTool must prefer the release build-tools over the RC of
// the same version (C8): the old numeric tie-break put the longer
// RC string first, so a 36.0.0-rc1 install shadowed a 36.0.0 one.
func TestFindAidlToolPrefersReleaseOverRc(t *testing.T) {
	sdk := t.TempDir()
	for _, v := range []string{"36.0.0-rc1", "36.0.0", "35.0.0"} {
		dir := filepath.Join(sdk, "build-tools", v)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		tool := filepath.Join(dir, aidlExeName())
		if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
			t.Fatalf("write fake aidl: %v", err)
		}
	}
	t.Setenv("ANDROID_HOME", sdk)
	t.Setenv("ANDROID_SDK_ROOT", "")
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	got, err := findAidlTool(fs)
	if err != nil {
		t.Fatalf("findAidlTool: %v", err)
	}
	if !strings.HasSuffix(got, filepath.Join("build-tools", "36.0.0", aidlExeName())) {
		t.Fatalf("expected the 36.0.0 release aidl, got %s", got)
	}
}

// findAidlTool must fall back to ANDROID_SDK_ROOT when ANDROID_HOME
// is unset, and fail loudly (naming the fix) when no SDK exists at
// all — a project with .aidl files must never silently skip the
// AIDL step.
func TestFindAidlToolSdkRootFallbackAndMissing(t *testing.T) {
	sdk := t.TempDir()
	dir := filepath.Join(sdk, "build-tools", "36.0.0")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, aidlExeName()), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write fake aidl: %v", err)
	}
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", sdk)
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	got, err := findAidlTool(fs)
	if err != nil {
		t.Fatalf("findAidlTool via ANDROID_SDK_ROOT: %v", err)
	}
	if !strings.HasSuffix(got, filepath.Join("36.0.0", aidlExeName())) {
		t.Fatalf("expected the 36.0.0 aidl, got %s", got)
	}

	// No SDK anywhere and no aidl on PATH: the error must say how
	// to get one, not just "not found".
	t.Setenv("ANDROID_HOME", t.TempDir())
	t.Setenv("ANDROID_SDK_ROOT", "")
	t.Setenv("PATH", t.TempDir()) // a PATH with no aidl in it
	// Point HOME at an empty dir too: findAidlTool also probes
	// the Android Studio default SDK roots under the home dir
	// (~/Android/Sdk, and ~/Library/Android/sdk on macOS), so a
	// real SDK installed on the machine would otherwise leak in
	// and the "no aidl anywhere" case would find it.
	setTestHome(t, t.TempDir())
	if _, err := findAidlTool(fs); err == nil {
		t.Fatal("expected an error with no aidl anywhere, got nil")
	} else if !strings.Contains(err.Error(), "sdkmanager") {
		t.Fatalf("missing-tool error must name the install fix, got: %v", err)
	}
}

// compareBuildToolsVersion: dotted numerics compare numerically,
// and a non-version directory never beats a real version.
func TestCompareBuildToolsVersion(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"36.0.0", "35.0.0", 1},
		{"35.0.0", "36.0.0", -1},
		{"36.0.0", "36.0.0", 0},
		{"9.0.0", "36.0.0", -1},
		{"36.0.0", "junk", 1},
		{"junk", "36.0.0", -1},
		// C8: a bare release beats the same version's RC.
		{"36.0.0", "36.0.0-rc1", 1},
		{"36.0.0-rc1", "36.0.0", -1},
		{"36.0.0-rc2", "36.0.0-rc1", 1},
		{"36.0.0-rc1", "36.0.0-rc1", 0},
		{"35.0.0", "36.0.0-rc1", -1},
	}
	for _, c := range cases {
		got := compareBuildToolsVersion(c.a, c.b)
		sign := 0
		if got > 0 {
			sign = 1
		} else if got < 0 {
			sign = -1
		}
		if sign != c.want {
			t.Errorf("compareBuildToolsVersion(%q, %q) = %d, want sign %d", c.a, c.b, got, c.want)
		}
	}
}

// TestCompileAidlFilesRealTool runs the real `aidl` from the
// sandbox Android SDK over a small interface and checks the
// generated Java lands under the gen dir with the Stub class the
// extension code calls. Skipped when no SDK is present (CI has no
// Android SDK either — the live AidlTest build covers it there).
func TestCompileAidlFilesRealTool(t *testing.T) {
	sdk := "/home/hatch/workspace/tools/android-sdk"
	tool := filepath.Join(sdk, "build-tools", "36.0.0", aidlExeName())
	if _, err := os.Stat(tool); err != nil {
		t.Skip("no Android SDK build-tools in the sandbox, skipping real-aidl test")
	}
	t.Setenv("ANDROID_HOME", sdk)
	t.Setenv("ANDROID_SDK_ROOT", "")

	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	srcDir := filepath.Join(dir, "src", "com", "example", "aidltest")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	aidlFile := filepath.Join(srcDir, "ICalculator.aidl")
	aidlSrc := "package com.example.aidltest;\n\ninterface ICalculator {\n    int add(int a, int b);\n    String greet(String name);\n}\n"
	if err := os.WriteFile(aidlFile, []byte(aidlSrc), 0644); err != nil {
		t.Fatalf("write .aidl: %v", err)
	}

	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	generated, err := bc.compileAidlFiles([]string{aidlFile})
	if err != nil {
		t.Fatalf("compileAidlFiles: %v", err)
	}
	if len(generated) != 1 {
		t.Fatalf("expected 1 generated Java file, got %d: %v", len(generated), generated)
	}
	want := filepath.Join(fs.BuildGenAidlDir(), "com", "example", "aidltest", "ICalculator.java")
	if generated[0] != want {
		t.Fatalf("expected generated file at %s, got %s", want, generated[0])
	}
	data, err := os.ReadFile(want)
	if err != nil {
		t.Fatalf("read generated Java: %v", err)
	}
	for _, needle := range []string{
		"public interface ICalculator extends android.os.IInterface",
		"public static abstract class Stub extends android.os.Binder",
		"int add(int a, int b)",
	} {
		if !strings.Contains(string(data), needle) {
			t.Fatalf("generated Java is missing %q:\n%s", needle, string(data))
		}
	}
}

// TestCompileAidlFilesBadAidlFailsLoudly: a .aidl file that does not
// parse must fail the build with the file named, not produce an
// empty gen dir that only dies later in javac.
func TestCompileAidlFilesBadAidlFailsLoudly(t *testing.T) {
	sdk := "/home/hatch/workspace/tools/android-sdk"
	tool := filepath.Join(sdk, "build-tools", "36.0.0", aidlExeName())
	if _, err := os.Stat(tool); err != nil {
		t.Skip("no Android SDK build-tools in the sandbox, skipping real-aidl test")
	}
	t.Setenv("ANDROID_HOME", sdk)
	t.Setenv("ANDROID_SDK_ROOT", "")

	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	srcDir := filepath.Join(dir, "src", "com", "example", "aidltest")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	aidlFile := filepath.Join(srcDir, "IBroken.aidl")
	if err := os.WriteFile(aidlFile, []byte("package com.example.aidltest;\ninterface IBroken {\n  this is not valid aidl;\n}\n"), 0644); err != nil {
		t.Fatalf("write .aidl: %v", err)
	}

	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if _, err := bc.compileAidlFiles([]string{aidlFile}); err == nil {
		t.Fatal("expected a loud error for a broken .aidl file, got nil")
	} else if !strings.Contains(err.Error(), "IBroken.aidl") {
		t.Fatalf("error must name the broken file, got: %v", err)
	}
}

// findAidlInBuildTools must find aidl.exe with no exec bits set:
// on Windows os.Stat never reports any 0111 bit, so a mode-0644
// file is exactly what a real Windows install looks like —
// rejecting it left the SDK build-tools lookup dead on Windows
// (audit 2026-11-22 NDK slice, P1-2).
func TestFindAidlInBuildToolsNoExecBit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "build-tools", "36.0.0")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	tool := filepath.Join(dir, aidlExeName())
	if err := os.WriteFile(tool, []byte("fake aidl"), 0644); err != nil {
		t.Fatalf("write fake aidl: %v", err)
	}
	if got := findAidlInBuildTools(filepath.Dir(dir)); got != tool {
		t.Fatalf("findAidlInBuildTools with a mode-0644 %s returned %q, want the tool", aidlExeName(), got)
	}
}

// Android (Phase 1): with no bundled build-tools in the tool
// tree, findAidlToolForGOOS("android") must fail loudly naming
// the limitation — never fall through to the desktop SDK/PATH
// probes, whose results would be meaningless on a phone.
func TestFindAidlToolAndroidWithoutBundledTool(t *testing.T) {
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	if _, err := findAidlToolForGOOS(fs, "android"); err == nil {
		t.Fatal("findAidlToolForGOOS(android) without a bundled aidl must fail")
	} else if !strings.Contains(err.Error(), "not supported yet on Android") {
		t.Fatalf("android aidl error = %q, want it to say AIDL is not supported yet on Android", err.Error())
	}
}

// Android: a bundled build-tools/aidl IS used when present.
func TestFindAidlToolAndroidBundledTool(t *testing.T) {
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	home := t.TempDir()
	// build-tools/ alone does not mark a tool tree (see
	// isToolTreeDir) — add a platform/ marker so ResolveLibPath
	// can resolve the bundled dir from this fixture.
	if err := os.MkdirAll(filepath.Join(home, "platform"), 0755); err != nil {
		t.Fatalf("mkdir platform: %v", err)
	}
	dir := filepath.Join(home, "build-tools", "36.0.0")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	tool := filepath.Join(dir, aidlExeName())
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write fake aidl: %v", err)
	}
	fs, err := services.NewFileService(home, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	got, err := findAidlToolForGOOS(fs, "android")
	if err != nil {
		t.Fatalf("findAidlToolForGOOS(android) with a bundled aidl: %v", err)
	}
	if got != tool {
		t.Fatalf("findAidlToolForGOOS(android) = %q, want %q", got, tool)
	}
}
