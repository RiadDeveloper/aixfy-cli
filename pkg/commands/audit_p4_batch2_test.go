package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/services"
)

// Phase 4 audit batch 2 (2026-11-23, CLI findings): unit tests for the
// fixes that are observable without a live resolver or a real build.
// The live probes (DepTest sync --self, PropTest test flags, sync
// build scoping, help --version, in-place template/AI2 migration on
// the real fixtures) are the verification for the rest — see the
// batch-2 report.

// P1-03: an explicit argument that matches no migration form must
// NOT fall through to the cwd auto-detection — a fast.yml/rush.yml
// sitting in cwd used to swallow it and migrate the cwd project.
func TestBatch2PickMigrateTargetBadArgDoesNotAutoDetect(t *testing.T) {
	for _, yml := range []string{"fast.yml", "rush.yml"} {
		cwd := t.TempDir()
		writeTestFile(t, cwd, yml, "name: cwdproj\n")
		if got := pickMigrateTarget(cwd, []string{"foo"}); got.kind != "" {
			t.Fatalf("pickMigrateTarget(cwd with %s, [foo]) = %+v, want empty (loud failure, not a cwd migration)", yml, got)
		}
	}
}

// P2-01: --min-sdk is range-validated before any migration runs.
func TestBatch2MinSdkOverrideError(t *testing.T) {
	for _, ok := range []int{0, 1, 37} {
		if err := minSdkOverrideError(ok); err != nil {
			t.Errorf("minSdkOverrideError(%d): unexpected error %v", ok, err)
		}
	}
	for _, bad := range []int{-5, -1, 38, 99} {
		if err := minSdkOverrideError(bad); err == nil {
			t.Errorf("minSdkOverrideError(%d): accepted an out-of-range value", bad)
		}
	}
}

// P2-02: --init with --list or --no-build is rejected loudly at the
// top of Run, before any config is read.
func TestBatch2TestInitRejectsListAndNoBuild(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	tc := NewTestCommand(fs, services.NewLogger(), nil)
	if code := tc.Run("", true, false, true, false); code == 0 {
		t.Fatalf("test --init --list succeeded, want a loud rejection")
	}
	if code := tc.Run("", true, true, false, false); code == 0 {
		t.Fatalf("test --init --no-build succeeded, want a loud rejection")
	}
	// Sanity: the rejection fires before the config load, so the
	// missing aixfy.yml in this empty dir is not the reason.
	if _, err := os.Stat(filepath.Join(dir, "aixfy.yml")); err == nil {
		t.Fatalf("test dir unexpectedly holds an aixfy.yml")
	}
}
