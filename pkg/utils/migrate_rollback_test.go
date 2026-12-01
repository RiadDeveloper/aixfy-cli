package utils

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// snapshotDirTree records every entry under root: relative path,
// kind, permission bits, and (for regular files) a SHA-256 of the
// contents. Two snapshots are equal only when the trees are
// byte-identical — the check a migrate rollback must satisfy.
func snapshotDirTree(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			snap[rel] = fmt.Sprintf("dir %o", info.Mode().Perm())
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			snap[rel] = "symlink -> " + target
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			snap[rel] = fmt.Sprintf("file %o %x", info.Mode().Perm(), sha256.Sum256(data))
		default:
			snap[rel] = fmt.Sprintf("other %s", info.Mode())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snap
}

func assertDirTreeIdentical(t *testing.T, before, after map[string]string) {
	t.Helper()
	for path, want := range before {
		got, ok := after[path]
		if !ok {
			t.Errorf("missing after rollback: %s (was %s)", path, want)
			continue
		}
		if got != want {
			t.Errorf("changed after rollback: %s\n  before: %s\n  after:  %s", path, want, got)
		}
	}
	for path, got := range after {
		if _, ok := before[path]; !ok {
			t.Errorf("extra entry after rollback: %s (%s)", path, got)
		}
	}
}

func writeRollbackFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

const rollbackRushManifest = `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.test">
    <application android:name=".TestApp" />
</manifest>
`

const rollbackRushMainJava = `package com.example.test;

public class TestExt {
    public void foo() {}
}
`

func buildRollbackRushProject(t *testing.T, depsYaml string) string {
	t.Helper()
	dir := t.TempDir()
	writeRollbackFixtureFile(t, filepath.Join(dir, "rush.yml"), fmt.Sprintf(`name: TestExt
description: A test extension
min_sdk: 21
version:
  number: 1
  name: 1.0.0
authors:
  - Tester
deps:
%s
`, depsYaml))
	writeRollbackFixtureFile(t, filepath.Join(dir, "src", "AndroidManifest.xml"), rollbackRushManifest)
	writeRollbackFixtureFile(t, filepath.Join(dir, "src", "com", "example", "test", "TestExt.java"), rollbackRushMainJava)
	writeRollbackFixtureFile(t, filepath.Join(dir, "assets", "icon.png"), "fake-png-bytes")
	writeRollbackFixtureFile(t, filepath.Join(dir, "deps", "foo.jar"), "fake-jar-bytes")
	writeRollbackFixtureFile(t, filepath.Join(dir, "out", "notes.txt"), "out-notes")
	writeRollbackFixtureFile(t, filepath.Join(dir, "README.md"), "# Original README\n\nKept as-is.\n")
	return dir
}

// A malformed dep fails at step 6, after the backup phase moved the
// originals and step 5 rewrote the main source: without rollback the
// project is left half-moved. The rollback must restore it
// byte-identical, backup dir included (gone).
func TestMigrateRushRollbackOnLateFailure(t *testing.T) {
	dir := buildRollbackRushProject(t, "  - not-a-coordinate")
	before := snapshotDirTree(t, dir)

	_, err := MigrateRush(filepath.Join(dir, "rush.yml"), true, 0, dir, nil, nil)
	if err == nil {
		t.Fatalf("malformed dep must fail the migration")
	}
	if !strings.Contains(err.Error(), "not-a-coordinate") {
		t.Errorf("error must name the malformed dep, got: %v", err)
	}
	if !strings.Contains(err.Error(), "restored") {
		t.Errorf("error must report the project was restored, got: %v", err)
	}
	assertDirTreeIdentical(t, before, snapshotDirTree(t, dir))
}

// Same late failure for a Fast project (malformed dep at the dep
// mapping step, after the backup phase).
func TestMigrateFastRollbackOnLateFailure(t *testing.T) {
	tmpDir := t.TempDir()
	dir := filepath.Join(tmpDir, "MyFastExtension")
	writeRollbackFixtureFile(t, filepath.Join(dir, "fast.yml"), `author: Tester
min_sdk: 19
dependencies:
  - not-a-coordinate
`)
	writeRollbackFixtureFile(t, filepath.Join(dir, "src", "MyFastExtension.java"), "package com.example.test;\n\npublic class MyFastExtension {}\n")
	writeRollbackFixtureFile(t, filepath.Join(dir, "assets", "icon.png"), "fake-png-bytes")
	writeRollbackFixtureFile(t, filepath.Join(dir, "deps", "foo.jar"), "fake-jar-bytes")
	before := snapshotDirTree(t, dir)

	_, err := MigrateFast(filepath.Join(dir, "fast.yml"), true, 0, tmpDir, nil, nil)
	if err == nil {
		t.Fatalf("malformed dep must fail the migration")
	}
	if !strings.Contains(err.Error(), "not-a-coordinate") {
		t.Errorf("error must name the malformed dep, got: %v", err)
	}
	if !strings.Contains(err.Error(), "restored") {
		t.Errorf("error must report the project was restored, got: %v", err)
	}
	assertDirTreeIdentical(t, before, snapshotDirTree(t, dir))
}

// A failure in step 7 (ScaffoldConfigs) must roll back too — and a
// pre-existing README.md the scaffold overwrote must come back from
// its .pre-aixfy.bak copy, not vanish with the scaffold files. The
// failure is forced by making .project a directory, which
// writeScaffoldFile cannot back up or overwrite.
func TestMigrateRushRollbackOnScaffoldFailure(t *testing.T) {
	dir := buildRollbackRushProject(t, "  - com.example:foo:1.0.0")
	if err := os.MkdirAll(filepath.Join(dir, ".project"), 0755); err != nil {
		t.Fatal(err)
	}
	before := snapshotDirTree(t, dir)

	_, err := MigrateRush(filepath.Join(dir, "rush.yml"), true, 0, dir, nil, nil)
	if err == nil {
		t.Fatalf("scaffold failure must fail the migration")
	}
	if !strings.Contains(err.Error(), "restored") {
		t.Errorf("error must report the project was restored, got: %v", err)
	}
	assertDirTreeIdentical(t, before, snapshotDirTree(t, dir))
}

// A stale non-empty backup dir from an earlier failed run must fail
// loudly instead of merging the new backup into it: the merge could
// mix two runs' files, and a later rollback could restore stale
// ones. (Template already had this guard; Rush/Fast did not.)
func TestMigrateRushStaleBackupRejected(t *testing.T) {
	dir := buildRollbackRushProject(t, "  - com.example:foo:1.0.0")
	stale := filepath.Join(dir, "Rush-LegacySource")
	if err := os.MkdirAll(stale, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "keep.txt"), []byte("stale"), 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := MigrateRush(filepath.Join(dir, "rush.yml"), true, 0, dir, nil, nil); err == nil {
		t.Fatalf("in-place migration with a stale non-empty backup succeeded, want a loud failure")
	} else if !strings.Contains(err.Error(), "Rush-LegacySource") {
		t.Errorf("error must name the stale backup dir, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "src", "com", "example", "test", "TestExt.java")); err != nil {
		t.Errorf("rejected migration moved the original src: %v", err)
	}
}
