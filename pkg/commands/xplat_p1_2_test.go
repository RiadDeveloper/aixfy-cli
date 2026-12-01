package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// P1-2 (audit 2026-11-23 cross-platform): asset / app_asset /
// res names differing only by case were not detected as
// collisions, so on Windows/macOS (case-insensitive filesystems)
// the second staged copy silently overwrote the first while
// components.json listed both names — and MIT's Linux build
// server then failed the app build. All three validators now
// compare staged names case-folded and fail loudly.

func writeAssetTestFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, "assets", filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

func TestValidateAssetsCaseOnlyCollision(t *testing.T) {
	dir := t.TempDir()
	writeAssetTestFile(t, dir, "Logo.png", "upper")
	writeAssetTestFile(t, dir, "logo.png", "lower")

	// Before the fix both entries validated: on a
	// case-insensitive filesystem they stage to one file.
	err := ValidateAssets(dir, []string{"Logo.png", "logo.png"})
	if err == nil {
		t.Fatal("assets Logo.png + logo.png must fail (case-only collision), got nil")
	} else if !strings.Contains(err.Error(), "differ only by case") {
		t.Fatalf("error must say the names differ only by case: %v", err)
	} else if !strings.Contains(err.Error(), "Logo.png") || !strings.Contains(err.Error(), "logo.png") {
		t.Fatalf("error must name both colliding entries: %v", err)
	}

	// An exact duplicate was not caught either (no duplicate
	// check at all before the fix).
	if err := ValidateAssets(dir, []string{"logo.png", "logo.png"}); err == nil {
		t.Fatal("the same asset listed twice must fail, got nil")
	}

	// Distinct names still pass.
	if err := ValidateAssets(dir, []string{"Logo.png"}); err != nil {
		t.Fatalf("a single asset must pass: %v", err)
	}
}

func TestValidateAppAssetsCaseOnlyCollision(t *testing.T) {
	dir := t.TempDir()
	writeAppAssetTestFile(t, dir, "app_assets/Logo.png", "upper")
	writeAppAssetTestFile(t, dir, "media/logo.png", "lower")

	// Two app_assets with the same base name up to case.
	_, err := ValidateAppAssets(dir, []string{"app_assets/Logo.png", "media/logo.png"}, nil)
	if err == nil {
		t.Fatal("app assets Logo.png + logo.png must fail (case-only collision), got nil")
	} else if !strings.Contains(err.Error(), "differ only by case") {
		t.Fatalf("error must say the names differ only by case: %v", err)
	}

	// An app asset whose base name matches an assets: entry up
	// to case.
	_, err = ValidateAppAssets(dir, []string{"media/logo.png"}, []string{"Logo.png"})
	if err == nil {
		t.Fatal("app asset logo.png vs assets: Logo.png must fail (case-only collision), got nil")
	} else if !strings.Contains(err.Error(), "already provided by assets:") {
		t.Fatalf("error must say the name is already provided by assets:: %v", err)
	}
}

func TestValidateResDirCaseOnlyCollision(t *testing.T) {
	// Two files differing only by case cannot exist on a
	// case-insensitive filesystem: the second write overwrites
	// the first, so there is no collision for the validator to
	// find — and none to guard against, since the filesystem
	// itself folds the names. The check is only meaningful
	// where both files can exist.
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		t.Skip("case-only collisions cannot exist on a case-insensitive filesystem")
	}
	dir := t.TempDir()
	writeResTestFile(t, dir, "layout/mainA.xml", []byte("<root/>"))
	writeResTestFile(t, dir, "layout/maina.xml", []byte("<root/>"))

	// Before the fix both files validated: on a
	// case-insensitive filesystem they stage to one file.
	_, err := ValidateResDir(dir, nil)
	if err == nil {
		t.Fatal("res files layout/mainA.xml + layout/maina.xml must fail (case-only collision), got nil")
	} else if !strings.Contains(err.Error(), "differ only by case") {
		t.Fatalf("error must say the names differ only by case: %v", err)
	}

	// Distinct names still pass.
	dir2 := t.TempDir()
	writeResTestFile(t, dir2, "layout/main.xml", []byte("<root/>"))
	writeResTestFile(t, dir2, "layout/other.xml", []byte("<root/>"))
	if _, err := ValidateResDir(dir2, nil); err != nil {
		t.Fatalf("distinct res files must pass: %v", err)
	}
}
