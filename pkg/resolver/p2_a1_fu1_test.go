package resolver

import (
	"strings"
	"testing"
)

// Two local AARs sharing a basename must extract to different
// directories (P2 FU1): deps/a/foo.aar and deps/b/foo.aar used to
// both land in extracted-aars/foo, so only the second survived.
func TestLocalAarExtractName(t *testing.T) {
	// A top-level AAR keeps the plain stem (unchanged behaviour).
	if got := LocalAarExtractName("foo.aar"); got != "foo" {
		t.Fatalf("LocalAarExtractName(foo.aar) = %q, want foo", got)
	}
	a := LocalAarExtractName("a/foo.aar")
	b := LocalAarExtractName("b/foo.aar")
	if a == b {
		t.Fatalf("same-basename subdir AARs collide: a=%q b=%q", a, b)
	}
	if !strings.HasPrefix(a, "foo-") || !strings.HasPrefix(b, "foo-") {
		t.Fatalf("disambiguated names must keep the stem first: a=%q b=%q", a, b)
	}
	if LocalAarExtractName("a/foo.aar") != a {
		t.Fatalf("LocalAarExtractName must be deterministic")
	}
	if c := LocalAarExtractName("a/b/foo.aar"); c == a || c == b {
		t.Fatalf("deeper subdir must differ too: %q vs %q/%q", c, a, b)
	}
	// Two parents that flatten the same way (a-b vs a/b) must still
	// differ — the hash covers the full relative path.
	if x, y := LocalAarExtractName("a-b/foo.aar"), LocalAarExtractName("a/b/foo.aar"); x == y {
		t.Fatalf("flattening collision: %q == %q", x, y)
	}
}
