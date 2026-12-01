package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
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
	if len(applied) != 5 { // a.jar updated, fresh.jar added, stale.jar removed, + manifest and sig (B-P2-15: they join applied so a rollback restores them)
		t.Errorf("applied = %v, want 5 entries", applied)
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

// The installed manifest must be the exact downloaded bytes, not a
// re-serialization: the .sig covers the downloaded bytes, and
// re-marshaling drops the trailing newline release.sh writes —
// which made the installed manifest fail its own signature on the
// next run, so every build after an upgrade failed with "manifest
// signature is INVALID".
func TestApplyToolUpdateWithSigInstallsManifestVerbatim(t *testing.T) {
	libRoot := t.TempDir()
	extractDir := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "backup")

	writeTestFile(t, extractDir, "tools/a.jar", "new-a")
	// release.sh format: MarshalIndent shape plus a trailing newline.
	raw := "{\n  \"version\": \"v1.1.0\",\n  \"files\": {\n    \"tools/a.jar\": \"" + sha256Hex([]byte("new-a")) + "\"\n  }\n}\n"
	var manifest toolsManifest
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		t.Fatal(err)
	}
	cs, err := selectToolChanges(libRoot, &manifest)
	if err != nil {
		t.Fatal(err)
	}
	sig := []byte("ZHVtbXktc2lnbmF0dXJl") // dummy base64; stored, not verified here
	if _, err := applyToolUpdateWithSig(libRoot, extractDir, backupDir, &manifest, []byte(raw), cs, sig, true); err != nil {
		t.Fatalf("applyToolUpdateWithSig: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(libRoot, installedToolsManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != raw {
		t.Fatalf("installed manifest differs from the downloaded bytes:\n got %q\nwant %q", got, raw)
	}
	gotSig, err := os.ReadFile(filepath.Join(libRoot, installedToolsManifestSigFile))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotSig) != string(sig) {
		t.Fatalf("installed .sig = %q, want %q", gotSig, sig)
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

// P2 T1 3b: a stale-scan walk error must fail loudly, not silently
// skip the unreadable subtree. A path longer than PATH_MAX makes
// ReadDir fail even as root, which is what the test uses — the tree
// is built in chdir steps, because mkdir itself cannot take a path
// longer than PATH_MAX either.
//
// Windows cannot run this mechanism: the absolute-path ceiling
// there is 32,767 characters, and a tree built by chdir steps can
// only ever approach it, never cross it — the current directory
// itself cannot exceed it, so the deepest existing path stays
// just under the limit and the walk over existing paths never
// fails. The walk-error-must-fail-loudly rule itself is the same
// code on every OS (filepath.WalkDir's error reaches the caller
// unchanged), and Linux pins it; on Windows the test is skipped
// rather than weakened into a shape that cannot fail.
func TestSelectToolChangesWalkErrorFailsLoudly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a chdir-built tree cannot overflow the 32,767-character path ceiling on Windows, so the walk cannot fail this way there")
	}
	libRoot := t.TempDir()
	writeTestFile(t, libRoot, "tools/a.jar", "same")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(cwd) }()
	deep := filepath.Join(libRoot, "tools")
	if err := os.Chdir(deep); err != nil {
		t.Fatal(err)
	}
	// ~400 nested dirs on Unix (PATH_MAX 4096): the walk hits
	// ENAMETOOLONG partway down.
	built := 0
	for i := 0; i < 400; i++ {
		if err := os.Mkdir("aaaaaaaaaa", 0755); err != nil {
			break
		}
		if err := os.Chdir("aaaaaaaaaa"); err != nil {
			break
		}
		built++
	}
	if built < 100 {
		t.Fatalf("built only %d deep levels, want a deep tree", built)
	}
	if err := os.Chdir(cwd); err != nil {
		t.Fatal(err)
	}
	manifest := &toolsManifest{Version: "v1.1.0", Files: map[string]string{
		"tools/a.jar": sha256Hex([]byte("same")),
	}}
	if _, err := selectToolChanges(libRoot, manifest); err == nil {
		t.Fatalf("selectToolChanges swallowed the walk error (stale scan silently incomplete)")
	}
}

