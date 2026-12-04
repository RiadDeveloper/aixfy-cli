package resolver

import "testing"

// Review loop 2026-12-03, cycle 7, area B (sync / deps / jetify /
// kotlin): one targeted test per finding, each failing before its
// fix and passing after.

// B7-L1: `excludes:` entries with whitespace inside a segment
// diverged by resolver — Maven's exclusionMatches compared
// literally (silently matching nothing) while Gradle's
// gradleExcludeRules trims each segment and applies the exclusion.
// Trimming each segment in exclusionMatches makes one entry mean
// the same thing on both resolvers.
func TestCycle7B_ExclusionMatchesTrimsInnerWhitespace(t *testing.T) {
	cases := []struct {
		ex, coord string
		want      bool
	}{
		{"com.example :foo", "com.example:foo:1.0", true},
		{"com.example: foo", "com.example:foo:1.0", true},
		{"com.example:foo: 1.0", "com.example:foo:1.0", true},
		{"com.example : foo : 1.0", "com.example:foo:1.0", true},
		{"com.example :foo:jar: 1.0", "com.example:foo:jar:1.0", true},
		// Controls: the already-trimmed forms, and real mismatches
		// that must stay non-matches after trimming.
		{"com.example:foo", "com.example:foo:1.0", true},
		{" com.example:foo", "com.example:foo:1.0", true},
		{"com.example:foo ", "com.example:foo:1.0", true},
		{"com.example :bar", "com.example:foo:1.0", false},
		{"com.example: foo:2.0", "com.example:foo:1.0", false},
		{"com.example :foo", "com.example:bar:1.0", false},
	}
	for _, c := range cases {
		if got := exclusionMatches(c.ex, c.coord); got != c.want {
			t.Errorf("exclusionMatches(%q, %q) = %v, want %v", c.ex, c.coord, got, c.want)
		}
	}
}
