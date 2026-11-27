package resolver

import (
	"errors"
	"strings"
	"testing"
)

// D-P2-12: resolveRangeVersion swallowed per-repo errors — a repo
// that timed out looked exactly like a repo that 404'd, and the
// final error never said which.

func TestResolveRangeVersionSurfacesRepoErrors(t *testing.T) {
	ar := &ArtifactResolver{
		repos: []Repository{
			&failingRepo{loc: "https://repo.example/maven", err: errors.New("connection refused")},
			&fakeRepo{versions: map[string][]string{
				"com.example:lib": {"1.0.0"},
			}},
		},
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	_, err := ar.resolveCoordVersion("com.example:lib:[2.0,3.0)", nil, nil)
	if err == nil {
		t.Fatal("range with no match and a failing repo returned no error")
	}
	if !strings.Contains(err.Error(), "repo.example") {
		t.Errorf("error %q does not name the failing repo", err.Error())
	}
	if !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("error %q does not carry the repo's error", err.Error())
	}
}

func TestResolveRangeVersionFailingRepoDoesNotBlockMatch(t *testing.T) {
	ar := &ArtifactResolver{
		repos: []Repository{
			&failingRepo{loc: "https://repo.example/maven", err: errors.New("connection refused")},
			&fakeRepo{versions: map[string][]string{
				"com.example:lib": {"2.5.1", "2.5.0"},
			}},
		},
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	got, err := ar.resolveCoordVersion("com.example:lib:[2.0,3.0)", nil, nil)
	if err != nil {
		t.Fatalf("a failing repo must not fail resolution while another answers: %v", err)
	}
	if got != "2.5.1" {
		t.Fatalf("expected 2.5.1, got %q", got)
	}
}

func TestResolveRangeVersionPlainMissHasNoAttempts(t *testing.T) {
	ar := &ArtifactResolver{
		repos: []Repository{
			&fakeRepo{versions: map[string][]string{
				"com.example:lib": {"1.0.0"},
			}},
		},
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	_, err := ar.resolveCoordVersion("com.example:lib:[2.0,3.0)", nil, nil)
	if err == nil {
		t.Fatal("range with no match returned no error")
	}
	if strings.Contains(err.Error(), "(") {
		t.Errorf("plain 404-style miss should not carry repo attempts, got %q", err.Error())
	}
}
