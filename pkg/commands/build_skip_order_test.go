package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// seedUpToDateProject builds a project whose up-front validations
// would ALL fail (xmls: names a missing file, native.compile with
// an armeabi-only target_abis and a garbage CMakeLists.txt), plus
// the cheap-warning inputs (a non-XML res file, an unlisted deps/
// jar), then records a last-build whose fingerprint matches the
// current inputs exactly — the state after a successful build of
// these same inputs. A build that runs validations/CMake/sync
// before the skip decision fails this project; a build that
// decides the skip first reports "up to date".
func seedUpToDateProject(t *testing.T, autoVersion bool) (dir string, fs *services.FileService, lib *services.LibService) {
	t.Helper()
	dir = t.TempDir()
	yml := "name: SkipOrderTest\n" +
		"xmls:\n  - xml/missing.xml\n" +
		"native:\n  compile: true\n  target_abis:\n    - armeabi\n"
	// auto_version defaults to true in LoadConfig; the skip
	// only exists with it explicitly off.
	if autoVersion {
		yml += "auto_version: true\n"
	} else {
		yml += "auto_version: false\n"
	}
	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("aixfy.yml", yml)
	write("src/com/example/Main.java", "package com.example;\nclass Main {}\n")
	write("cpp/CMakeLists.txt", "this is not cmake at all\n")
	write("res/drawable/icon.png", "not really a png")
	write("deps/unlisted.jar", "not really a jar")
	aixBytes := []byte("recorded aix")
	write("out/skipordertest.aix", string(aixBytes))

	var err error
	fs, err = services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err = services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	cfg, err := config.LoadConfig(fs.ConfigFile())
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	// Mirror Run's fingerprint inputs for a plain --maven build.
	cfg.Resolver = "maven"
	// Mirror Run's gated toolchain discovery exactly (this
	// project has native:/cpp, so the native versions are
	// discovered; it has no .aidl file, so the aidl version
	// contributes nothing even on a machine with build-tools).
	memo := &buildstate.FingerprintMemo{}
	bc := NewBuildCommand(fs, services.NewLogger(), lib)
	bc.fpMemo = memo
	ndkVersion, cmakeVersion, stripVersion, aidlVersion := bc.fingerprintToolchainVersions(cfg)
	fp, err := buildstate.ComputeFingerprint(fs, cfg, buildstate.FingerprintOptions{
		VersionedAix: cfg.VersionedAix, MinSdk: cfg.MinSDK,
		NDKVersion:   ndkVersion,
		CMakeVersion: cmakeVersion,
		StripVersion: stripVersion,
		AidlVersion:  aidlVersion,
		Memo:         memo,
	})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	sum := sha256.Sum256(aixBytes)
	if err := buildstate.WriteLastBuild(fs, buildstate.LastBuild{
		Version:     "1.0",
		Fingerprint: fp,
		AixFile:     filepath.Join(dir, "out", "skipordertest.aix"),
		AixSize:     int64(len(aixBytes)),
		AixSHA256:   hex.EncodeToString(sum[:]),
	}); err != nil {
		t.Fatalf("WriteLastBuild: %v", err)
	}
	return dir, fs, lib
}

func runSkipOrderBuild(t *testing.T, fs *services.FileService, lib *services.LibService) (int, string, []string) {
	t.Helper()
	lgr := services.NewLogger()
	bc := NewBuildCommand(fs, lgr, lib)
	var code int
	out, errOut := captureStdoutStderr(t, func() {
		// Plain build, --maven (9th argument).
		code = bc.Run(false, false, false, false, false, false, false, false, true, 0, false, false, false)
	})
	return code, out + errOut, lgr.Warnings()
}

// TestSkipDecisionBeforeValidations: with inputs identical to the
// recorded build, Run skips without running the validations, the
// CMake compile or the sync — all of which would fail this
// project — while the cheap warnings still print.
func TestSkipDecisionBeforeValidations(t *testing.T) {
	_, fs, lib := seedUpToDateProject(t, false)
	code, out, warnings := runSkipOrderBuild(t, fs, lib)
	if code != 0 {
		t.Fatalf("up-to-date build exited %d, want the skip; output:\n%s", code, out)
	}
	if !strings.Contains(out, "is up to date") {
		t.Fatalf("no up-to-date line; output:\n%s", out)
	}
	joined := strings.Join(warnings, "\n")
	for _, want := range []string{"res/drawable/icon.png", "unlisted.jar", "armeabi"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("skip path dropped the cheap warning naming %q; warnings:\n%s", want, joined)
		}
	}
}

// TestChangedInputRebuildsAndValidates: the same project with one
// input changed misses the fingerprint, takes the rebuild path,
// and the up-front validation fails loudly before compile.
func TestChangedInputRebuildsAndValidates(t *testing.T) {
	dir, fs, lib := seedUpToDateProject(t, false)
	src := filepath.Join(dir, "src", "com", "example", "Main.java")
	if err := os.WriteFile(src, []byte("package com.example;\nclass Main { int x; }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runSkipOrderBuild(t, fs, lib)
	if code == 0 {
		t.Fatalf("changed-input build succeeded, want the xmls validation failure; output:\n%s", out)
	}
	if !strings.Contains(out, "missing.xml") {
		t.Fatalf("rebuild path did not fail on the missing xmls file; output:\n%s", out)
	}
	if strings.Contains(out, "is up to date") {
		t.Fatalf("changed-input build skipped; output:\n%s", out)
	}
}

// TestAutoVersionNeverSkips: auto_version defeats the skip even
// with a matching fingerprint, so the rebuild path (and its
// validations) still runs.
func TestAutoVersionNeverSkips(t *testing.T) {
	_, fs, lib := seedUpToDateProject(t, true)
	code, out, _ := runSkipOrderBuild(t, fs, lib)
	if code == 0 || strings.Contains(out, "is up to date") {
		t.Fatalf("auto_version build skipped (code %d); output:\n%s", code, out)
	}
	if !strings.Contains(out, "missing.xml") {
		t.Fatalf("auto_version rebuild did not reach validation; output:\n%s", out)
	}
}
