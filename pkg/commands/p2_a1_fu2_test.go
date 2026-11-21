package commands

import (
	"strings"
	"testing"
)

// Maven coordinates must be translated to Gradle string notation when
// generating the resolver build.gradle (P2 FU2): Gradle reads
// "g:a:packaging:version" as version=packaging and
// "g:a:packaging:classifier:version" as invalid notation.
//
// The translation avoids the "@extension" form wherever a
// transitive-preserving notation exists: an explicit extension
// makes the dependency artifact-only in Gradle, silently dropping
// its transitive dependencies (verified live against Gradle
// 9.9.1). Plain g:a:v fetches the right artifact for aar- and
// jar-packaged modules (Gradle reads the packaging from the POM),
// and g:a:v:classifier fetches a classified jar with transitives.
func TestGradleNotation(t *testing.T) {
	cases := []struct {
		coord string
		want  string
	}{
		// Plain 3-part coordinates pass through unchanged.
		{"com.example:demo:2.0", "com.example:demo:2.0"},
		// 5-part jar classifier: extension defaults to jar.
		{"com.example:demo:jar:tests:2.0", "com.example:demo:2.0:tests"},
		// 5-part non-jar classifier: no transitive-preserving
		// notation exists, so the @packaging form stays.
		{"com.example:demo:aar:tests:2.0", "com.example:demo:2.0:tests@aar"},
		// 4-part non-jar: plain form — Gradle reads the packaging
		// from the POM (and keeps transitives, unlike g:a:v@aar).
		{"com.example:demo:aar:2.0", "com.example:demo:2.0"},
		// 4-part jar: plain form.
		{"com.example:demo:jar:2.0", "com.example:demo:2.0"},
		// Dynamic versions pass through.
		{"com.example:demo:1.+", "com.example:demo:1.+"},
	}
	for _, tc := range cases {
		got, err := gradleNotation(tc.coord)
		if err != nil {
			t.Fatalf("gradleNotation(%q) returned error: %v", tc.coord, err)
		}
		if got != tc.want {
			t.Fatalf("gradleNotation(%q) = %q, want %q", tc.coord, got, tc.want)
		}
	}
}

func TestGradleNotationRejectsBadCoord(t *testing.T) {
	for _, coord := range []string{"com.example:demo", "com.example", "", "a:b:c:d:e:f"} {
		if _, err := gradleNotation(coord); err == nil {
			t.Fatalf("gradleNotation(%q) should error, got nil", coord)
		}
	}
}

// The generated dependencies block must carry the translated
// notation, not the raw Maven coordinate.
func TestGradleDependenciesBlockTranslates(t *testing.T) {
	block, err := gradleDependenciesBlock(
		[]string{"com.example:demo:jar:tests:2.0", "com.example:demo:aar:1.0"},
		[]string{"com.example:prov:2.0"},
	)
	if err != nil {
		t.Fatalf("gradleDependenciesBlock returned error: %v", err)
	}
	for _, want := range []string{
		`downloadDependencies "com.example:demo:2.0:tests"`,
		`downloadDependencies "com.example:demo:1.0"`,
		`downloadDependencies "com.example:prov:2.0"`,
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("dependencies block missing %s, got:\n%s", want, block)
		}
	}
	if strings.Contains(block, "com.example:demo:jar:tests:2.0") {
		t.Fatalf("dependencies block still carries the raw 5-part coordinate:\n%s", block)
	}
}
