package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// Review round 2026-12-13, item 4: build-flow overlaps/caches —
// gated toolchain discovery, lazy jarScan cache, overlapped IDE
// refresh.

func overlapTestFS(t *testing.T) (string, *services.FileService, *services.LibService) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("AIXFY_HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: OverlapTest\nversion: '1.0'\nauto_version: false\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "src", "com", "example"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "com", "example", "Main.java"), []byte("package com.example;\nclass Main {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	return dir, fs, lib
}

// A project with no native config, no cpp/ and no .aidl file
// discovers no toolchain at all: every version is "" even when
// the machine has an SDK/NDK/CMake/strip/aidl installed (the
// fake SDK below would be found by the ungated discovery).
func TestFingerprintToolchainVersionsGated(t *testing.T) {
	dir, fs, lib := overlapTestFS(t)
	sdk := t.TempDir()
	aidl := filepath.Join(sdk, "build-tools", "36.0.0", aidlExeName())
	if err := os.MkdirAll(filepath.Dir(aidl), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(aidl, []byte("fake"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANDROID_HOME", sdk)
	t.Setenv("ANDROID_SDK_ROOT", "")

	bc := NewBuildCommand(fs, services.NewLogger(), lib)
	bc.fpMemo = &buildstate.FingerprintMemo{}
	cfg := &config.Config{Version: "1.0", MinSDK: 21}
	ndk, cmake, strip, aidlVer := bc.fingerprintToolchainVersions(cfg)
	if ndk != "" || cmake != "" || strip != "" || aidlVer != "" {
		t.Fatalf("non-native project discovered toolchain (%q, %q, %q, %q), want all empty", ndk, cmake, strip, aidlVer)
	}

	// An .aidl file turns the aidl lookup on — and only that.
	aidlSrc := filepath.Join(dir, "src", "com", "example", "ISvc.aidl")
	if err := os.WriteFile(aidlSrc, []byte("package com.example;\ninterface ISvc {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ndk, _, _, aidlVer = bc.fingerprintToolchainVersions(cfg)
	if aidlVer != "36.0.0" {
		t.Fatalf("aidl project aidlVersion = %q, want 36.0.0", aidlVer)
	}
	if ndk != "" {
		t.Fatalf("aidl-only project discovered NDK %q", ndk)
	}
}

// A native project discovers exactly what the ungated code did:
// the explicit NDK's revision and its llvm-strip version, with
// the strip tool found from the already-discovered NDK dir.
func TestFingerprintToolchainVersionsNative(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake strip is a shell script")
	}
	hosts := ndkHostPrebuiltDirs()
	if len(hosts) == 0 {
		t.Skip("no NDK host toolchain can run on this host")
	}
	_, fs, lib := overlapTestFS(t)
	ndk := filepath.Join(t.TempDir(), "ndk")
	strip := filepath.Join(ndk, "toolchains", "llvm", "prebuilt", hosts[0], "bin", stripExeName())
	if err := os.MkdirAll(filepath.Dir(strip), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(strip, []byte("#!/bin/sh\necho 'LLVM version 19.0.1'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ndk, "source.properties"), []byte("Pkg.Revision = 28.2.13676358\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANDROID_NDK_HOME", "")
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")

	if got := findStripToolInNDK(ndk); got != strip {
		t.Fatalf("findStripToolInNDK = %q, want %q", got, strip)
	}
	bc := NewBuildCommand(fs, services.NewLogger(), lib)
	bc.fpMemo = &buildstate.FingerprintMemo{}
	cfg := &config.Config{Version: "1.0", MinSDK: 21, Native: &config.NativeConfig{NdkPath: ndk}}
	ndkVer, _, stripVer, aidlVer := bc.fingerprintToolchainVersions(cfg)
	if ndkVer != "28.2.13676358" {
		t.Fatalf("ndkVersion = %q, want the explicit NDK's revision", ndkVer)
	}
	if stripVer != "LLVM version 19.0.1" {
		t.Fatalf("stripVersion = %q, want the NDK strip's version line", stripVer)
	}
	if aidlVer != "" {
		t.Fatalf("native project without .aidl discovered aidl %q", aidlVer)
	}
}

// The persistent jarScan cache loads on first jarScan, not at
// Run start: a fingerprint-skip build never pays its parse.
func TestJarScanCacheLazyLoad(t *testing.T) {
	_, fs, lib := overlapTestFS(t)
	bc := NewBuildCommand(fs, services.NewLogger(), lib)
	if bc.jarScanCacheLoaded {
		t.Fatal("jarScan cache marked loaded before any scan")
	}
	jar := filepath.Join(t.TempDir(), "x.jar")
	writeTestJar(t, jar)
	if _, err := bc.jarScan(jar); err != nil {
		t.Fatalf("jarScan: %v", err)
	}
	if !bc.jarScanCacheLoaded {
		t.Fatal("first jarScan did not load the persistent cache")
	}
}

// The deferred IDE refresh writes the same editor files the
// serial refresh does, captures its log lines instead of
// printing from the goroutine, and joins idempotently; the
// build's replay dedups warnings it already printed inline.
func TestDeferredIDERefreshOverlapsAndReplays(t *testing.T) {
	dir, fs, lib := overlapTestFS(t)
	cfg, err := config.LoadConfig(fs.ConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	dc.warned = map[string]bool{"already warned": true}
	dc.resolveCategoryCheckJar()
	starter := dc.prepareDeferredIDERefresh(cfg, nil, nil, nil, nil, nil)
	job := starter()
	res := job.join()
	if res.err != nil {
		t.Fatalf("deferred IDE refresh: %v", res.err)
	}
	for _, rel := range []string{".classpath", ".project", filepath.Join(".vscode", "settings.json")} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Fatalf("deferred refresh did not write %s: %v", rel, err)
		}
	}
	// Idempotent join: same result, no second wait.
	if again := job.join(); again.err != nil || len(again.lines) != len(res.lines) {
		t.Fatal("second join returned a different result")
	}

	// Replay dedup: a captured warning the build already
	// printed inline is not printed again; a fresh one is.
	lgr := services.NewLogger()
	bc := NewBuildCommand(fs, lgr, lib)
	bc.warnOnce("already warned")
	bc.ideJob = startIDERefresh(func() ([]ideLogLine, error) {
		return []ideLogLine{
			{level: "warn", msg: "already warned"},
			{level: "warn", msg: "fresh warning"},
			{level: "info", msg: "fresh info"},
		}, nil
	})
	out, _ := captureStdoutStderr(t, func() {
		if err := bc.joinIDERefresh(); err != nil {
			t.Errorf("joinIDERefresh: %v", err)
		}
		// Second join replays nothing.
		if err := bc.joinIDERefresh(); err != nil {
			t.Errorf("second joinIDERefresh: %v", err)
		}
	})
	if strings.Count(out, "already warned") != 0 {
		t.Fatalf("replay re-printed an inline warning:\n%s", out)
	}
	if strings.Count(out, "fresh warning") != 1 || strings.Count(out, "fresh info") != 1 {
		t.Fatalf("replay lines missing or duplicated:\n%s", out)
	}
}
