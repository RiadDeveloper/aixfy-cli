package resolver

import "testing"

// ParseVersionRange must reject empty bounds (P2 8e): "[]" used to
// parse as an exact range over an empty version, and "[,]" as an
// unbounded restriction whose Contains is true for every version.
func TestParseVersionRangeRejectsEmptyBounds(t *testing.T) {
	for _, spec := range []string{"[]", "[,]", "(,)", "[ , ]"} {
		if _, err := ParseVersionRange(spec); err == nil {
			t.Fatalf("ParseVersionRange(%q) should error, got nil", spec)
		}
	}
}

// The still-valid neighbours of the rejected forms must keep parsing:
// one-sided bounds and exact single versions.
func TestParseVersionRangeEmptyBoundNeighbours(t *testing.T) {
	for _, spec := range []string{"[,2.0)", "[1.0,)", "(,2.0]", "[1.0]", "[2.5.1]"} {
		if _, err := ParseVersionRange(spec); err != nil {
			t.Fatalf("ParseVersionRange(%q) should parse, got error: %v", spec, err)
		}
	}
}