// P2 T1 3c: backup() must only treat "not exist" as "nothing to
// back up" — any other Stat failure (here ELOOP from a symlink
// loop) must fail loudly instead of silently skipping the backup
// and then replacing the un-backed-up file.
func TestApplyToolUpdateBackupStatErrorFailsLoudly(t *testing.T) {
	libRoot := t.TempDir()
	extractDir := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "backup")

	loop := filepath.Join(libRoot, "tools", "a.jar")
	if err := os.MkdirAll(filepath.Dir(loop), 0755); err != nil {
		t.Fatal(err)
	}
	// Symlink loop: Stat follows it and fails with ELOOP.
	if err := os.Symlink(loop, loop); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	writeTestFile(t, extractDir, "tools/a.jar", "new-a")

	manifest := &toolsManifest{Version: "v1.1.0", Files: map[string]string{
		"tools/a.jar": sha256Hex([]byte("new-a")),
	}}
	cs := &toolChangeSet{Changed: []string{"tools/a.jar"}}
	_, err := applyToolUpdate(libRoot, extractDir, backupDir, manifest, cs)
	if err == nil {
		t.Fatalf("applyToolUpdate replaced an un-backed-up file without an error")
	}
	if !strings.Contains(err.Error(), "backing up") {
		t.Fatalf("applyToolUpdate error %q does not blame the backup step", err.Error())
	}
}

// P2 T1 3d: the rollback's first walk restores whatever is in the
// backup dir — files outside the managed tool dirs must not be
// written back into the install (here the user's icon.png).
func TestRestoreToolBackupIgnoresNonManagedFiles(t *testing.T) {
	libRoot := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "backup")
	writeTestFile(t, libRoot, "icon.png", "user-icon")
	writeTestFile(t, backupDir, "icon.png", "evil-icon")
	writeTestFile(t, backupDir, "tools/a.jar", "old-a")
	writeTestFile(t, libRoot, "tools/a.jar", "new-a")

	restoreToolBackup(libRoot, backupDir, []string{"tools/a.jar"})
	if got, _ := os.ReadFile(filepath.Join(libRoot, "icon.png")); string(got) != "user-icon" {
		t.Fatalf("rollback overwrote user data outside the managed dirs: icon.png = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(libRoot, "tools", "a.jar")); string(got) != "old-a" {
		t.Fatalf("rollback did not restore the managed file: tools/a.jar = %q", got)
	}
}

// B-P2-8: a leftover backup from an earlier crashed run must not
// be restored by this run's rollback — only files this run
// applied are ever put back. Here the backup dir holds a stale
// tools/b.jar (backed up by a crashed run, never touched by this
// one) next to the applied tools/a.jar: after rollback, a.jar is
// restored to its old bytes and b.jar keeps its good bytes.
func TestRestoreToolBackupIgnoresStaleLeftovers(t *testing.T) {
	libRoot := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "backup")
	writeTestFile(t, backupDir, "tools/a.jar", "old-a")
	writeTestFile(t, backupDir, "tools/b.jar", "stale-b")
	writeTestFile(t, libRoot, "tools/a.jar", "new-a")
	writeTestFile(t, libRoot, "tools/b.jar", "good-b")

	restoreToolBackup(libRoot, backupDir, []string{"tools/a.jar"})
	if got, _ := os.ReadFile(filepath.Join(libRoot, "tools", "a.jar")); string(got) != "old-a" {
		t.Fatalf("rollback did not restore the applied file: tools/a.jar = %q, want old-a", got)
	}
	if got, _ := os.ReadFile(filepath.Join(libRoot, "tools", "b.jar")); string(got) != "good-b" {
		t.Fatalf("rollback overwrote an untouched file from a stale backup: tools/b.jar = %q, want good-b", got)
	}
}

