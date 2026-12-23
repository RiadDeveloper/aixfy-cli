package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// Cycle-8 round-8 batch B: B8R8-01.
//
// `aixfy add` rendered the create templates verbatim, so the added
// component always declared iconName = "icon.png" even when the
// project has no assets/icon.png — breaking the next build of a
// project `create` itself shipped icon-less (B8R5-02). `add` now
// applies the same strip as `create` when the project's
// assets/icon.png does not exist.
func TestCycle8R8B_AddOmitsIconNameWhenProjectHasNoIcon(t *testing.T) {
	for _, lang := range []string{"java", "kotlin", "xtend"} {
		t.Run(lang, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("AIXFY_HOME", home)
			dir := t.TempDir()
			fs, err := services.NewFileService(dir, services.NewLogger())
			if err != nil {
				t.Fatalf("NewFileService: %v", err)
			}
			lib, err := services.NewLibService(fs, services.NewLogger())
			if err != nil {
				t.Fatalf("NewLibService: %v", err)
			}
			cc := NewCreateCommand(fs, services.NewLogger(), lib)
			if code := cc.Run("NoIcon", "com.example", "Tester", lang, 4, false, false); code != 0 {
				t.Fatalf("create returned %d, want 0", code)
			}
			proj := filepath.Join(dir, "NoIcon")
			// Create ships the embedded default icon since
			// 2026-12-21; remove it to reach the icon-less
			// project this test is about.
			if err := os.Remove(filepath.Join(proj, "assets", "icon.png")); err != nil {
				t.Fatalf("remove embedded icon: %v", err)
			}
			pfs, err := services.NewFileService(proj, services.NewLogger())
			if err != nil {
				t.Fatalf("NewFileService (project): %v", err)
			}
			add := NewAddCommand(pfs, services.NewLogger())
			if code := add.Run("Helper"); code != 0 {
				t.Fatalf("add Helper returned %d, want 0", code)
			}
			ext := map[string]string{"java": "java", "kotlin": "kt", "xtend": "xtend"}[lang]
			src, err := os.ReadFile(filepath.Join(proj, "src", "com", "example", "noicon", "Helper."+ext))
			if err != nil {
				t.Fatalf("read added source: %v", err)
			}
			if strings.Contains(string(src), "iconName") {
				t.Errorf("added source still declares iconName with no assets/icon.png:\n%s", src)
			}
		})
	}
}

// Positive control: with a real assets/icon.png in the project,
// `add` keeps iconName, mirroring the B8R5-02 create control.
func TestCycle8R8B_AddKeepsIconNameWhenProjectHasIcon(t *testing.T) {
	for _, lang := range []string{"java", "kotlin", "xtend"} {
		t.Run(lang, func(t *testing.T) {
			home := t.TempDir()
			if err := os.WriteFile(filepath.Join(home, "icon.png"), []byte("fake png"), 0644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AIXFY_HOME", home)
			dir := t.TempDir()
			fs, err := services.NewFileService(dir, services.NewLogger())
			if err != nil {
				t.Fatalf("NewFileService: %v", err)
			}
			lib, err := services.NewLibService(fs, services.NewLogger())
			if err != nil {
				t.Fatalf("NewLibService: %v", err)
			}
			cc := NewCreateCommand(fs, services.NewLogger(), lib)
			if code := cc.Run("WithIcon", "com.example", "Tester", lang, 4, false, false); code != 0 {
				t.Fatalf("create returned %d, want 0", code)
			}
			proj := filepath.Join(dir, "WithIcon")
			if _, err := os.Stat(filepath.Join(proj, "assets", "icon.png")); err != nil {
				t.Fatalf("assets/icon.png was not copied: %v", err)
			}
			pfs, err := services.NewFileService(proj, services.NewLogger())
			if err != nil {
				t.Fatalf("NewFileService (project): %v", err)
			}
			add := NewAddCommand(pfs, services.NewLogger())
			if code := add.Run("Helper"); code != 0 {
				t.Fatalf("add Helper returned %d, want 0", code)
			}
			ext := map[string]string{"java": "java", "kotlin": "kt", "xtend": "xtend"}[lang]
			src, err := os.ReadFile(filepath.Join(proj, "src", "com", "example", "withicon", "Helper."+ext))
			if err != nil {
				t.Fatalf("read added source: %v", err)
			}
			if !strings.Contains(string(src), `iconName = "icon.png"`) {
				t.Errorf("added source lost its iconName with assets/icon.png present:\n%s", src)
			}
		})
	}
}
