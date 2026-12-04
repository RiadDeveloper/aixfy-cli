package utils

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Cycle-8 round-4 batch B: M8R4-02.

// M8R4-02: `migrate rush` reported success with only a "will have
// no icon" warning, but the migrated project failed its first build
// — the source still declared iconName = "icon.png" and no icon
// file existed. The iconName member is dropped when no icon file
// migrates, on both paths: the injected annotation and an
// @DesignerComponent already in the source.

const cycle8R4BRushAnnotatedSrc = "package com.example.myrush;\n\n" +
	"import com.google.appinventor.components.annotations.DesignerComponent;\n" +
	"import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;\n" +
	"import com.google.appinventor.components.runtime.ComponentContainer;\n\n" +
	"@DesignerComponent(\n" +
	"        version = 1,\n" +
	"        versionName = \"1.0.0\",\n" +
	"        description = \"Test\",\n" +
	"        iconName = \"icon.png\"\n" +
	")\n" +
	"public class MyRushExt extends AndroidNonvisibleComponent {\n" +
	"  public MyRushExt(ComponentContainer container) { super(container); }\n" +
	"}\n"

// Injected path: no icon file anywhere, no annotation in the source
// — the injected @DesignerComponent must not name an icon.
func TestCycle8R4B_RushMissingIconDropsInjectedIconName(t *testing.T) {
	yml := rushYmlV1 + "assets:\n  icon: icon.png\n"
	tmpDir, projectDir, rushYmlPath := rushFixtureWithYml(t, yml)
	if _, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	content := rushMigratedMain(t, projectDir)
	if strings.Contains(content, "iconName") {
		t.Errorf("migrated source still names an icon that never migrated:\n%s", content)
	}
	if !strings.Contains(content, "@DesignerComponent(") || !strings.Contains(content, "version = 1") {
		t.Errorf("migrated source lost its injected annotation:\n%s", content)
	}
	// No dangling comma before the annotation's closing paren.
	if strings.Contains(content, ",\n)") {
		t.Errorf("injected annotation ends with a trailing comma:\n%s", content)
	}
}

// Existing-annotation path (the matrix repro): the source already
// carries @DesignerComponent with iconName = "icon.png" and no icon
// file exists — the member is stripped, the other members survive,
// and the annotation stays valid (no trailing comma).
func TestCycle8R4B_RushMissingIconStripsExistingIconName(t *testing.T) {
	yml := rushYmlV1 + "assets:\n  icon: icon.png\n"
	tmpDir, projectDir, rushYmlPath := rushFixtureWithSrc(t, yml, cycle8R4BRushAnnotatedSrc)
	if _, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	content := rushMigratedMain(t, projectDir)
	if strings.Contains(content, "iconName") {
		t.Errorf("migrated source still names an icon that never migrated:\n%s", content)
	}
	for _, want := range []string{
		"version = 1",
		`versionName = "1.0.0"`,
		`description = "Test"`,
	} {
		if !strings.Contains(content, want) {
			t.Errorf("migrated source lost member %s:\n%s", want, content)
		}
	}
	if strings.Contains(content, ",\n)") {
		t.Errorf("stripped annotation ends with a trailing comma:\n%s", content)
	}
	if !strings.Contains(content, "description = \"Test\"\n)") {
		t.Errorf("annotation does not close cleanly after the description member:\n%s", content)
	}
}

// The icon is present: an existing annotation keeps its iconName,
// and the icon file lands in assets/ as before.
func TestCycle8R4B_RushPresentIconKeepsExistingIconName(t *testing.T) {
	yml := rushYmlV1 + "assets:\n  icon: icon.png\n"
	tmpDir, projectDir, rushYmlPath := rushFixtureWithSrc(t, yml, cycle8R4BRushAnnotatedSrc)
	if err := os.WriteFile(filepath.Join(projectDir, "icon.png"), []byte("root-icon-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	content := rushMigratedMain(t, projectDir)
	if !strings.Contains(content, `iconName = "icon.png"`) {
		t.Errorf("migrated source lost the iconName for an icon that did migrate:\n%s", content)
	}
	if _, err := os.Stat(filepath.Join(projectDir, "assets", "icon.png")); err != nil {
		t.Errorf("icon was not copied into the migrated assets/: %v", err)
	}
}