// Layout redesign (2026-11-23): `aixfy upgrade` migrates an old
// lib/ install to the new layout in place before comparing the
// manifest. Tool dirs move to their new homes (d8.jar/r8.jar to
// optimizers/r8/, not tools/), user data moves out of lib/ too, the
// empty lib/ wrapper is removed, and a second run is a no-op.
// B-P2-14: rewriting a CacheBox index must keep the file's
// permissions — the temp-file + rename write used to leave the
// JSON at 0600 (CreateTemp's mode) instead of its original 0644.
func TestRewriteCacheBoxPathsKeepsPermissions(t *testing.T) {
	home := t.TempDir()
	// The translated target must exist, or the entry is not
	// rewritten at all: lib/tools/d8.jar -> optimizers/r8/d8.jar.
	writeTestFile(t, home, "optimizers/r8/d8.jar", "d8")
	oldPath := filepath.Join(home, "lib", "tools", "d8.jar")
	newPath := filepath.Join(home, "optimizers", "r8", "d8.jar")

	box := map[string]resolver.Artifact{
		"com.example:d8:1.0": {Coordinate: "com.example:d8:1.0", ArtifactFile: oldPath},
	}
	raw, err := json.MarshalIndent(box, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	boxPath := filepath.Join(home, "cache", "build-libs.json")
	if err := os.MkdirAll(filepath.Dir(boxPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(boxPath, raw, 0644); err != nil {
		t.Fatal(err)
	}
	// The original mode (umask may narrow the 0644 above) is what
	// the rewrite must preserve — the failure was 0600.
	before, err := os.Stat(boxPath)
	if err != nil {
		t.Fatal(err)
	}

	rewriteCacheBoxPaths(boxPath, home, filepath.Join(home, "lib")+string(filepath.Separator))

	fi, err := os.Stat(boxPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("rewritten CacheBox JSON mode = %o, want the original %o", fi.Mode().Perm(), before.Mode().Perm())
	}
	after, err := os.ReadFile(boxPath)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]resolver.Artifact
	if err := json.Unmarshal(after, &got); err != nil {
		t.Fatal(err)
	}
	if got["com.example:d8:1.0"].ArtifactFile != newPath {
		t.Fatalf("ArtifactFile = %q, want %q", got["com.example:d8:1.0"].ArtifactFile, newPath)
	}
}

// B-P2-15: the installed manifest (+ sig) rolls back with the
// tool files. A later failure (binary extraction/swap) used to
// leave the new manifest in place while the old tool files came
// back — the install then claimed new tool versions with old
// files, and the next run thought the tools were up to date.
func TestApplyToolUpdateManifestRollsBack(t *testing.T) {
	libRoot := t.TempDir()
	extractDir := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "backup")

	writeTestFile(t, libRoot, "tools/a.jar", "old-a")
	oldManifest := "{\"version\":\"v1.0.0\",\"files\":{}}\n"
	oldSig := "old-sig"
	writeTestFile(t, libRoot, installedToolsManifestFile, oldManifest)
	writeTestFile(t, libRoot, installedToolsManifestSigFile, oldSig)
	writeTestFile(t, extractDir, "tools/a.jar", "new-a")
	raw := "{\n  \"version\": \"v1.1.0\",\n  \"files\": {\n    \"tools/a.jar\": \"" + sha256Hex([]byte("new-a")) + "\"\n  }\n}\n"
	var manifest toolsManifest
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		t.Fatal(err)
	}
	cs := &toolChangeSet{Changed: []string{"tools/a.jar"}}
	applied, err := applyToolUpdateWithSig(libRoot, extractDir, backupDir, &manifest, []byte(raw), cs, []byte("new-sig"), true)
	if err != nil {
		t.Fatalf("applyToolUpdateWithSig: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(libRoot, installedToolsManifestFile)); string(got) != raw {
		t.Fatalf("new manifest was not installed: %q", got)
	}

	// A later step fails: roll back.
	restoreToolBackup(libRoot, backupDir, applied)
	if got, _ := os.ReadFile(filepath.Join(libRoot, "tools", "a.jar")); string(got) != "old-a" {
		t.Errorf("after rollback tools/a.jar = %q, want old-a", got)
	}
	if got, _ := os.ReadFile(filepath.Join(libRoot, installedToolsManifestFile)); string(got) != oldManifest {
		t.Errorf("after rollback manifest = %q, want the old manifest %q", got, oldManifest)
	}
	if got, _ := os.ReadFile(filepath.Join(libRoot, installedToolsManifestSigFile)); string(got) != oldSig {
		t.Errorf("after rollback manifest sig = %q, want %q", got, oldSig)
	}
}

// B-P2-15 (fresh install): with no old manifest, a rollback
// removes the newly installed manifest instead of leaving it
// behind claiming tools that were rolled back.
func TestApplyToolUpdateManifestRemovedOnFreshInstallRollback(t *testing.T) {
	libRoot := t.TempDir()
	extractDir := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "backup")

	writeTestFile(t, extractDir, "tools/a.jar", "new-a")
	raw := "{\n  \"version\": \"v1.1.0\",\n  \"files\": {\n    \"tools/a.jar\": \"" + sha256Hex([]byte("new-a")) + "\"\n  }\n}\n"
	var manifest toolsManifest
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		t.Fatal(err)
	}
	cs := &toolChangeSet{Changed: []string{"tools/a.jar"}}
	applied, err := applyToolUpdateWithSig(libRoot, extractDir, backupDir, &manifest, []byte(raw), cs, []byte("new-sig"), true)
	if err != nil {
		t.Fatalf("applyToolUpdateWithSig: %v", err)
	}
	restoreToolBackup(libRoot, backupDir, applied)
	if _, err := os.Stat(filepath.Join(libRoot, installedToolsManifestFile)); !os.IsNotExist(err) {
		t.Errorf("after rollback of a fresh install, the new manifest is still there (err %v)", err)
	}
	if _, err := os.Stat(filepath.Join(libRoot, installedToolsManifestSigFile)); !os.IsNotExist(err) {
		t.Errorf("after rollback of a fresh install, the new manifest sig is still there (err %v)", err)
	}
	if _, err := os.Stat(filepath.Join(libRoot, "tools", "a.jar")); !os.IsNotExist(err) {
		t.Errorf("after rollback of a fresh install, the new tool file is still there (err %v)", err)
	}
}

