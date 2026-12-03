package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/services"
)

// A3-L5: relocation's never-relocate guard used only the first
// component's package, so a multi-package project could have its
// other components' classes relocated under the first package's
// repacked/ tree. The guard now exempts every component package.

// extensionPackagePaths derives the exempt set from all components
// in components.json, in first-seen order, deduplicated — and the
// single-package helper still returns the first one (the relocation
// target prefix).
func TestExtensionPackagePathsMultiPackage(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	comps := `[{"type": "com.example.one.First", "name": "First"},` +
		`{"type": "com.example.two.Second", "name": "Second"},` +
		`{"type": "com.example.one.Third", "name": "Third"}]`
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "components.json"), []byte(comps), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	paths, err := bc.extensionPackagePaths()
	if err != nil {
		t.Fatalf("extensionPackagePaths: %v", err)
	}
	want := []string{"com/example/one", "com/example/two"}
	if len(paths) != len(want) {
		t.Fatalf("extensionPackagePaths = %v, want %v", paths, want)
	}
	for i, w := range want {
		if paths[i] != w {
			t.Fatalf("extensionPackagePaths = %v, want %v", paths, want)
		}
	}
	// The first package still fixes the relocation target prefix.
	first, err := bc.extensionPackagePath()
	if err != nil {
		t.Fatalf("extensionPackagePath: %v", err)
	}
	if first != "com/example/one" {
		t.Fatalf("extensionPackagePath = %q, want %q", first, "com/example/one")
	}
}

func TestIsOwnClassMultiPackage(t *testing.T) {
	extPaths := []string{"com/example/one", "com/example/two"}
	prefix := "com/example/one/repacked/"
	cases := []struct {
		name string
		want bool
	}{
		// Own classes in either component package are never relocated.
		{"com/example/one/Foo.class", true},
		{"com/example/two/Bar.class", true},
		{"com/example/two/inner/Baz.class", true},
		// Already under the target prefix: never relocated again.
		{"com/example/one/repacked/com/google/gson/Gson.class", true},
		// Library classes relocate.
		{"com/google/gson/Gson.class", false},
		{"com/example/other/Baz.class", false},
		// A package that merely shares a prefix with an own package
		// is not one: the guard matches on the package boundary.
		{"com/example/oneX/Foo.class", false},
		{"com/example/twoExtra/Bar.class", false},
	}
	for _, tc := range cases {
		if got := isOwnClass(tc.name, extPaths, prefix); got != tc.want {
			t.Errorf("isOwnClass(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}
