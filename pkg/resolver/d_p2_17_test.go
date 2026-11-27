package resolver

import "testing"

// D-P2-17: `_` is NOT a version separator — Maven treats it as part
// of a string token (only `.` and `-` separate, plus digit/letter
// transitions). The old tokenizer split on `_` exactly like `-`, so
// `1.0_1` parsed identically to `1.0-1` and compared equal.
// Expected orderings below were verified against real Maven
// (maven-artifact 3.10.0 ComparableVersion):
//
//	1.0_1 -> 1-_-1, tokens [1, [_, [1]]]; 1.0_1 < 1.0-1,
//	1.0_1 > 1.0, 1.0_1 < 1.0_2, 1.0_rc1 > 1.0-rc1, 2.0_1 < 2.0-1.
func TestDP2_17_UnderscoreIsStringToken(t *testing.T) {
	pairs := []struct {
		a, b string
		want int
	}{
		{"1.0_1", "1.0-1", -1},
		{"1.0-1", "1.0_1", 1},
		{"1.0_1", "1.0", 1},
		{"1.0", "1.0_1", -1},
		{"1.0_1", "1.0_2", -1},
		{"1.0_2", "1.0_1", 1},
		{"1.0_rc1", "1.0-rc1", 1},
		{"1.0-rc1", "1.0_rc1", -1},
		{"2.0_1", "2.0-1", -1},
		{"1.0_1", "1.0.1", -1},
		{"1.0_1", "1.0_1", 0},
		// `_` joins the surrounding letters into one string token:
		// "1.0_a_b" is a single unknown qualifier "_a_b", which
		// sorts lexically before the unknown qualifier "a"
		// ("_" < "a") — verified against real Maven above.
		{"1.0_a_b", "1.0-a-b", -1},
	}
	for _, p := range pairs {
		got := ParseMavenVersion(p.a).CompareTo(ParseMavenVersion(p.b))
		sign := 0
		if got < 0 {
			sign = -1
		} else if got > 0 {
			sign = 1
		}
		if sign != p.want {
			t.Errorf("CompareTo(%q, %q) sign = %d (raw %d), want %d (canon %q vs %q)",
				p.a, p.b, sign, got, p.want,
				ParseMavenVersion(p.a).Canonical, ParseMavenVersion(p.b).Canonical)
		}
	}
	// Canonical form must match Maven's: 1.0_1 -> "1-_-1".
	if got := ParseMavenVersion("1.0_1").Canonical; got != "1-_-1" {
		t.Errorf("Canonical of 1.0_1 = %q, want %q", got, "1-_-1")
	}
	if !ParseMavenVersion("1.0_1").Equal(ParseMavenVersion("1.0-_-1")) {
		t.Errorf("1.0_1 should Equal 1.0-_-1 (Maven parses both to [1, [_, [1]]])")
	}
	if ParseMavenVersion("1.0_1").Equal(ParseMavenVersion("1.0-1")) {
		t.Errorf("1.0_1 must NOT Equal 1.0-1")
	}
}
