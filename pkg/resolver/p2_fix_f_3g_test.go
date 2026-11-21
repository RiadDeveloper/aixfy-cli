package resolver

// P2 fix-F repro tests (2026-11-21, T5 3g):
// plusVersionToRange accumulated the last version segment with plain
// int arithmetic (n = n*10 + digit), so a huge numeric segment like
// "99999999999999999999.+" wrapped silently and produced a nonsense
// (possibly negative) upper bound instead of an error.

import "testing"

func TestFixF_PlusVersionHugeSegmentErrors(t *testing.T) {
	if _, err := plusVersionToRange("99999999999999999999.+"); err == nil {
		t.Fatalf("a version segment that overflows int64 must error, not wrap around")
	}
	if _, err := plusVersionToRange("9223372036854775807.+"); err == nil {
		t.Fatalf("MaxInt64 as the last segment must error (n+1 would overflow), not wrap")
	}
}

func TestFixF_PlusVersionNormalStillWorks(t *testing.T) {
	vr, err := plusVersionToRange("1.+")
	if err != nil {
		t.Fatalf("1.+: %v", err)
	}
	if vr.String() != "[1,2)" {
		t.Fatalf("1.+ must become [1,2), got %s", vr.String())
	}
	vr, err = plusVersionToRange("1.2.+")
	if err != nil {
		t.Fatalf("1.2.+: %v", err)
	}
	if vr.String() != "[1.2,1.3)" {
		t.Fatalf("1.2.+ must become [1.2,1.3), got %s", vr.String())
	}
}
