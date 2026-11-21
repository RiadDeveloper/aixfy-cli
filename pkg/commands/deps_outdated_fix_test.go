package commands

import (
	"aixfy/pkg/resolver"
	"testing"
)

// Repro (D3): "g:a:jar:tests:1.0" updated to 2.0 must stay
// "g:a:jar:tests:2.0" — dropping the "jar" packaging segment turns it
// into "g:a:tests:2.0", which re-parses with "tests" as the packaging
// instead of the classifier.
func TestAuditDepsOutdatedKeepsJarPackagingWithClassifier(t *testing.T) {
	parsed, err := resolver.ParseArtifactCoordinate("com.example:demo:jar:tests:1.0")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := updatedCoordinate(parsed, "2.0")
	if got != "com.example:demo:jar:tests:2.0" {
		t.Fatalf("BUG: updated coordinate = %q, want %q", got, "com.example:demo:jar:tests:2.0")
	}
	reparsed, err := resolver.ParseArtifactCoordinate(got)
	if err != nil {
		t.Fatalf("re-parse of %q: %v", got, err)
	}
	if reparsed.Packaging != "jar" || reparsed.Classifier != "tests" || reparsed.Version != "2.0" {
		t.Fatalf("BUG: re-parsed %q as packaging=%q classifier=%q version=%q", got, reparsed.Packaging, reparsed.Classifier, reparsed.Version)
	}
}

// The non-jar packaging and plain cases must keep working.
func TestAuditDepsOutdatedUpdatedCoordinateShapes(t *testing.T) {
	cases := []struct{ in, latest, want string }{
		{"com.example:demo:1.0", "2.0", "com.example:demo:2.0"},
		{"com.example:demo:aar:1.0", "2.0", "com.example:demo:aar:2.0"},
		{"com.example:demo:aar:tests:1.0", "2.0", "com.example:demo:aar:tests:2.0"},
		{"com.example:demo:jar:1.0", "2.0", "com.example:demo:2.0"},
	}
	for _, c := range cases {
		parsed, err := resolver.ParseArtifactCoordinate(c.in)
		if err != nil {
			t.Fatalf("parse %q: %v", c.in, err)
		}
		if got := updatedCoordinate(parsed, c.latest); got != c.want {
			t.Errorf("updatedCoordinate(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
