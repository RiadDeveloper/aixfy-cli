package utils

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Audit 2026-11-21, migrate-template batch, D9.
// The test FAILS on the unfixed code (the bug, reproduced) and PASSES
// after the fix.

const auditTestExtJava = `package com.example;

import com.google.appinventor.components.annotations.DesignerComponent;
import com.google.appinventor.components.annotations.SimpleFunction;
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;
import com.google.appinventor.components.runtime.ComponentContainer;

@DesignerComponent(version = 1, description = "Test")
public class TestExt extends AndroidNonvisibleComponent {
  public TestExt(ComponentContainer container) {
    super(container.$form());
  }

  @SimpleFunction
  public void Ping() {
  }
}
`

// auditHelperJava is a subpackage helper carrying legacy annotations.
// @UsesPermissions / @UsesLibraries are NOT in annotations.jar, so if
// they survive migration the migrated project fails to compile.
const auditHelperJava = `package com.example.util;

import com.google.appinventor.components.annotations.UsesLibraries;
import com.google.appinventor.components.annotations.UsesPermissions;

@UsesPermissions(permissionNames = "android.permission.INTERNET")
@UsesLibraries(libraries = "helper-lib.jar")
public class Helper {
  public static String greet() {
    return "hi";
  }
}
`

// writeAuditAix writes a minimal .aix for component com.example.TestExt
// plus the given extra entries (name, contents) in order.
func writeAuditAix(t *testing.T, aixPath string, extra [][2]string) {
	t.Helper()
	f, err := os.Create(aixPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	defer w.Close()
	mk := func(name, data string) {
		cw, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cw.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	mk("TestExt/components.json", `[{"name":"TestExt","version":1,"versionName":"1.0"}]`)
	mk("TestExt/files/component_build_infos.json", `[{"type":"com.example.TestExt"}]`)
	for _, e := range extra {
		mk(e[0], e[1])
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

// writeAuditTemplateSources writes the component + subpackage helper
// under srcRoot (which is the template's src dir).
func writeAuditTemplateSources(t *testing.T, srcRoot string) {
	t.Helper()
	compDir := filepath.Join(srcRoot, "com", "example")
	helperDir := filepath.Join(compDir, "util")
	if err := os.MkdirAll(helperDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(compDir, "TestExt.java"), []byte(auditTestExtJava), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helperDir, "Helper.java"), []byte(auditHelperJava), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestAuditD9LegacySubpackageAnnotationsStripped(t *testing.T) {
	// D9: subpackage sources keep legacy annotations after a
	// legacy-template migration (only direct files of srcPkgDir
	// were scanned).
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	writeAuditTemplateSources(t, filepath.Join(tmpl, "src"))
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(`<project name="TestExt"/>`), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(tmpDir, "TestExt.aix")
	writeAuditAix(t, aixPath, nil)

	cwd := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}
	dest, err := MigrateTemplateLegacy(filepath.Join(tmpl, "build.xml"), aixPath, false, 0, cwd, nil, nil)
	if err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	helper, err := os.ReadFile(filepath.Join(dest, "src", "com", "example", "util", "Helper.java"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(helper), "@UsesPermissions") || strings.Contains(string(helper), "@UsesLibraries") {
		t.Fatalf("legacy annotations survived migration in subpackage helper:\n%s", helper)
	}
	if strings.Contains(string(helper), "UsesPermissions") || strings.Contains(string(helper), "UsesLibraries") {
		t.Fatalf("legacy annotation imports survived migration in subpackage helper:\n%s", helper)
	}
}

func TestAuditD9AI2SubpackageAnnotationsStripped(t *testing.T) {
	// D9, AI2 path: same subpackage-helper problem.
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	writeAuditTemplateSources(t, filepath.Join(tmpl, "components", "src"))
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(`<project name="TestExt"/>`), 0644); err != nil {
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
	helper, err := os.ReadFile(filepath.Join(dest, "src", "com", "example", "util", "Helper.java"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(helper), "@UsesPermissions") || strings.Contains(string(helper), "@UsesLibraries") {
		t.Fatalf("legacy annotations survived migration in subpackage helper:\n%s", helper)
	}
}

// TestDistinctPackagePaths pins the D-P1-5 fix: template migration
// used to process only buildInfos[0]'s package, so a multi-package
// .aix left the other packages' sources unprocessed.
func TestDistinctPackagePaths(t *testing.T) {
	infos := []ComponentBuildInfo{
		{Type: "com.example.a.Foo"},
		{Type: "com.example.a.Bar"},
		{Type: "com.other.b.Baz"},
		{Type: "com.example.a.Qux"},
	}
	got := distinctPackagePaths(infos)
	want := []string{
		filepath.Join("com", "example", "a"),
		filepath.Join("com", "other", "b"),
	}
	if len(got) != len(want) {
		t.Fatalf("distinctPackagePaths = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("distinctPackagePaths = %v, want %v", got, want)
		}
	}
	if len(distinctPackagePaths(nil)) != 0 {
		t.Fatalf("empty infos must yield no paths")
	}
}
