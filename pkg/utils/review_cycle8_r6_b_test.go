package utils

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Cycle-8 round-6 batch B: B8R6-03.

// B8R6-03: `migrate template` / `migrate ai2` / `migrate fast`
// reported success but the migrated project failed its first build
// — the source still declared iconName = "icon.png" while no icon
// file existed. The Rush rule (M8R4-02) now applies to all three
// paths: iconName is omitted when the named icon is not among the
// migrated assets, and an empty iconName is never invented.

// writeCycle8R6BAix writes a minimal .aix for component
// com.example.TestExt with the given components.json, plus the
// given extra entries (name, contents) in order.
func writeCycle8R6BAix(t *testing.T, aixPath, componentsJSON string, extra [][2]string) {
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
	mk("TestExt/components.json", componentsJSON)
	mk("TestExt/files/component_build_infos.json", `[{"type":"com.example.TestExt"}]`)
	for _, e := range extra {
		mk(e[0], e[1])
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func cycle8R6BTemplateFixture(t *testing.T, componentsJSON string, extra [][2]string) (tmpl, aixPath, cwd string) {
	t.Helper()
	tmpDir := t.TempDir()
	tmpl = filepath.Join(tmpDir, "tmpl")
	writeAuditTemplateSources(t, filepath.Join(tmpl, "src"))
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(`<project name="TestExt"/>`), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath = filepath.Join(tmpDir, "TestExt.aix")
	writeCycle8R6BAix(t, aixPath, componentsJSON, extra)
	cwd = filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}
	return tmpl, aixPath, cwd
}

func cycle8R6BAssertNoIconName(t *testing.T, srcPath string) {
	t.Helper()
	data, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "iconName") {
		t.Errorf("migrated source still names an icon that never migrated:\n%s", data)
	}
	// The annotation stays valid: no trailing comma before ")".
	if strings.Contains(string(data), ",\n)") {
		t.Errorf("migrated annotation ends with a trailing comma:\n%s", data)
	}
	for _, want := range []string{"@DesignerComponent(", "version = 1", `description = "Test"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("migrated source lost %s:\n%s", want, data)
		}
	}
}

// Template path, .aix whose components.json declares
// iconName="icon.png" but ships no icon asset: the member goes.
func TestCycle8R6B_TemplateMissingIconDropsIconName(t *testing.T) {
	tmpl, aixPath, cwd := cycle8R6BTemplateFixture(t,
		`[{"name":"TestExt","version":1,"versionName":"1.0","helpString":"Test","iconName":"icon.png"}]`, nil)
	dest, err := MigrateTemplateLegacy(filepath.Join(tmpl, "build.xml"), aixPath, false, 0, cwd, nil, nil)
	if err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	cycle8R6BAssertNoIconName(t, filepath.Join(dest, "src", "com", "example", "TestExt.java"))
	if _, err := os.Stat(filepath.Join(dest, "assets", "icon.png")); !os.IsNotExist(err) {
		t.Errorf("assets/icon.png unexpectedly present (err=%v)", err)
	}
}

// Template path, .aix with no iconName key at all and no icon
// asset: nothing is invented.
func TestCycle8R6B_TemplateEmptyIconNameDropsIconName(t *testing.T) {
	tmpl, aixPath, cwd := cycle8R6BTemplateFixture(t,
		`[{"name":"TestExt","version":1,"versionName":"1.0","helpString":"Test"}]`, nil)
	dest, err := MigrateTemplateLegacy(filepath.Join(tmpl, "build.xml"), aixPath, false, 0, cwd, nil, nil)
	if err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	cycle8R6BAssertNoIconName(t, filepath.Join(dest, "src", "com", "example", "TestExt.java"))
}

// Template path, positive control: the .aix ships the icon asset,
// so iconName survives and the file lands in assets/.
func TestCycle8R6B_TemplatePresentIconKeepsIconName(t *testing.T) {
	tmpl, aixPath, cwd := cycle8R6BTemplateFixture(t,
		`[{"name":"TestExt","version":1,"versionName":"1.0","helpString":"Test","iconName":"icon.png"}]`,
		[][2]string{{"TestExt/assets/icon.png", "fake png"}})
	dest, err := MigrateTemplateLegacy(filepath.Join(tmpl, "build.xml"), aixPath, false, 0, cwd, nil, nil)
	if err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "src", "com", "example", "TestExt.java"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `iconName = "icon.png"`) {
		t.Errorf("migrated source lost the iconName for an icon that did migrate:\n%s", data)
	}
	if _, err := os.Stat(filepath.Join(dest, "assets", "icon.png")); err != nil {
		t.Errorf("icon was not extracted into the migrated assets/: %v", err)
	}
}

// AI2 path (shared processMigratedSources): same icon-less shape.
func TestCycle8R6B_AI2MissingIconDropsIconName(t *testing.T) {
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	writeAuditTemplateSources(t, filepath.Join(tmpl, "components", "src"))
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(`<project name="TestExt"/>`), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(tmpDir, "TestExt.aix")
	writeCycle8R6BAix(t, aixPath,
		`[{"name":"TestExt","version":1,"versionName":"1.0","helpString":"Test","iconName":"icon.png"}]`, nil)
	cwd := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}
	dest, err := MigrateTemplateAI2(filepath.Join(tmpl, "build.xml"), aixPath, false, 0, cwd, nil, nil)
	if err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	cycle8R6BAssertNoIconName(t, filepath.Join(dest, "src", "com", "example", "TestExt.java"))
}

const cycle8R6BFastSrc = `package com.example;

import com.google.appinventor.components.annotations.DesignerComponent;
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;
import com.google.appinventor.components.runtime.ComponentContainer;

@DesignerComponent(
        version = 1,
        versionName = "1.0.0",
        description = "Test",
        iconName = "icon.png"
)
public class MyFast extends AndroidNonvisibleComponent {
  public MyFast(ComponentContainer container) { super(container.$form()); }
}
`

func cycle8R6BFastFixture(t *testing.T, withIcon bool) (tmpDir, projectDir, fastYmlPath string) {
	t.Helper()
	tmpDir = t.TempDir()
	projectDir = filepath.Join(tmpDir, "MyFast")
	srcDir := filepath.Join(projectDir, "src", "com", "example")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "MyFast.java"), []byte(cycle8R6BFastSrc), 0644); err != nil {
		t.Fatal(err)
	}
	if withIcon {
		if err := os.MkdirAll(filepath.Join(projectDir, "assets"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projectDir, "assets", "icon.png"), []byte("fake png"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	fastYmlPath = filepath.Join(projectDir, "fast.yml")
	if err := os.WriteFile(fastYmlPath, []byte("author: Tester\nmin_sdk: 19\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return tmpDir, projectDir, fastYmlPath
}

// Fast path: the source declares iconName but the project has no
// icon file — the member is stripped from the copied source.
func TestCycle8R6B_FastMissingIconStripsIconName(t *testing.T) {
	tmpDir, projectDir, fastYmlPath := cycle8R6BFastFixture(t, false)
	if _, err := MigrateFast(fastYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateFast: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(projectDir, "src", "com", "example", "MyFast.java"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "iconName") {
		t.Errorf("migrated Fast source still names an icon that never migrated:\n%s", data)
	}
	if strings.Contains(string(data), ",\n)") {
		t.Errorf("stripped annotation ends with a trailing comma:\n%s", data)
	}
	for _, want := range []string{"version = 1", `description = "Test"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("migrated source lost member %s:\n%s", want, data)
		}
	}
}

// Fast path, positive control: the icon file exists, so the member
// stays.
func TestCycle8R6B_FastPresentIconKeepsIconName(t *testing.T) {
	tmpDir, projectDir, fastYmlPath := cycle8R6BFastFixture(t, true)
	if _, err := MigrateFast(fastYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateFast: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(projectDir, "src", "com", "example", "MyFast.java"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `iconName = "icon.png"`) {
		t.Errorf("migrated Fast source lost the iconName for an icon that did migrate:\n%s", data)
	}
}
