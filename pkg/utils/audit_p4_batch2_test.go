package utils

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Phase 4 audit batch 2 (2026-11-23, CLI P1-02): `migrate template`
// / `migrate ai2` honour --in-place — the migration runs inside the
// source dir, like rush/fast, with the legacy entries moved into a
// <Form>-LegacySource backup first. The .aix lives inside the
// template dir here, so the backup moves it too and the migration
// reads it from the backup.

// P1-02, legacy template: in-place migrates inside tmpl.
func TestBatch2MigrateTemplateInPlace(t *testing.T) {
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	writeAuditTemplateSources(t, filepath.Join(tmpl, "src"))
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(`<project name="TestExt"/>`), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(tmpl, "TestExt.aix")
	writeAuditAix(t, aixPath, nil)

	cwd := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}
	dest, err := MigrateTemplateLegacy(filepath.Join(tmpl, "build.xml"), aixPath, true, 0, cwd, nil, nil)
	if err != nil {
		t.Fatalf("in-place migration failed: %v", err)
	}
	if dest != tmpl {
		t.Fatalf("in-place migration returned dest %q, want the template dir %q", dest, tmpl)
	}
	// The migrated project lives in the template dir now.
	if _, err := os.Stat(filepath.Join(tmpl, "aixfy.yml")); err != nil {
		t.Fatalf("migrated aixfy.yml missing in template dir: %v", err)
	}
	ext, err := os.ReadFile(filepath.Join(tmpl, "src", "com", "example", "TestExt.java"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ext), "TestExt") {
		t.Fatalf("migrated component source missing in template dir src/")
	}
	// The originals are in the backup, not deleted: src, build.xml
	// and the .aix that lived inside the template dir.
	backup := filepath.Join(tmpl, "Template-LegacySource")
	for _, want := range []string{
		filepath.Join("src", "com", "example", "TestExt.java"),
		"build.xml",
		"TestExt.aix",
	} {
		if _, err := os.Stat(filepath.Join(backup, want)); err != nil {
			t.Fatalf("backup is missing %s: %v", want, err)
		}
	}
	// Out-of-place must NOT have created a sibling project dir.
	if _, err := os.Stat(filepath.Join(cwd, "TestExt")); !os.IsNotExist(err) {
		t.Fatalf("in-place migration created an out-of-place project dir under cwd")
	}
}

// P1-02, AI2: same shape, components/ layout, AI2-LegacySource.
func TestBatch2MigrateAI2InPlace(t *testing.T) {
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	writeAuditTemplateSources(t, filepath.Join(tmpl, "components", "src"))
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(`<project name="TestExt"/>`), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(tmpl, "TestExt.aix")
	writeAuditAix(t, aixPath, nil)

	cwd := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}
	dest, err := MigrateTemplateAI2(filepath.Join(tmpl, "build.xml"), aixPath, true, 0, cwd, nil, nil)
	if err != nil {
		t.Fatalf("in-place AI2 migration failed: %v", err)
	}
	if dest != tmpl {
		t.Fatalf("in-place AI2 migration returned dest %q, want the template dir %q", dest, tmpl)
	}
	if _, err := os.Stat(filepath.Join(tmpl, "aixfy.yml")); err != nil {
		t.Fatalf("migrated aixfy.yml missing in template dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmpl, "src", "com", "example", "TestExt.java")); err != nil {
		t.Fatalf("migrated component source missing in template dir src/: %v", err)
	}
	backup := filepath.Join(tmpl, "AI2-LegacySource")
	for _, want := range []string{
		filepath.Join("components", "src", "com", "example", "TestExt.java"),
		"build.xml",
		"TestExt.aix",
	} {
		if _, err := os.Stat(filepath.Join(backup, want)); err != nil {
			t.Fatalf("backup is missing %s: %v", want, err)
		}
	}
	if _, err := os.Stat(filepath.Join(cwd, "TestExt")); !os.IsNotExist(err) {
		t.Fatalf("in-place AI2 migration created an out-of-place project dir under cwd")
	}
}

// A pre-existing non-empty backup dir fails loudly before anything
// moves — the migration must never merge with a stale backup.
func TestBatch2MigrateTemplateInPlaceStaleBackupRejected(t *testing.T) {
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	writeAuditTemplateSources(t, filepath.Join(tmpl, "src"))
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(`<project name="TestExt"/>`), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(tmpDir, "TestExt.aix")
	writeAuditAix(t, aixPath, nil)
	stale := filepath.Join(tmpl, "Template-LegacySource")
	if err := os.MkdirAll(stale, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "keep.txt"), []byte("stale"), 0644); err != nil {
		t.Fatal(err)
	}

	cwd := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateTemplateLegacy(filepath.Join(tmpl, "build.xml"), aixPath, true, 0, cwd, nil, nil); err == nil {
		t.Fatalf("in-place migration with a stale non-empty backup succeeded, want a loud failure")
	}
	// Nothing moved: the original src and build.xml are still there.
	if _, err := os.Stat(filepath.Join(tmpl, "src", "com", "example", "TestExt.java")); err != nil {
		t.Fatalf("failed migration moved the original src: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmpl, "build.xml")); err != nil {
		t.Fatalf("failed migration moved the original build.xml: %v", err)
	}
}
