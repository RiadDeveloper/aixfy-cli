//go:build !windows

package utils

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// D-P2-25/D-P2-36: a failure DURING the backup phase — not after
// it — used to leave the project half-moved with no rollback at
// all: the backup loop copied src, removed the original, then died
// copying assets, and the rollback defer was only armed after the
// whole backup succeeded. The FIFO makes the assets copy fail
// deterministically (CopyDir refuses non-regular files), after src
// was already backed up. The backup must be atomic now: a copy
// failure leaves every original in place and removes the partial
// backup dir, so there is nothing to roll back.
func TestMigrateRushBackupFailureLeavesProjectUntouched(t *testing.T) {
	dir := buildRollbackRushProject(t, "  - com.example:foo:1.0.0")
	if err := syscall.Mkfifo(filepath.Join(dir, "assets", "pipe"), 0600); err != nil {
		t.Fatal(err)
	}

	_, err := MigrateRush(filepath.Join(dir, "rush.yml"), true, 0, dir, nil, nil)
	if err == nil {
		t.Fatalf("backup failure must fail the migration")
	}
	if !strings.Contains(err.Error(), "nothing was moved") {
		t.Errorf("error must report nothing was moved, got: %v", err)
	}
	// Every original still in place, byte-identical.
	if _, err := os.Stat(filepath.Join(dir, "src", "com", "example", "test", "TestExt.java")); err != nil {
		t.Errorf("failed backup moved the original src: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "assets", "icon.png")); err != nil {
		t.Errorf("failed backup moved the original assets: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "rush.yml")); err != nil {
		t.Errorf("failed backup moved the original rush.yml: %v", err)
	}
	// No partial backup left behind.
	if _, err := os.Stat(filepath.Join(dir, "Rush-LegacySource")); !os.IsNotExist(err) {
		t.Errorf("failed backup left a partial Rush-LegacySource behind")
	}
}

// Same backup-phase failure for a Fast project.
func TestMigrateFastBackupFailureLeavesProjectUntouched(t *testing.T) {
	tmpDir := t.TempDir()
	dir := filepath.Join(tmpDir, "MyFastExtension")
	writeRollbackFixtureFile(t, filepath.Join(dir, "fast.yml"), `author: Tester
min_sdk: 19
dependencies:
  - com.example:foo:1.0.0
`)
	writeRollbackFixtureFile(t, filepath.Join(dir, "src", "MyFastExtension.java"), "package com.example.test;\n\npublic class MyFastExtension {}\n")
	writeRollbackFixtureFile(t, filepath.Join(dir, "assets", "icon.png"), "fake-png-bytes")
	writeRollbackFixtureFile(t, filepath.Join(dir, "deps", "foo.jar"), "fake-jar-bytes")
	if err := syscall.Mkfifo(filepath.Join(dir, "assets", "pipe"), 0600); err != nil {
		t.Fatal(err)
	}

	_, err := MigrateFast(filepath.Join(dir, "fast.yml"), true, 0, tmpDir, nil, nil)
	if err == nil {
		t.Fatalf("backup failure must fail the migration")
	}
	if !strings.Contains(err.Error(), "nothing was moved") {
		t.Errorf("error must report nothing was moved, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "src", "MyFastExtension.java")); err != nil {
		t.Errorf("failed backup moved the original src: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "fast.yml")); err != nil {
		t.Errorf("failed backup moved the original fast.yml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Fast-LegacySource")); !os.IsNotExist(err) {
		t.Errorf("failed backup left a partial Fast-LegacySource behind")
	}
}

// Same backup-phase failure for a legacy template project: the FIFO
// sits in lib/, the second backed-up entry after src/.
func TestMigrateTemplateBackupFailureLeavesProjectUntouched(t *testing.T) {
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	writeAuditTemplateSources(t, filepath.Join(tmpl, "src"))
	if err := os.MkdirAll(filepath.Join(tmpl, "lib"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(tmpl, "lib", "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(`<project name="TestExt"/>`), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(tmpDir, "TestExt.aix")
	writeAuditAix(t, aixPath, nil)
	cwd := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}

	if _, err := MigrateTemplateLegacy(filepath.Join(tmpl, "build.xml"), aixPath, true, 0, cwd, nil, nil); err == nil {
		t.Fatalf("backup failure must fail the migration")
	} else if !strings.Contains(err.Error(), "nothing was moved") {
		t.Errorf("error must report nothing was moved, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmpl, "src", "com", "example", "TestExt.java")); err != nil {
		t.Errorf("failed backup moved the original src: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmpl, "build.xml")); err != nil {
		t.Errorf("failed backup moved the original build.xml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmpl, "Template-LegacySource")); !os.IsNotExist(err) {
		t.Errorf("failed backup left a partial Template-LegacySource behind")
	}
}
