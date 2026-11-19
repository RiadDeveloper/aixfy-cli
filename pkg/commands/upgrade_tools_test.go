package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func writeTestFile(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSelectToolChanges(t *testing.T) {
	libRoot := t.TempDir()
	writeTestFile(t, libRoot, "tools/a.jar", "same")
	writeTestFile(t, libRoot, "tools/b.jar", "old-b")
	writeTestFile(t, libRoot, "tools/old.jar", "stale")
	// A file outside the managed dirs is never stale.
	writeTestFile(t, libRoot, "dependencies/com/example/x.jar", "user-data")

	manifest := &toolsManifest{Version: "v1.1.0", Files: map[string]string{
		"tools/a.jar": sha256Hex([]byte("same")),
		"tools/b.jar": sha256Hex([]byte("new-b")),
		"tools/c.jar": sha256Hex([]byte("new-c")),
	}}
	cs, err := selectToolChanges(libRoot, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if cs.Unchanged != 1 {
		t.Errorf("Unchanged = %d, want 1", cs.Unchanged)
	}
	wantChanged := []string{"tools/b.jar", "tools/c.jar"}
	if strings.Join(cs.Changed, ",") != strings.Join(wantChanged, ",") {
		t.Errorf("Changed = %v, want %v", cs.Changed, wantChanged)
	}
	if len(cs.Stale) != 1 || cs.Stale[0] != "tools/old.jar" {
		t.Errorf("Stale = %v, want [tools/old.jar]", cs.Stale)
	}
}

// TestApplyToolUpdatePreservesUserData is the core upgrade promise:
// changed tool files update, unchanged files are untouched (same bytes
// AND same mtime), stale tool files are removed, and user data — the
// dependency store, cache indexes, the user's icon, and any other
// user file — survives byte-for-byte.
func TestApplyToolUpdatePreservesUserData(t *testing.T) {
	libRoot := t.TempDir()
	extractDir := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "backup")

	aPath := writeTestFile(t, libRoot, "tools/a.jar", "old-a")
	uPath := writeTestFile(t, libRoot, "tools/unchanged.jar", "keep-me")
	writeTestFile(t, libRoot, "tools/stale.jar", "remove-me")
	writeTestFile(t, libRoot, "dependencies/com/example/demo/1.0/demo-1.0.jar", "user-dep")
	writeTestFile(t, libRoot, "cache/ExtensionDepsBox/index", "cache-index")
	writeTestFile(t, libRoot, "icon.png", "user-icon")
	writeTestFile(t, libRoot, "notes.txt", "user-notes")

	uInfoBefore, err := os.Stat(uPath)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, extractDir, "tools/a.jar", "new-a")
	writeTestFile(t, extractDir, "tools/fresh.jar", "fresh")

	manifest := &toolsManifest{Version: "v1.1.0", Files: map[string]string{
		"tools/a.jar":         sha256Hex([]byte("new-a")),
		"tools/unchanged.jar": sha256Hex([]byte("keep-me")),
		"tools/fresh.jar":     sha256Hex([]byte("fresh")),
	}}
	cs, err := selectToolChanges(libRoot, manifest)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := applyToolUpdate(libRoot, extractDir, backupDir, manifest, cs)
	if err != nil {
		t.Fatalf("applyToolUpdate: %v", err)
	}
	if len(applied) != 3 { // a.jar updated, fresh.jar added, stale.jar removed
		t.Errorf("applied = %v, want 3 entries", applied)
	}
	if got, _ := os.ReadFile(aPath); string(got) != "new-a" {
		t.Errorf("tools/a.jar = %q, want new-a", got)
	}
	uInfoAfter, err := os.Stat(uPath)
	if err != nil {
		t.Fatal(err)
	}
	if !uInfoAfter.ModTime().Equal(uInfoBefore.ModTime()) {
		t.Errorf("tools/unchanged.jar mtime changed — an unchanged file must be untouched")
	}
	if _, err := os.Stat(filepath.Join(libRoot, "tools", "stale.jar")); !os.IsNotExist(err) {
		t.Errorf("stale tool file was not removed")
	}
	for _, rel := range []string{
		"dependencies/com/example/demo/1.0/demo-1.0.jar",
		"cache/ExtensionDepsBox/index",
		"icon.png",
		"notes.txt",
	} {
		if _, err := os.Stat(filepath.Join(libRoot, filepath.FromSlash(rel))); err != nil {
			t.Errorf("user data %s did not survive the update: %v", rel, err)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(libRoot, "icon.png")); string(got) != "user-icon" {
		t.Errorf("icon.png changed")
	}
	if _, err := os.Stat(filepath.Join(libRoot, installedToolsManifestFile)); err != nil {
		t.Errorf("installed tools manifest was not written: %v", err)
	}
}

// TestApplyToolUpdateRollback: when a later file fails mid-update,
// restoreToolBackup puts the already-replaced files back.
func TestApplyToolUpdateRollback(t *testing.T) {
	libRoot := t.TempDir()
	extractDir := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "backup")

	writeTestFile(t, libRoot, "tools/a-first.jar", "old-a")
	// A directory where a file should be: the copy's rename fails,
	// AFTER a-first.jar was already replaced.
	if err := os.MkdirAll(filepath.Join(libRoot, "tools", "b-blocked.jar"), 0755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, extractDir, "tools/a-first.jar", "new-a")
	writeTestFile(t, extractDir, "tools/b-blocked.jar", "new-b")

	manifest := &toolsManifest{Version: "v1.1.0", Files: map[string]string{
		"tools/a-first.jar":   sha256Hex([]byte("new-a")),
		"tools/b-blocked.jar": sha256Hex([]byte("new-b")),
	}}
	cs := &toolChangeSet{Changed: []string{"tools/a-first.jar", "tools/b-blocked.jar"}}
	applied, err := applyToolUpdate(libRoot, extractDir, backupDir, manifest, cs)
	if err == nil {
		t.Fatal("applyToolUpdate succeeded, want it to fail on the directory target")
	}
	restoreToolBackup(libRoot, backupDir, applied)
	if got, _ := os.ReadFile(filepath.Join(libRoot, "tools", "a-first.jar")); string(got) != "old-a" {
		t.Errorf("after rollback tools/a-first.jar = %q, want old-a", got)
	}
}