func TestMigrateOldLayout(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, home, "lib/android/android-36/android.jar", "android")
	writeTestFile(t, home, "lib/appinventor/AndroidRuntime.jar", "runtime")
	writeTestFile(t, home, "lib/appinventor/annotations.jar", "annotations")
	writeTestFile(t, home, "lib/kotlin-compiler/kotlin-compiler-2.4.21.jar", "kotlinc")
	writeTestFile(t, home, "lib/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar", "xtend")
	writeTestFile(t, home, "lib/proguard/proguard-7.10.0.jar", "proguard")
	writeTestFile(t, home, "lib/tools/aixfy-processor.jar", "processor")
	writeTestFile(t, home, "lib/tools/d8.jar", "d8")
	writeTestFile(t, home, "lib/tools/jetifier.jar", "jetifier")
	writeTestFile(t, home, "lib/dependencies/com/example/foo/1.0/foo-1.0.jar", "dep")
	writeTestFile(t, home, "lib/cache/ai2-provided-deps.json", "{}")
	// A CacheBox index whose stored paths still point at lib/:
	// the foo entry heals (its jar lands under dependencies/),
	// the gone entry stays verbatim (no translated file exists),
	// and the Maven-cache entry stays verbatim (no lib/ prefix).
	boxJSON := fmt.Sprintf(`{
  "com.example:foo:1.0": {
    "coordinate": "com.example:foo:1.0",
    "scope": "compile",
    "artifactFile": %q,
    "sourcesJar": "",
    "dependencies": null,
    "packaging": "jar"
  },
  "com.example:gone:1.0": {
    "coordinate": "com.example:gone:1.0",
    "scope": "compile",
    "artifactFile": %q,
    "sourcesJar": "",
    "dependencies": null,
    "packaging": "jar"
  },
  "com.google.android.material:material:1.9.0": {
    "coordinate": "com.google.android.material:material:1.9.0",
    "scope": "compile",
    "artifactFile": %q,
    "sourcesJar": "",
    "dependencies": null,
    "packaging": "jar"
  }
}`,
		filepath.ToSlash(filepath.Join(home, "lib", "dependencies", "com", "example", "foo", "1.0", "foo-1.0.jar")),
		filepath.ToSlash(filepath.Join(home, "lib", "dependencies", "com", "example", "gone", "1.0", "gone-1.0.jar")),
		filepath.ToSlash(filepath.Join(home, "maven-cache", "maven2", "com", "google", "android", "material", "material", "1.9.0", "material-1.9.0.aar")))
	writeTestFile(t, home, "lib/cache/build-libs.json", boxJSON)

	migrated, err := migrateOldLayout(home)
	if err != nil {
		t.Fatalf("migrateOldLayout: %v", err)
	}
	if !migrated {
		t.Fatal("migrateOldLayout returned false on an old-layout tree")
	}
	for rel, want := range map[string]string{
		"platform/android-36/android.jar":                          "android",
		"runtime/AndroidRuntime.jar":                               "runtime",
		"runtime/annotations.jar":                                  "annotations",
		"compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar":     "kotlinc",
		"compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar": "xtend",
		"optimizers/proguard/proguard-7.10.0.jar":                  "proguard",
		"tools/aixfy-processor.jar":                                "processor",
		"optimizers/r8/d8.jar":                                     "d8",
		"tools/jetifier.jar":                                       "jetifier",
		"dependencies/com/example/foo/1.0/foo-1.0.jar":             "dep",
		"cache/ai2-provided-deps.json":                             "{}",
	} {
		got, err := os.ReadFile(filepath.Join(home, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("migrated file missing: %s (%v)", rel, err)
		} else if string(got) != want {
			t.Errorf("migrated file %s = %q, want %q", rel, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "lib")); !os.IsNotExist(err) {
		t.Errorf("lib/ still exists after migration (err %v)", err)
	}
	if _, err := os.Stat(filepath.Join(home, "tools", "d8.jar")); !os.IsNotExist(err) {
		t.Error("d8.jar landed in tools/ instead of optimizers/r8/")
	}

	// The moved CacheBox index was rewritten in place: the entry
	// whose jar exists at the new home points there now, the
	// unhealable and Maven entries are byte-identical.
	boxRaw, err := os.ReadFile(filepath.Join(home, "cache", "build-libs.json"))
	if err != nil {
		t.Fatalf("migrated build-libs.json missing: %v", err)
	}
	var box map[string]resolver.Artifact
	if err := json.Unmarshal(boxRaw, &box); err != nil {
		t.Fatalf("migrated build-libs.json does not parse: %v", err)
	}
	if got := filepath.Clean(box["com.example:foo:1.0"].ArtifactFile); got != filepath.Join(home, "dependencies", "com", "example", "foo", "1.0", "foo-1.0.jar") {
		t.Errorf("box foo entry = %q, want the new-layout path", box["com.example:foo:1.0"].ArtifactFile)
	}
	if got := filepath.Clean(box["com.example:gone:1.0"].ArtifactFile); got != filepath.Join(home, "lib", "dependencies", "com", "example", "gone", "1.0", "gone-1.0.jar") {
		t.Errorf("box gone entry was rewritten: %q", box["com.example:gone:1.0"].ArtifactFile)
	}
	if got := box["com.google.android.material:material:1.9.0"].ArtifactFile; !strings.Contains(filepath.ToSlash(got), "com/google/android/material") {
		t.Errorf("box Maven entry was rewritten: %q", got)
	}

	// Second run: nothing left to move.
	migrated, err = migrateOldLayout(home)
	if err != nil {
		t.Fatalf("second migrateOldLayout: %v", err)
	}
	if migrated {
		t.Error("second migrateOldLayout returned true, want a no-op")
	}
}

// A legacy non-portable install has the old dir names at the data
// dir's top level (no lib/ wrapper) — those rename in place too.
func TestMigrateOldLayoutLegacyTopLevel(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, home, "android/android-36/android.jar", "android")
	writeTestFile(t, home, "appinventor/AndroidRuntime.jar", "runtime")
	writeTestFile(t, home, "tools/aixfy-processor.jar", "processor")
	writeTestFile(t, home, "tools/d8.jar", "d8")

	migrated, err := migrateOldLayout(home)
	if err != nil {
		t.Fatalf("migrateOldLayout: %v", err)
	}
	if !migrated {
		t.Fatal("migrateOldLayout returned false on a legacy top-level tree")
	}
	for _, rel := range []string{
		"platform/android-36/android.jar",
		"runtime/AndroidRuntime.jar",
		"tools/aixfy-processor.jar",
		"optimizers/r8/d8.jar",
	} {
		if _, err := os.Stat(filepath.Join(home, filepath.FromSlash(rel))); err != nil {
			t.Errorf("migrated file missing: %s (%v)", rel, err)
		}
	}
	for _, rel := range []string{"android", "appinventor"} {
		if _, err := os.Stat(filepath.Join(home, rel)); !os.IsNotExist(err) {
			t.Errorf("old dir %s/ still exists after migration", rel)
		}
	}
}

