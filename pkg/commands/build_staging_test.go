package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// Phase 4 (2026-11-23): a build killed mid-relocation left a stale
// `.AndroidRuntime.jar.relocated.*.tmp` in .AIXFY/build/raw/files/.
// The next build packed it into the .aix (11 MB for a 6 KB
// extension) and the build after that skipped as "up to date".
// The sweep below is the first line of defence, assemble()'s
// exclusion the second.

func newStagingTestBuildCommand(t *testing.T) (*BuildCommand, string) {
	t.Helper()
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	return &BuildCommand{fs: fs, lgr: services.NewLogger()}, dir
}

func writeStagingFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func TestSweepStaleScratchFiles(t *testing.T) {
	bc, _ := newStagingTestBuildCommand(t)
	raw := bc.fs.BuildRawDir()
	// Real outputs that must survive the sweep.
	writeStagingFile(t, raw, "components.json", `[{"type":"com.example.proptest.PropTest"}]`)
	writeStagingFile(t, raw, "files/AndroidRuntime.jar", "runtime")
	writeStagingFile(t, raw, "files/component_build_infos.json", `[]`)
	writeStagingFile(t, raw, "classes.jar", "dex")
	// Scratch left by killed builds, at several depths.
	writeStagingFile(t, raw, "files/.AndroidRuntime.jar.relocated.987654321.tmp", "stale-relocator-temp")
	writeStagingFile(t, raw, "files/.aixfy-copy-123456", "stale-copy-temp")
	writeStagingFile(t, raw, ".aixfy-jar-789", "stale-jar-temp")
	writeStagingFile(t, raw, "files/subdir/nested.tmp", "stale-nested-temp")

	bc.sweepStaleScratchFiles()

	for _, gone := range []string{
		"files/.AndroidRuntime.jar.relocated.987654321.tmp",
		"files/.aixfy-copy-123456",
		".aixfy-jar-789",
		"files/subdir/nested.tmp",
	} {
		if _, err := os.Stat(filepath.Join(raw, gone)); !os.IsNotExist(err) {
			t.Errorf("sweep left stale scratch file behind: %s", gone)
		}
	}
	for _, kept := range []string{
		"components.json",
		"files/AndroidRuntime.jar",
		"files/component_build_infos.json",
		"classes.jar",
	} {
		if _, err := os.Stat(filepath.Join(raw, kept)); err != nil {
			t.Errorf("sweep removed a real output %s: %v", kept, err)
		}
	}
	// Sweeping a clean staging dir is a no-op, not an error.
	bc.sweepStaleScratchFiles()
}

func TestAssembleSkipsStaleScratchFiles(t *testing.T) {
	bc, dir := newStagingTestBuildCommand(t)
	raw := bc.fs.BuildRawDir()
	writeStagingFile(t, raw, "components.json", `[{"type":"com.example.proptest.PropTest","name":"PropTest"}]`)
	writeStagingFile(t, raw, "files/component_build_infos.json", `[]`)
	writeStagingFile(t, raw, "files/AndroidRuntime.jar", "runtime")
	writeStagingFile(t, raw, "classes.jar", "dex")
	// Plant the exact stray from the incident, plus a second
	// scratch shape, and make the stray big enough that packing
	// it would be unmistakable.
	writeStagingFile(t, raw, "files/.AndroidRuntime.jar.relocated.987654321.tmp", strings.Repeat("x", 1<<20))
	writeStagingFile(t, raw, "files/.aixfy-copy-123456", "stale")

	cfg := &config.Config{Version: "1.0"}
	if err := bc.assemble(cfg); err != nil {
		t.Fatalf("assemble: %v", err)
	}
	aixPath := filepath.Join(dir, "out", "com.example.proptest.aix")
	zr, err := zip.OpenReader(aixPath)
	if err != nil {
		t.Fatalf("open built .aix: %v", err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if strings.Contains(f.Name, ".tmp") || strings.Contains(f.Name, ".aixfy-copy-") {
			t.Fatalf("built .aix packs a stale scratch file: %s", f.Name)
		}
	}
	found := false
	for _, f := range zr.File {
		if f.Name == "com.example.proptest/files/AndroidRuntime.jar" {
			found = true
		}
	}
	if !found {
		t.Fatalf("built .aix is missing files/AndroidRuntime.jar; entries: %v", zr.File)
	}
	if fi, err := os.Stat(aixPath); err != nil {
		t.Fatalf("stat .aix: %v", err)
	} else if fi.Size() > 64<<10 {
		t.Fatalf("built .aix is %d bytes — the 1 MB stray must not be in it", fi.Size())
	}
	// The sweep inside assemble() also removed the strays from
	// the staging dir, so a later build cannot pick them up.
	if _, err := os.Stat(filepath.Join(raw, "files", ".AndroidRuntime.jar.relocated.987654321.tmp")); !os.IsNotExist(err) {
		t.Errorf("assemble left the stale .tmp in the staging dir")
	}
}
