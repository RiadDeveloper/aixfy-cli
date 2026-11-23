package utils

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Audit 2026-11-21, migrate-template batch, D11.
// The test FAILS on the unfixed code (the bug, reproduced) and PASSES
// after the fix.

func TestAuditD11AI2LibraryCopyFailureFails(t *testing.T) {
	// D11: a CopyFile failure in the AI2 path is ignored and the
	// library silently vanishes from depsList. Here lib/foo.jar is
	// a directory, so os.Stat passes but CopyFile fails reading it.
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	comp := strings.Replace(auditTestExtJava,
		"@DesignerComponent(version = 1, description = \"Test\")",
		"@DesignerComponent(version = 1, description = \"Test\")\n@UsesLibraries(libraries = \"foo.jar\")", 1)
	comp = strings.Replace(comp,
		"import com.google.appinventor.components.annotations.DesignerComponent;",
		"import com.google.appinventor.components.annotations.DesignerComponent;\nimport com.google.appinventor.components.annotations.UsesLibraries;", 1)
	srcRoot := filepath.Join(tmpl, "components", "src")
	compDir := filepath.Join(srcRoot, "com", "example")
	if err := os.MkdirAll(compDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(compDir, "TestExt.java"), []byte(comp), 0644); err != nil {
		t.Fatal(err)
	}
	buildXml := `<project name="TestExt" default="all">
  <target name="CopyComponentLibraries">
    <copy file="${lib.dir}/foo.jar" tofile="${component.dir}/foo.jar"/>
  </target>
</project>`
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(buildXml), 0644); err != nil {
		t.Fatal(err)
	}
	// foo.jar exists (so the Stat check passes) but is a directory,
	// so copying it fails.
	if err := os.MkdirAll(filepath.Join(tmpl, "lib", "foo.jar"), 0755); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(tmpDir, "TestExt.aix")
	writeAuditAix(t, aixPath, nil)

	cwd := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}
	_, err := MigrateTemplateAI2(filepath.Join(tmpl, "build.xml"), aixPath, false, 0, cwd, nil, nil)
	if err == nil {
		t.Fatal("expected migration to fail loudly on the library copy failure, but it reported success")
	}
	if !strings.Contains(err.Error(), "foo.jar") {
		t.Fatalf("error should name the failed library, got: %v", err)
	}
	// A failed migration must not leave a half-migrated project behind.
	if _, statErr := os.Stat(filepath.Join(cwd, "TestExt")); !os.IsNotExist(statErr) {
		t.Fatalf("half-migrated destination was left behind")
	}
}

func TestAuditD11AI2LowercaseTofileMappingWorks(t *testing.T) {
	// Adjacent fix found while reproducing D11: Ant's own spelling
	// of the copy destination is lowercase `tofile` (MIT's template
	// uses it), but the struct tag only parsed camelCase `toFile`,
	// so a lowercase mapping was silently skipped and the library
	// was reported unmapped. With a real readable lib the migration
	// must succeed and the lib must land in deps/ + aixfy.yml.
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	comp := strings.Replace(auditTestExtJava,
		"@DesignerComponent(version = 1, description = \"Test\")",
		"@DesignerComponent(version = 1, description = \"Test\")\n@UsesLibraries(libraries = \"foo.jar\")", 1)
	comp = strings.Replace(comp,
		"import com.google.appinventor.components.annotations.DesignerComponent;",
		"import com.google.appinventor.components.annotations.DesignerComponent;\nimport com.google.appinventor.components.annotations.UsesLibraries;", 1)
	srcRoot := filepath.Join(tmpl, "components", "src")
	compDir := filepath.Join(srcRoot, "com", "example")
	if err := os.MkdirAll(compDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(compDir, "TestExt.java"), []byte(comp), 0644); err != nil {
		t.Fatal(err)
	}
	buildXml := `<project name="TestExt" default="all">
  <target name="CopyComponentLibraries">
    <copy file="${lib.dir}/foo.jar" tofile="${component.dir}/foo.jar"/>
  </target>
</project>`
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(buildXml), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmpl, "lib"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpl, "lib", "foo.jar"), []byte("fake-jar-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(tmpDir, "TestExt.aix")
	writeAuditAix(t, aixPath, nil)

	cwd := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}
	dest, err := MigrateTemplateAI2(filepath.Join(tmpl, "build.xml"), aixPath, false, 0, cwd, nil, nil)
	if err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "deps", "foo.jar")); err != nil {
		t.Fatalf("foo.jar was not copied to deps/: %v", err)
	}
	yml, err := os.ReadFile(filepath.Join(dest, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(yml), "foo.jar") {
		t.Fatalf("aixfy.yml does not list foo.jar:\n%s", yml)
	}
}
