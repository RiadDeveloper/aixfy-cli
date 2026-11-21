package resolver

import (
	"os"
	"path/filepath"
	"testing"
)

// fakeRepo is a minimal in-memory Repository for tests.
type fakeRepo struct {
	versions map[string][]string // "group:artifact" -> versions
}

func (f *fakeRepo) ID() string       { return "fake" }
func (f *fakeRepo) Location() string { return "fake" }
func (f *fakeRepo) FetchPom(coord ArtifactCoordinate) (*FetchResult, error) {
	return nil, nil
}
func (f *fakeRepo) FetchArtifact(coord ArtifactCoordinate, extension string) (*FetchResult, error) {
	return nil, nil
}
func (f *fakeRepo) ListVersions(groupId, artifactId string) ([]MavenVersion, error) {
	vs, ok := f.versions[groupId+":"+artifactId]
	if !ok {
		return nil, nil
	}
	var out []MavenVersion
	for _, v := range vs {
		out = append(out, ParseMavenVersion(v))
	}
	return out, nil
}
func (f *fakeRepo) FetchRaw(path string) (*FetchResult, error) { return nil, nil }
func (f *fakeRepo) Close() error                               { return nil }

// Exact ranges like [2.5.1] name one version and must resolve without
// any metadata lookup (no local cache, no network).
func TestResolveCoordVersionExactRangeNoLookup(t *testing.T) {
	ar := &ArtifactResolver{
		repos:           nil,
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	got, err := ar.resolveCoordVersion("androidx.lifecycle:lifecycle-common:[2.5.1]", nil, nil)
	if err != nil {
		t.Fatalf("resolveCoordVersion returned error: %v", err)
	}
	if got != "2.5.1" {
		t.Fatalf("expected 2.5.1, got %q", got)
	}
}

// A stale local cache (only versions outside the range) must not stop
// the resolver from asking the remotes — this is the androidx
// lifecycle-common [2.5.1] bug: the local dir scan found only 2.3.1,
// so the old code never consulted Google Maven and returned the raw
// range string, which then failed to fetch a POM.
func TestResolveCoordVersionStaleLocalCacheFallsBackToRemote(t *testing.T) {
	localDir := t.TempDir()
	// Simulate a stale local cache: only version 1.0.0 was downloaded.
	if err := os.MkdirAll(filepath.Join(localDir, "com", "example", "lib", "1.0.0"), 0755); err != nil {
		t.Fatal(err)
	}
	ar := &ArtifactResolver{
		repos: []Repository{
			&fakeRepo{versions: map[string][]string{
				"com.example:lib": {"2.5.1", "2.5.0"},
			}},
		},
		localRepo:       NewLocalRepository(localDir, "local"),
		alreadyResolved: make(map[string]bool),
	}
	got, err := ar.resolveCoordVersion("com.example:lib:[2.0,3.0)", nil, nil)
	if err != nil {
		t.Fatalf("resolveCoordVersion returned error: %v", err)
	}
	if got != "2.5.1" {
		t.Fatalf("expected 2.5.1 from the remote, got %q", got)
	}
}

// When no version matches anywhere, resolving the range is an error
// (P2 3f): returning the raw range string as the "version" only
// surfaced later as a confusing "unable to find POM for …:[2.0,3.0)".
func TestResolveCoordVersionNoMatchErrors(t *testing.T) {
	ar := &ArtifactResolver{
		repos: []Repository{
			&fakeRepo{versions: map[string][]string{
				"com.example:lib": {"1.0.0"},
			}},
		},
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	got, err := ar.resolveCoordVersion("com.example:lib:[2.0,3.0)", nil, nil)
	if err == nil {
		t.Fatalf("expected error, got version %q", got)
	}
	if got != "" {
		t.Fatalf("expected empty version on error, got %q", got)
	}
}
