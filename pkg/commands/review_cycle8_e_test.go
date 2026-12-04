package commands

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"aixfy/pkg/services"
)

// E8-01 (cycle 8): a dev-only sync used to stamp last_sync.json
// with the current aixfy.yml lists even though it never synced the
// project dependencies — so a dependency (or excludes entry)
// removed from the yml kept shipping, because the next plain sync
// trusted the stamp and skipped the project sync. The stamp is now
// gated on the same `!onlyDev || force` condition as the IDE-file
// refresh: only a run that actually ran (or verified current) the
// project sync records it. These tests run the whole sync offline
// against a zero-dependency project whose tool tree symlinks to
// the real checkout (see realRepoLib), so no resolver ever runs.

func TestCycle8E_DevOnlySyncDoesNotStampLastSync(t *testing.T) {
	jdk17 := os.Getenv("HOME") + "/workspace/tools/jdk-17"
	if _, err := os.Stat(jdk17); err != nil {
		t.Skip("no JDK 17 at ~/workspace/tools/jdk-17")
	}
	t.Setenv("JAVA_HOME", jdk17)
	dir := t.TempDir()
	yml := filepath.Join(dir, "aixfy.yml")
	if err := os.WriteFile(yml, []byte("name: E8Test\n"), 0644); err != nil {
		t.Fatal(err)
	}
	root := ideRepoRoot(t)
	symlinkRepoToolTree(t, root, dir)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	metaPath := filepath.Join(fs.DotAIXFYDir(), "last_sync.json")

	// A full sync stamps the (empty) project state.
	if code := dc.RunSyncWithOptions(false, false, false, false, false, SyncOptions{}); code != 0 {
		t.Fatalf("full sync failed with %d, want 0", code)
	}
	before, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("full sync wrote no last_sync.json: %v", err)
	}
	// Backdate the stamp so any rewrite — even with identical
	// bytes — is visible as a changed mtime.
	stamp := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(metaPath, stamp, stamp); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	// Change a metadata-recorded list (an added excludes entry is
	// the finding's own example) and run a dev-only sync: it must
	// succeed, and must leave the stamp byte- and mtime-identical.
	// The old code rewrote it with the new excludes list, and the
	// next plain sync then skipped the project sync.
	if err := os.WriteFile(yml, []byte("name: E8Test\nexcludes:\n  - com.google.code.gson:gson\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if code := dc.RunSyncWithOptions(true, false, false, false, false, SyncOptions{}); code != 0 {
		t.Fatalf("dev-only sync failed with %d, want 0", code)
	}
	after, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("last_sync.json vanished after a dev-only sync: %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("dev-only sync rewrote last_sync.json:\nbefore: %s\nafter:  %s", before, after)
	}
	if fi, err := os.Stat(metaPath); err != nil {
		t.Fatal(err)
	} else if !fi.ModTime().Equal(stamp) {
		t.Fatalf("dev-only sync touched last_sync.json (mtime %v, want %v)", fi.ModTime(), stamp)
	}

	// A dev-only sync must not CREATE the stamp either.
	if err := os.Remove(metaPath); err != nil {
		t.Fatal(err)
	}
	if code := dc.RunSyncWithOptions(true, false, false, false, false, SyncOptions{}); code != 0 {
		t.Fatalf("second dev-only sync failed with %d, want 0", code)
	}
	if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
		t.Fatalf("dev-only sync created last_sync.json, want it untouched (missing)")
	}
}

func TestCycle8E_FullSyncStillStampsLastSync(t *testing.T) {
	jdk17 := os.Getenv("HOME") + "/workspace/tools/jdk-17"
	if _, err := os.Stat(jdk17); err != nil {
		t.Skip("no JDK 17 at ~/workspace/tools/jdk-17")
	}
	t.Setenv("JAVA_HOME", jdk17)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: E8Test\n"), 0644); err != nil {
		t.Fatal(err)
	}
	root := ideRepoRoot(t)
	symlinkRepoToolTree(t, root, dir)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	metaPath := filepath.Join(fs.DotAIXFYDir(), "last_sync.json")

	// A plain sync stamps even when there was no stamp before.
	if code := dc.RunSyncWithOptions(false, false, false, false, false, SyncOptions{}); code != 0 {
		t.Fatalf("plain sync failed with %d, want 0", code)
	}
	if _, err := os.Stat(metaPath); err != nil {
		t.Fatalf("plain sync wrote no last_sync.json: %v", err)
	}
}

// The `|| force` half of the gate: a --force run syncs the project
// deps even under --dev-deps, so it owns a project-sync outcome
// and must stamp it.
func TestCycle8E_ForcedDevOnlySyncStampsLastSync(t *testing.T) {
	jdk17 := os.Getenv("HOME") + "/workspace/tools/jdk-17"
	if _, err := os.Stat(jdk17); err != nil {
		t.Skip("no JDK 17 at ~/workspace/tools/jdk-17")
	}
	t.Setenv("JAVA_HOME", jdk17)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: E8Test\n"), 0644); err != nil {
		t.Fatal(err)
	}
	root := ideRepoRoot(t)
	symlinkRepoToolTree(t, root, dir)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	metaPath := filepath.Join(fs.DotAIXFYDir(), "last_sync.json")

	if code := dc.RunSyncWithOptions(true, false, true, false, false, SyncOptions{}); code != 0 {
		t.Fatalf("forced dev-only sync failed with %d, want 0", code)
	}
	if _, err := os.Stat(metaPath); err != nil {
		t.Fatalf("forced dev-only sync wrote no last_sync.json: %v", err)
	}
}
