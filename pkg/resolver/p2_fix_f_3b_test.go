package resolver

// P2 fix-F repro tests (2026-11-21, T5 3b): LocalRepository's
// dir-scan fallback for ListVersions only counted a version dir
// when it held <artifact>-<version>.pom, so a version installed
// with only its artifact file (jar/aar, no pom) was invisible to
// range resolution and `deps outdated`.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFixF_ListVersionsSeesArtifactOnlyDirs(t *testing.T) {
	root := t.TempDir()
	// com.example/demo with no metadata: 1.0 has only its jar,
	// 2.0 has only its aar, 3.0 has the classic pom.
	for _, tc := range []struct{ version, file string }{
		{"1.0", "demo-1.0.jar"},
		{"2.0", "demo-2.0.aar"},
		{"3.0", "demo-3.0.pom"},
	} {
		dir := filepath.Join(root, "com", "example", "demo", tc.version)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, tc.file), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	local := NewLocalRepository(root, "test")
	versions, err := local.ListVersions("com.example", "demo")
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	seen := make(map[string]bool)
	for _, v := range versions {
		seen[v.Original] = true
	}
	for _, want := range []string{"1.0", "2.0", "3.0"} {
		if !seen[want] {
			t.Fatalf("version %s missing from ListVersions, got %v", want, versions)
		}
	}
}

func TestFixF_ListVersionsIgnoresChecksumOnlyDirs(t *testing.T) {
	root := t.TempDir()
	// A version dir holding only a checksum sidecar proves nothing
	// was ever installed there: it must not count as a version.
	dir := filepath.Join(root, "com", "example", "demo", "9.9")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "demo-9.9.jar.sha1"), []byte("abc"), 0644); err != nil {
		t.Fatal(err)
	}
	local := NewLocalRepository(root, "test")
	versions, err := local.ListVersions("com.example", "demo")
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	for _, v := range versions {
		if v.Original == "9.9" {
			t.Fatalf("checksum-only dir must not count as version 9.9, got %v", versions)
		}
	}
}