// TestApplyToolUpdatePreVerifyFailureDeletesNothing is a regression
// test: when a file fails the pre-install checksum, applyToolUpdate
// returns before installing anything — and the rollback must NOT
// delete the good file that is still there. (An earlier version of
// restoreToolBackup removed every file in the change set without a
// backup, which deleted the untouched file.)
func TestApplyToolUpdatePreVerifyFailureDeletesNothing(t *testing.T) {
	libRoot := t.TempDir()
	extractDir := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "backup")
	writeTestFile(t, libRoot, "tools/a.jar", "old-a")
	writeTestFile(t, extractDir, "tools/a.jar", "tampered")

	manifest := &toolsManifest{Version: "v1.1.0", Files: map[string]string{
		"tools/a.jar": sha256Hex([]byte("new-a")),
	}}
	cs := &toolChangeSet{Changed: []string{"tools/a.jar"}}
	applied, err := applyToolUpdate(libRoot, extractDir, backupDir, manifest, cs)
	if err == nil {
		t.Fatal("applyToolUpdate accepted a file that fails its manifest checksum")
	}
	restoreToolBackup(libRoot, backupDir, applied)
	if got, err := os.ReadFile(filepath.Join(libRoot, "tools", "a.jar")); err != nil || string(got) != "old-a" {
		t.Errorf("after failed update + rollback, tools/a.jar = %q (err %v), want old-a", got, err)
	}
}

// TestApplyToolUpdateRejectsCorruptDownload: a file whose bytes do not
// match the manifest must fail BEFORE anything is installed.
func TestApplyToolUpdateRejectsCorruptDownload(t *testing.T) {
	libRoot := t.TempDir()
	extractDir := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "backup")
	writeTestFile(t, libRoot, "tools/a.jar", "old-a")
	writeTestFile(t, extractDir, "tools/a.jar", "tampered")

	manifest := &toolsManifest{Version: "v1.1.0", Files: map[string]string{
		"tools/a.jar": sha256Hex([]byte("new-a")),
	}}
	cs := &toolChangeSet{Changed: []string{"tools/a.jar"}}
	if _, err := applyToolUpdate(libRoot, extractDir, backupDir, manifest, cs); err == nil {
		t.Fatal("applyToolUpdate accepted a file that fails its manifest checksum")
	}
	if got, _ := os.ReadFile(filepath.Join(libRoot, "tools", "a.jar")); string(got) != "old-a" {
		t.Errorf("corrupt download changed the installed file to %q", got)
	}
}

func TestInstallLibRoot(t *testing.T) {
	dataDir := t.TempDir()
	// No lib/ anywhere: the data dir is the lib root (legacy
	// non-portable install — tool dirs at the data dir's top level).
	fs := &services.FileService{Cwd: t.TempDir(), AIXFYHomeDir: dataDir}
	if got := installLibRoot(fs); got != dataDir {
		t.Errorf("installLibRoot() = %q, want data dir %q", got, dataDir)
	}
	// A lib/ next to the working directory wins (portable install).
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cwd, "lib", "tools"), 0755); err != nil {
		t.Fatal(err)
	}
	fs2 := &services.FileService{Cwd: cwd, AIXFYHomeDir: dataDir}
	if got := installLibRoot(fs2); got != filepath.Join(cwd, "lib") {
		t.Errorf("installLibRoot() = %q, want %q", got, filepath.Join(cwd, "lib"))
	}
}
