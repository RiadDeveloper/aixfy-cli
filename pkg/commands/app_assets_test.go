package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
)

func writeAppAssetTestFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

func TestValidateAppAssetsEmpty(t *testing.T) {
	entries, err := ValidateAppAssets(t.TempDir(), nil, nil)
	if err != nil {
		t.Fatalf("empty app_assets must not error: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("empty app_assets must return no entries, got %d", len(entries))
	}
}

func TestValidateAppAssetsValid(t *testing.T) {
	dir := t.TempDir()
	writeAppAssetTestFile(t, dir, "app_assets/logo.png", "PNGDATA")
	writeAppAssetTestFile(t, dir, "media/config.json", `{"k":1}`)
	entries, err := ValidateAppAssets(dir, []string{"app_assets/logo.png", "media/config.json"}, nil)
	if err != nil {
		t.Fatalf("ValidateAppAssets: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	// The staged name is the base name, in listed order.
	if entries[0].Name != "logo.png" || entries[1].Name != "config.json" {
		t.Fatalf("names = %q, want [logo.png config.json]", AppAssetNames(entries))
	}
	if got := AppAssetNames(entries); len(got) != 2 || got[0] != "logo.png" || got[1] != "config.json" {
		t.Fatalf("AppAssetNames = %q, want [logo.png config.json]", got)
	}
}

func TestValidateAppAssetsMissingFile(t *testing.T) {
	dir := t.TempDir()
	_, err := ValidateAppAssets(dir, []string{"app_assets/gone.png"}, nil)
	if err == nil {
		t.Fatal("missing file must fail the validation, got nil")
	}
	if !strings.Contains(err.Error(), "app_assets/gone.png") || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("error must name the file and say it does not exist: %v", err)
	}
}

func TestValidateAppAssetsDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "app_assets"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	_, err := ValidateAppAssets(dir, []string{"app_assets"}, nil)
	if err == nil {
		t.Fatal("a directory entry must fail the validation, got nil")
	} else if !strings.Contains(err.Error(), "is a directory") {
		t.Fatalf("error must say the entry is a directory: %v", err)
	}
}

func TestValidateAppAssetsAbsolutePath(t *testing.T) {
	dir := t.TempDir()
	writeAppAssetTestFile(t, dir, "app_assets/abs.png", "x")
	abs := filepath.Join(dir, "app_assets", "abs.png")
	if _, err := ValidateAppAssets(dir, []string{abs}, nil); err == nil {
		t.Fatal("absolute path must fail the validation, got nil")
	} else if !strings.Contains(err.Error(), "not absolute") {
		t.Fatalf("error must say the path must not be absolute: %v", err)
	}
}

func TestValidateAppAssetsTraversal(t *testing.T) {
	dir := t.TempDir()
	for _, entry := range []string{"../outside.png", "app_assets/../../outside.png", "..\\outside.png"} {
		if _, err := ValidateAppAssets(dir, []string{entry}, nil); err == nil {
			t.Errorf("ValidateAppAssets(%q) must fail on path traversal, got nil", entry)
		} else if !strings.Contains(err.Error(), "escapes the project directory") {
			t.Errorf("ValidateAppAssets(%q) error must say the path escapes the project: %v", entry, err)
		}
	}
}

func TestValidateAppAssetsDuplicate(t *testing.T) {
	dir := t.TempDir()
	writeAppAssetTestFile(t, dir, "app_assets/dup.png", "x")
	// Same path twice, and the same file spelled two ways.
	for _, list := range [][]string{
		{"app_assets/dup.png", "app_assets/dup.png"},
		{"app_assets/dup.png", "app_assets/./dup.png"},
	} {
		if _, err := ValidateAppAssets(dir, list, nil); err == nil {
			t.Errorf("ValidateAppAssets(%v) must fail on duplicates, got nil", list)
		} else if !strings.Contains(err.Error(), "more than once") {
			t.Errorf("ValidateAppAssets(%v) error must say the file is listed more than once: %v", list, err)
		}
	}
}

func TestValidateAppAssetsDuplicateBasename(t *testing.T) {
	dir := t.TempDir()
	writeAppAssetTestFile(t, dir, "a/logo.png", "one")
	writeAppAssetTestFile(t, dir, "b/logo.png", "two")
	_, err := ValidateAppAssets(dir, []string{"a/logo.png", "b/logo.png"}, nil)
	if err == nil {
		t.Fatal("two entries with the same base name must fail, got nil")
	} else if !strings.Contains(err.Error(), "would both stage as assets/logo.png") {
		t.Fatalf("error must say both would stage as assets/logo.png: %v", err)
	}
}

func TestValidateAppAssetsCollisionWithAssets(t *testing.T) {
	dir := t.TempDir()
	writeAppAssetTestFile(t, dir, "media/logo.png", "x")
	// assets: already provides assets/logo.png — the same staged
	// path must fail loudly instead of silently overwriting it.
	_, err := ValidateAppAssets(dir, []string{"media/logo.png"}, []string{"logo.png"})
	if err == nil {
		t.Fatal("a base name already provided by assets: must fail, got nil")
	} else if !strings.Contains(err.Error(), "already provided by assets:") {
		t.Fatalf("error must say the name is already provided by assets:: %v", err)
	}
	// A nested assets: entry with the same base name collides too:
	// every asset stages as assets/<basename>, so data/logo.png and
	// media/logo.png would both land at assets/logo.png. (In a real
	// build ValidateAssets rejects nested assets: entries before this
	// check even runs — the basename comparison is the backstop.)
	if _, err := ValidateAppAssets(dir, []string{"media/logo.png"}, []string{"data/logo.png"}); err == nil {
		t.Fatal("a nested assets: entry with the same base name must collide, got nil")
	}
	// A different base name does not collide.
	if _, err := ValidateAppAssets(dir, []string{"media/logo.png"}, []string{"data/other.png"}); err != nil {
		t.Fatalf("a different base name must not collide: %v", err)
	}
}

func TestStageAppAssetsLayout(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw")
	writeAppAssetTestFile(t, dir, "app_assets/logo.png", "PNGDATA")
	writeAppAssetTestFile(t, dir, "media/config.json", `{"k":1}`)
	entries, err := ValidateAppAssets(dir, []string{"app_assets/logo.png", "media/config.json"}, nil)
	if err != nil {
		t.Fatalf("ValidateAppAssets: %v", err)
	}
	if err := stageAppAssets(dir, raw, entries); err != nil {
		t.Fatalf("stageAppAssets: %v", err)
	}
	// Which paths land where in the .aix: raw assets/<basename>,
	// byte-identical — the directory MIT's AttachCompAssets reads.
	for name, want := range map[string]string{
		"logo.png":    "PNGDATA",
		"config.json": `{"k":1}`,
	} {
		got, err := os.ReadFile(filepath.Join(raw, "assets", name))
		if err != nil {
			t.Fatalf("staged assets/%s missing: %v", name, err)
		}
		if string(got) != want {
			t.Fatalf("staged assets/%s differs from the source", name)
		}
	}
	// The listed paths must NOT appear under assets/: only the
	// base names do.
	if _, err := os.Stat(filepath.Join(raw, "assets", "app_assets")); !os.IsNotExist(err) {
		t.Fatalf("assets/app_assets/ must not be staged")
	}
	if err := stageAppAssets(dir, raw, nil); err != nil {
		t.Fatalf("staging an empty list must be a no-op: %v", err)
	}
}

func TestLoadConfigAppAssets(t *testing.T) {
	dir := t.TempDir()
	yml := "version: '1.0'\nmin_sdk: 7\napp_assets:\n  - 'app_assets/logo.png'\n  - 'media/config.json'\n"
	p := filepath.Join(dir, "aixfy.yml")
	if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
		t.Fatalf("write aixfy.yml: %v", err)
	}
	cfg, err := config.LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(cfg.AppAssets) != 2 || cfg.AppAssets[0] != "app_assets/logo.png" || cfg.AppAssets[1] != "media/config.json" {
		t.Fatalf("cfg.AppAssets = %v, want [app_assets/logo.png media/config.json]", cfg.AppAssets)
	}
}
