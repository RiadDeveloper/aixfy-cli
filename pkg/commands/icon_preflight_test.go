package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

func iconPreflightFixture(t *testing.T, src string, withDefault bool) (*BuildCommand, string) {
	t.Helper()
	proj := t.TempDir()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proj, "src", "com", "example"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "src", "com", "example", "Demo.java"), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	if withDefault {
		if err := os.WriteFile(filepath.Join(home, "icon.png"), []byte("DEFAULTPNG"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	fs := &services.FileService{Cwd: proj, AIXFYHomeDir: home}
	return &BuildCommand{fs: fs, lgr: services.NewLogger()}, proj
}

// Phone log 2026-12-21: missing assets/icon.png must be fixed up
// front with the default icon (warned), not fail in Compile
// after the library download.
func TestEnsureDeclaredIconsSubstitutesDefault(t *testing.T) {
	bc, proj := iconPreflightFixture(t,
		"@DesignerComponent(iconName = \"icon.png\")\npublic class Demo {}", true)
	var warns []string
	if err := bc.ensureDeclaredIcons(func(m string) { warns = append(warns, m) }); err != nil {
		t.Fatalf("ensureDeclaredIcons: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(proj, "assets", "icon.png"))
	if err != nil || string(data) != "DEFAULTPNG" {
		t.Fatalf("default icon not placed: %q %v", data, err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "default icon") {
		t.Fatalf("want one default-icon warning, got %v", warns)
	}
}

func TestEnsureDeclaredIconsExistingUntouched(t *testing.T) {
	bc, proj := iconPreflightFixture(t,
		"@DesignerComponent(iconName = \"icon.png\")\npublic class Demo {}", true)
	if err := os.MkdirAll(filepath.Join(proj, "assets"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "assets", "icon.png"), []byte("MINE"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := bc.ensureDeclaredIcons(func(m string) { t.Fatalf("unexpected warning: %s", m) }); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(proj, "assets", "icon.png"))
	if string(data) != "MINE" {
		t.Fatalf("existing icon overwritten: %q", data)
	}
}

func TestEnsureDeclaredIconsEmbeddedDefaultWithoutHomeIcon(t *testing.T) {
	// Fresh installs never shipped icon.png at the install root;
	// the embedded default must still substitute.
	bc, proj := iconPreflightFixture(t,
		"@DesignerComponent(iconName = \"icon.png\")\npublic class Demo {}", false)
	if err := bc.ensureDeclaredIcons(nil); err != nil {
		t.Fatalf("embedded default must substitute: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(proj, "assets", "icon.png"))
	if err != nil || len(data) == 0 {
		t.Fatalf("embedded icon not placed: %v", err)
	}
}

func TestEnsureDeclaredIconsNonPngFailsFast(t *testing.T) {
	bc, _ := iconPreflightFixture(t,
		"@DesignerComponent(iconName = \"logo.jpg\")\npublic class Demo {}", true)
	err := bc.ensureDeclaredIcons(nil)
	if err == nil || !strings.Contains(err.Error(), "assets/logo.jpg") {
		t.Fatalf("want fail-fast naming assets/logo.jpg, got %v", err)
	}
}

func TestEnsureDeclaredIconsUrlAndNoIcon(t *testing.T) {
	bc, _ := iconPreflightFixture(t,
		"@DesignerComponent(iconName = \"https://example.com/i.png\")\npublic class Demo {}", false)
	if err := bc.ensureDeclaredIcons(nil); err != nil {
		t.Fatalf("URL icon must pass: %v", err)
	}
	bc2, _ := iconPreflightFixture(t, "public class Demo {}", false)
	if err := bc2.ensureDeclaredIcons(nil); err != nil {
		t.Fatalf("no icon must pass: %v", err)
	}
}
