package resolver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Batch A4 (audit 2026-11-22, resolver slice F2): corrupt / stale
// artifacts in the local store used to be served unchecked —
// DownloadArtifact / DownloadSourcesJar / resolvePomChain took the
// local-first hit with no checksum check, while verifyCached only
// ran on the remote path. A local hit must now be verified against
// its checksum sidecar and fall through to the remote fetch on
// mismatch. Files with no sidecar stay trusted, as before.

func writeFixLocalFile(t *testing.T, local *LocalRepository, path string, content []byte, sha1Hex string) {
	t.Helper()
	if _, err := local.Save(path, content); err != nil {
		t.Fatal(err)
	}
	if sha1Hex != "" {
		if err := os.WriteFile(filepath.Join(local.RepositoryPath, path+".sha1"), []byte(sha1Hex+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFix_CorruptLocalArtifactNotServed(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	coord, _ := ParseArtifactCoordinate("com.example:lib:1.0")
	// The stored bytes do NOT match the sidecar (which holds the
	// SHA-1 of the good bytes).
	writeFixLocalFile(t, local, coord.ArtifactFilePath("jar"), []byte("corrupt-bytes"), computeSHA1([]byte("good-bytes")))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	if got, err := ar.DownloadArtifact(Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"}); err == nil {
		t.Fatalf("corrupt local jar must not be served, got path %q", got)
	}
}

func TestFix_GoodLocalArtifactStillServed(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	coord, _ := ParseArtifactCoordinate("com.example:lib:1.0")
	content := []byte("good-bytes")
	writeFixLocalFile(t, local, coord.ArtifactFilePath("jar"), content, computeSHA1(content))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	got, err := ar.DownloadArtifact(Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"})
	if err != nil {
		t.Fatalf("matching-checksum local jar must be served: %v", err)
	}
	if !strings.HasSuffix(got, filepath.Join("com", "example", "lib", "1.0", "lib-1.0.jar")) {
		t.Fatalf("served path = %q, want the cached jar", got)
	}
}

func TestFix_LocalArtifactWithoutSidecarStillTrusted(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	coord, _ := ParseArtifactCoordinate("com.example:lib:1.0")
	writeFixLocalFile(t, local, coord.ArtifactFilePath("jar"), []byte("hand-placed-bytes"), "")
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	if _, err := ar.DownloadArtifact(Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"}); err != nil {
		t.Fatalf("local jar with no checksum sidecar must stay trusted: %v", err)
	}
}

func TestFix_CorruptLocalPomNotServed(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	coord, _ := ParseArtifactCoordinate("com.example:lib:1.0")
	writeFixLocalFile(t, local, coord.PomPath(), []byte("<project/>"), computeSHA1([]byte("<project><modelVersion>4.0.0</modelVersion></project>")))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	if _, err := ar.resolvePomChain("com.example:lib:1.0", map[string]bool{}, 0, 0); err == nil {
		t.Fatalf("corrupt local POM must not be served")
	}
}

func TestFix_CorruptLocalSourcesJarNotServed(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	coord, _ := ParseArtifactCoordinate("com.example:lib:1.0")
	sourcesPath := strings.TrimSuffix(coord.ArtifactFilePath("jar"), ".jar") + "-sources.jar"
	writeFixLocalFile(t, local, sourcesPath, []byte("corrupt-sources"), computeSHA1([]byte("good-sources")))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	if got, err := ar.DownloadSourcesJar(Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"}); err == nil {
		t.Fatalf("corrupt local sources jar must not be served, got path %q", got)
	}
}
