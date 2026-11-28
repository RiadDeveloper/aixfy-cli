package resolver

import (
	"os"
	"path/filepath"
	"testing"
)

// R2-R8: snapshot version directories were invisible to the
// ListVersions dir-scan fallback: versionDirHasArtifact required a
// file with the literal <artifact>-<version>. prefix, but a
// snapshot dir holds timestamped files only
// (lib-1.0-20261128.120000-1.pom), never lib-1.0-SNAPSHOT.pom —
// so every snapshot version was skipped and range resolution /
// `deps outdated` never saw it.
func TestListVersionsSeesSnapshotDirs(t *testing.T) {
	root := t.TempDir()
	// com.example/demo with no metadata: 1.0 is a release dir, and
	// 1.1-SNAPSHOT holds timestamped files only.
	releaseDir := filepath.Join(root, "com", "example", "demo", "1.0")
	if err := os.MkdirAll(releaseDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(releaseDir, "demo-1.0.pom"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	snapDir := filepath.Join(root, "com", "example", "demo", "1.1-SNAPSHOT")
	if err := os.MkdirAll(snapDir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{
		"demo-1.1-20261128.120000-1.pom",
		"demo-1.1-20261128.120000-1.jar",
		"demo-1.1-20261128.120000-1.jar.sha1",
		"maven-metadata-local.xml",
	} {
		if err := os.WriteFile(filepath.Join(snapDir, f), []byte("x"), 0644); err != nil {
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
	for _, want := range []string{"1.0", "1.1-SNAPSHOT"} {
		if !seen[want] {
			t.Fatalf("version %s missing from ListVersions, got %v", want, versions)
		}
	}
}

// TestListVersionsIgnoresSnapshotSidecarAndMalformedDirs: a snapshot
// dir holding only a checksum sidecar — or only a file whose
// middle segment is not a real snapshot timestamp — still proves
// nothing was installed there and must not count.
func TestListVersionsIgnoresSnapshotSidecarAndMalformedDirs(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		version, file string
	}{
		{"2.0-SNAPSHOT", "demo-2.0-20261128.120000-1.jar.sha1"},
		{"2.1-SNAPSHOT", "demo-2.1-20261128.120000-1.pom"},
		{"2.2-SNAPSHOT", "demo-2.2-notatimestamp.pom"},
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
	// 2.1-SNAPSHOT has a real timestamped pom and MUST be seen;
	// the sidecar-only and malformed dirs must not.
	if !seen["2.1-SNAPSHOT"] {
		t.Fatalf("version 2.1-SNAPSHOT missing from ListVersions, got %v", versions)
	}
	for _, wantAbsent := range []string{"2.0-SNAPSHOT", "2.2-SNAPSHOT"} {
		if seen[wantAbsent] {
			t.Fatalf("version %s must not count (sidecar-only / malformed timestamp), got %v", wantAbsent, versions)
		}
	}
}