// A new home that already exists is never clobbered: the old dir
// stays in place (the resolver's old-layout fallback still finds
// it) and the migration reports no move for it.
func TestMigrateOldLayoutNeverClobbers(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, home, "platform/android-36/android.jar", "new-android")
	writeTestFile(t, home, "lib/android/android-36/android.jar", "old-android")

	migrated, err := migrateOldLayout(home)
	if err != nil {
		t.Fatalf("migrateOldLayout: %v", err)
	}
	if migrated {
		t.Error("migrateOldLayout reported a move when the new home already existed")
	}
	got, err := os.ReadFile(filepath.Join(home, "platform", "android-36", "android.jar"))
	if err != nil || string(got) != "new-android" {
		t.Errorf("new-layout jar = %q, want new-android", got)
	}
	got, err = os.ReadFile(filepath.Join(home, "lib", "android", "android-36", "android.jar"))
	if err != nil || string(got) != "old-android" {
		t.Errorf("old-layout jar = %q, want old-android", got)
	}
}

// FP1-3 (2026-11-28): a fresh install has every tool file the
// manifest lists but no installed manifest (+sig) at all, so the
// zero-change upgrade path must still install it — otherwise
// layer-1 jar enforcement never activates.
func TestInstalledManifestDiffersFP13(t *testing.T) {
	raw := []byte("{\n  \"version\": \"v1.0.0\",\n  \"files\": {}\n}\n")
	sig := []byte("ZHVtbXktc2lnbmF0dXJl")
	cases := []struct {
		name       string
		setup      func(root string)
		sigPresent bool
		want       bool
	}{
		{"missing manifest", func(string) {}, true, true},
		{"identical manifest+sig", func(root string) {
			writeTestFile(t, root, installedToolsManifestFile, string(raw))
			writeTestFile(t, root, installedToolsManifestSigFile, string(sig))
		}, true, false},
		{"differing manifest", func(root string) {
			writeTestFile(t, root, installedToolsManifestFile, "{}\n")
			writeTestFile(t, root, installedToolsManifestSigFile, string(sig))
		}, true, true},
		{"missing sig", func(root string) {
			writeTestFile(t, root, installedToolsManifestFile, string(raw))
		}, true, true},
		{"differing sig", func(root string) {
			writeTestFile(t, root, installedToolsManifestFile, string(raw))
			writeTestFile(t, root, installedToolsManifestSigFile, "b3RoZXItc2ln")
		}, true, true},
		{"stale sig, release ships none", func(root string) {
			writeTestFile(t, root, installedToolsManifestFile, string(raw))
			writeTestFile(t, root, installedToolsManifestSigFile, string(sig))
		}, false, true},
		{"identical manifest, release ships none", func(root string) {
			writeTestFile(t, root, installedToolsManifestFile, string(raw))
		}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.setup(root)
			if got := installedManifestDiffers(root, raw, sig, tc.sigPresent); got != tc.want {
				t.Errorf("installedManifestDiffers = %v, want %v", got, tc.want)
			}
		})
	}
}

