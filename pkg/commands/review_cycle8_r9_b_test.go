package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// Cycle-8 round-9 batch B: B8R9-01, B8R9-02.
//
// Both gaps live inside the B8R8-01 fix's own decision in `add`
// (stat-existence of the literal assets/icon.png): a directory at
// that path kept iconName and shipped a dangling aiwebres/icon.png
// reference the build and `check` both pass (B8R9-01), and a
// project icon under a different name (myicon.png) was stripped
// instead of carried over from the sibling components (B8R9-02).

// setupR9BProject creates a project of the given language in a
// fresh temp dir. With homeIcon it first plants a real icon.png in
// the isolated AIXFY_HOME, so `create` ships the project with an
// icon; without it the project is icon-less. It returns the
// project directory.
func setupR9BProject(t *testing.T, lang, name, pkg string, homeIcon bool) string {
	t.Helper()
	home := t.TempDir()
	if homeIcon {
		if err := os.WriteFile(filepath.Join(home, "icon.png"), []byte("fake png"), 0644); err != nil {
			t.Fatal(err)
		}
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
	if code := cc.Run(name, pkg, "Tester", lang, 4, false, false); code != 0 {
		t.Fatalf("create returned %d, want 0", code)
	}
	return filepath.Join(dir, name)
}

// readAddedR9B runs `aixfy add` for name in proj and returns the
// added source. projName is the created project's name — the
// package dir under src/com/example/ is its lower-cased form.
func readAddedR9B(t *testing.T, proj, projName, lang, name string) string {
	t.Helper()
	pfs, err := services.NewFileService(proj, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService (project): %v", err)
	}
	add := NewAddCommand(pfs, services.NewLogger())
	if code := add.Run(name); code != 0 {
		t.Fatalf("add %s returned %d, want 0", name, code)
	}
	ext := map[string]string{"java": "java", "kotlin": "kt", "xtend": "xtend"}[lang]
	src, err := os.ReadFile(filepath.Join(proj, "src", "com", "example", strings.ToLower(projName), name+"."+ext))
	if err != nil {
		t.Fatalf("read added source: %v", err)
	}
	return string(src)
}

// B8R9-01: a directory at assets/icon.png is not an icon — `add`
// must strip iconName, as it already does when the path is absent.
func TestCycle8R9B_AddOmitsIconNameWhenIconPathIsDirectory(t *testing.T) {
	for _, lang := range []string{"java", "kotlin", "xtend"} {
		t.Run(lang, func(t *testing.T) {
			proj := setupR9BProject(t, lang, "DirIcon", "com.example", false)
			// Create ships the embedded default icon since
			// 2026-12-21; remove it before planting the directory.
			if err := os.Remove(filepath.Join(proj, "assets", "icon.png")); err != nil {
				t.Fatalf("remove embedded icon: %v", err)
			}
			if err := os.Mkdir(filepath.Join(proj, "assets", "icon.png"), 0755); err != nil {
				t.Fatal(err)
			}
			src := readAddedR9B(t, proj, "DirIcon", lang, "Helper")
			if strings.Contains(src, "iconName") {
				t.Errorf("added source still declares iconName with a directory at assets/icon.png:\n%s", src)
			}
		})
	}
}

// B8R9-02: a project whose icon is assets/myicon.png (declared by
// its existing component) hands that name to the added component.
func TestCycle8R9B_AddCopiesSiblingIconName(t *testing.T) {
	for _, lang := range []string{"java", "kotlin", "xtend"} {
		t.Run(lang, func(t *testing.T) {
			proj := setupR9BProject(t, lang, "MyIcon", "com.example", true)
			ext := map[string]string{"java": "java", "kotlin": "kt", "xtend": "xtend"}[lang]
			sibling := filepath.Join(proj, "src", "com", "example", "myicon", "MyIcon."+ext)
			if err := os.Rename(filepath.Join(proj, "assets", "icon.png"), filepath.Join(proj, "assets", "myicon.png")); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(sibling)
			if err != nil {
				t.Fatal(err)
			}
			data = []byte(strings.Replace(string(data), `iconName = "icon.png"`, `iconName = "myicon.png"`, 1))
			if err := os.WriteFile(sibling, data, 0644); err != nil {
				t.Fatal(err)
			}
			src := readAddedR9B(t, proj, "MyIcon", lang, "Helper")
			if !strings.Contains(src, `iconName = "myicon.png"`) {
				t.Errorf("added source did not carry the project's myicon.png:\n%s", src)
			}
		})
	}
}

// B8R9-01 + B8R9-02 combined: a directory at assets/icon.png must
// not shadow the sibling's real icon — the added component still
// gets myicon.png.
func TestCycle8R9B_AddPrefersSiblingIconOverIconDirectory(t *testing.T) {
	proj := setupR9BProject(t, "java", "MyIcon", "com.example", true)
	sibling := filepath.Join(proj, "src", "com", "example", "myicon", "MyIcon.java")
	if err := os.Rename(filepath.Join(proj, "assets", "icon.png"), filepath.Join(proj, "assets", "myicon.png")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(sibling)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), `iconName = "icon.png"`, `iconName = "myicon.png"`, 1))
	if err := os.WriteFile(sibling, data, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(proj, "assets", "icon.png"), 0755); err != nil {
		t.Fatal(err)
	}
	src := readAddedR9B(t, proj, "MyIcon", "java", "Helper")
	if !strings.Contains(src, `iconName = "myicon.png"`) {
		t.Errorf("added source did not carry myicon.png with a directory at assets/icon.png:\n%s", src)
	}
	if strings.Contains(src, `iconName = "icon.png"`) {
		t.Errorf("added source kept the dangling icon.png:\n%s", src)
	}
}
