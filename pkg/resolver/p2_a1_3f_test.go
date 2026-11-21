package resolver

import (
	"strings"
	"testing"
)

// A direct range dependency no version satisfies must fail at
// resolve time with the clear "no version matches" error (P2 3f),
// not later as "unable to find POM for …:[2.0,3.0)".
func TestResolveArtifactRangeNoMatchErrors(t *testing.T) {
	ar := &ArtifactResolver{
		repos: []Repository{
			&fakeRepo{versions: map[string][]string{
				"com.example:lib": {"1.0.0"},
			}},
		},
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
		inProgress:      make(map[string]bool),
	}
	_, err := ar.ResolveArtifact("com.example:lib:[2.0,3.0)", ScopeCompile, nil)
	if err == nil {
		t.Fatal("expected error resolving unsatisfiable range, got nil")
	}
	if !strings.Contains(err.Error(), "no version of com.example:lib matches") {
		t.Fatalf("expected 'no version matches' error, got: %v", err)
	}
}