// FP1-3: applyToolUpdateWithSig with an empty change set (the
// zero-change upgrade path) installs exactly the manifest (+sig)
// and touches nothing else — this is what heals a fresh install.
func TestApplyToolUpdateEmptyChangesInstallsManifestFP13(t *testing.T) {
	libRoot := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "backup")
	writeTestFile(t, libRoot, "tools/a.jar", "same")
	writeTestFile(t, libRoot, "dependencies/com/example/x.jar", "user-data")

	raw := "{\n  \"version\": \"v1.0.0\",\n  \"files\": {\n    \"tools/a.jar\": \"" + sha256Hex([]byte("same")) + "\"\n  }\n}\n"
	var manifest toolsManifest
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		t.Fatal(err)
	}
	cs, err := selectToolChanges(libRoot, &manifest)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs.Changed) != 0 || len(cs.Stale) != 0 {
		t.Fatalf("test setup: want zero changes, got Changed=%v Stale=%v", cs.Changed, cs.Stale)
	}
	sig := []byte("ZHVtbXktc2lnbmF0dXJl")
	applied, err := applyToolUpdateWithSig(libRoot, "", backupDir, &manifest, []byte(raw), cs, sig, true)
	if err != nil {
		t.Fatalf("applyToolUpdateWithSig (empty changes): %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(libRoot, installedToolsManifestFile)); err != nil || string(got) != raw {
		t.Fatalf("installed manifest = %q (err %v), want the downloaded bytes verbatim", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(libRoot, installedToolsManifestSigFile)); err != nil || string(got) != string(sig) {
		t.Fatalf("installed .sig = %q (err %v), want %q", got, err, sig)
	}
	if len(applied) != 2 || applied[0] != installedToolsManifestFile || applied[1] != installedToolsManifestSigFile {
		t.Fatalf("applied = %v, want exactly the manifest + sig (rollback + summary depend on it)", applied)
	}
	if got, err := os.ReadFile(filepath.Join(libRoot, "tools/a.jar")); err != nil || string(got) != "same" {
		t.Fatalf("tool file changed by a manifest-only update: %q (err %v)", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(libRoot, "dependencies/com/example/x.jar")); err != nil || string(got) != "user-data" {
		t.Fatalf("user data touched by a manifest-only update: %q (err %v)", got, err)
	}
}

// FP2-21: if the manifest-signature write fails, the manifest must
// roll back with the tool files. The manifest used to join `applied`
// only after both writes succeeded, so a sig-write failure returned
// an applied list without the manifest — the rollback restored the
// old tools, the backup dir (holding the only copy of the old
// manifest) was deleted, and the new manifest stayed, claiming new
// hashes for old files. The trigger: a dangling symlink at the sig
// path — the backup sees nothing to back up, the manifest writes,
// and the sig write fails. The invariant asserted is that manifest
// and tools agree afterwards, whether the apply succeeded or failed
// and rolled back.
func TestApplyToolUpdateSigWriteFailureRollsBackManifest(t *testing.T) {
	libRoot := t.TempDir()
	extractDir := t.TempDir()
	backupDir := filepath.Join(t.TempDir(), "backup")

	writeTestFile(t, libRoot, "tools/a.jar", "old-a")
	oldManifest := "{\"version\":\"v1.0.0\",\"files\":{}}\n"
	writeTestFile(t, libRoot, installedToolsManifestFile, oldManifest)
	// No old sig — a dangling symlink at the sig path instead.
	sigPath := filepath.Join(libRoot, installedToolsManifestSigFile)
	if err := os.Symlink(filepath.Join(libRoot, "no-such-dir", "sig"), sigPath); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, extractDir, "tools/a.jar", "new-a")
	raw := "{\n  \"version\": \"v1.1.0\",\n  \"files\": {\n    \"tools/a.jar\": \"" + sha256Hex([]byte("new-a")) + "\"\n  }\n}\n"
	var manifest toolsManifest
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		t.Fatal(err)
	}
	cs := &toolChangeSet{Changed: []string{"tools/a.jar"}}
	applied, err := applyToolUpdateWithSig(libRoot, extractDir, backupDir, &manifest, []byte(raw), cs, []byte("new-sig"), true)
	if err == nil {
		// Atomic writes replace the dangling symlink, so the
		// apply can succeed outright: then everything must be
		// new, manifest included.
		if got, _ := os.ReadFile(filepath.Join(libRoot, installedToolsManifestFile)); string(got) != raw {
			t.Errorf("successful apply left manifest = %q, want the new manifest", got)
		}
		if got, _ := os.ReadFile(filepath.Join(libRoot, "tools", "a.jar")); string(got) != "new-a" {
			t.Errorf("successful apply left tools/a.jar = %q, want new-a", got)
		}
		return
	}
	// Apply failed: exactly what upgrade.go does — roll back,
	// then delete the backup dir. The manifest must come back
	// with the tools, or it claims new hashes for old files and
	// every later VerifyJar fails.
	restoreToolBackup(libRoot, backupDir, applied)
	os.RemoveAll(backupDir)
	if got, _ := os.ReadFile(filepath.Join(libRoot, "tools", "a.jar")); string(got) != "old-a" {
		t.Errorf("after rollback tools/a.jar = %q, want old-a", got)
	}
	if got, _ := os.ReadFile(filepath.Join(libRoot, installedToolsManifestFile)); string(got) != oldManifest {
		t.Errorf("after rollback manifest = %q, want the old manifest %q (new manifest + old tools breaks every VerifyJar)", got, oldManifest)
	}
}
