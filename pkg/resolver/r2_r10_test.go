package resolver

import (
	"strings"
	"testing"
)

// R2-R10: a malformed range with more than one comma was silently
// accepted — parseRestriction split on the FIRST comma only, so
// [1.0,2.0,3.0] took "2.0,3.0" as its upper bound, and
// ParseMavenVersion swallows that leniently. A single restriction
// has exactly one comma; reject anything with more.
func TestParseVersionRangeRejectsMultiComma(t *testing.T) {
	for _, spec := range []string{"[1.0,2.0,3.0]", "(1.0,2.0,3.0]", "[1.0,2.0,3.0)", "[,1.0,2.0]"} {
		if _, err := ParseVersionRange(spec); err == nil {
			t.Fatalf("ParseVersionRange(%q) should error, got nil", spec)
		}
	}
}

// The still-valid neighbours must keep parsing: a genuine
// multi-range (two bracketed restrictions separated by a comma)
// and ordinary one- and two-sided ranges.
func TestParseVersionRangeMultiCommaNeighbours(t *testing.T) {
	for _, spec := range []string{"[1.0,2.0]", "(,1.0],[2.0,3.0)", "(,1.0], [1.2,)", "[1.0,)", "[,2.0)"} {
		if _, err := ParseVersionRange(spec); err != nil {
			t.Fatalf("ParseVersionRange(%q) should parse, got error: %v", spec, err)
		}
	}
}

// TestResolveArtifactMalformedRangeSurfaces: the parser rejection
// must reach the caller as the malformed-range error — the old
// `err == nil` guard in resolveArtifact skipped range resolution
// entirely on a parse error, so the raw range reached the POM
// lookup and surfaced only as a confusing "unable to find POM".
func TestResolveArtifactMalformedRangeSurfaces(t *testing.T) {
	local := NewLocalRepository(t.TempDir(), "test")
	writeFixPom(t, local, "com.example:lib:1.0", pomDoc("com.example", "lib", "1.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	_, err := ar.ResolveArtifact("com.example:lib:[1.0,2.0,3.0]", ScopeCompile, nil)
	if err == nil {
		t.Fatalf("expected an error for a malformed range, got none")
	}
	if !strings.Contains(err.Error(), "multiple commas") {
		t.Fatalf("error should name the malformed range, got: %v", err)
	}
}
