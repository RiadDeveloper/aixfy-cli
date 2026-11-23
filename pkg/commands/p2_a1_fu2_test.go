package commands

import (
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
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

// J15 (2026-11-22): `deps tree` printed nothing for a project
// whose only roots were shared_deps — the direct-root check did
// not look at shared_deps.
func TestIsDirectDepIncludesSharedDeps(t *testing.T) {
	cfg := &config.Config{
		Dependencies:         []string{"com.google.code.gson:gson:2.10.1"},
		SharedDeps:           []string{"androidx.appcompat:appcompat:1.6.1"},
		ProvidedDependencies: []string{"com.google.code.gson:gson:2.9.0"},
		CompileTime:          []string{"com.squareup.okhttp3:okhttp:4.10.0"},
	}
	for _, coord := range []string{
		"com.google.code.gson:gson:2.10.1",
		"androidx.appcompat:appcompat:1.6.1",
		"com.google.code.gson:gson:2.9.0",
		"com.squareup.okhttp3:okhttp:4.10.0",
	} {
		if !isDirectDep(coord, cfg) {
			t.Errorf("isDirectDep(%q) = false, want true", coord)
		}
	}
	if isDirectDep("com.squareup.okio:okio-jvm:3.0.0", cfg) {
		t.Errorf("isDirectDep(transitive okio) = true, want false")
	}
	// An AAR root is listed g:a:v in aixfy.yml but keyed g:a:aar:v
	// in the box; the tree must still recognise it.
	if !isDirectDep("androidx.appcompat:appcompat:aar:1.6.1", cfg) {
		t.Errorf("isDirectDep(appcompat aar-key) = false, want true")
	}
	if isDirectDep("com.squareup.okhttp3:okhttp-urlconnection:4.10.0", cfg) {
		t.Errorf("isDirectDep must not confuse different artifacts")
	}
	// Final round (2026-11-23): a root declared as 2.10.1 whose
	// transitive branch wants 2.11.0 resolves to 2.11.0 — the
	// resolved winner is still the root and must appear in the
	// tree, not vanish from it.
	if !isDirectDep("com.google.code.gson:gson:2.11.0", cfg) {
		t.Errorf("isDirectDep(gson winner 2.11.0) = false, want true")
	}
}

// J14 (2026-11-22): the compile and provided closures of one
// Gradle sync collapse to one version per conflict key, with scope
// from the closure the artifact came from — a provided root's
// transitive (okio, via okhttp) stays provided and is never merged,
// so ProGuard never sees a library class (okhttp) depending on a
// program class (okio). On a tie the compile copy wins; across
// versions the highest wins, matching resolver.DeduplicateVersions.
func TestCollapseGradleDepScopes(t *testing.T) {
	compileArts := map[string]resolver.Artifact{
		"com.google.code.gson:gson:2.10.1": {Coordinate: "com.google.code.gson:gson:2.10.1", Scope: resolver.ScopeCompile},
		"org.jetbrains:annotations:13.0":   {Coordinate: "org.jetbrains:annotations:13.0", Scope: resolver.ScopeCompile},
		"com.example:shared:1.0":           {Coordinate: "com.example:shared:1.0", Scope: resolver.ScopeCompile},
	}
	providedArts := map[string]resolver.Artifact{
		"com.squareup.okhttp3:okhttp:4.10.0": {Coordinate: "com.squareup.okhttp3:okhttp:4.10.0", Scope: resolver.ScopeProvided},
		"com.squareup.okio:okio-jvm:3.0.0":   {Coordinate: "com.squareup.okio:okio-jvm:3.0.0", Scope: resolver.ScopeProvided},
		"org.jetbrains:annotations:13.0":     {Coordinate: "org.jetbrains:annotations:13.0", Scope: resolver.ScopeProvided},
		"com.example:shared:2.0":             {Coordinate: "com.example:shared:2.0", Scope: resolver.ScopeProvided},
	}
	got := collapseGradleDepScopes(compileArts, providedArts)

	// Provided-only transitive stays provided.
	if a, ok := got["com.squareup.okio:okio-jvm:3.0.0"]; !ok || a.Scope != resolver.ScopeProvided {
		t.Errorf("okio: got %+v, want provided 3.0.0", a)
	}
	if a, ok := got["com.squareup.okhttp3:okhttp:4.10.0"]; !ok || a.Scope != resolver.ScopeProvided {
		t.Errorf("okhttp: got %+v, want provided 4.10.0", a)
	}
	// Compile-only artifact stays compile.
	if a, ok := got["com.google.code.gson:gson:2.10.1"]; !ok || a.Scope != resolver.ScopeCompile {
		t.Errorf("gson: got %+v, want compile 2.10.1", a)
	}
	// Same version in both closures: compile wins the tie.
	if a, ok := got["org.jetbrains:annotations:13.0"]; !ok || a.Scope != resolver.ScopeCompile {
		t.Errorf("annotations: got %+v, want compile 13.0", a)
	}
	// Different versions: the highest wins, whatever its scope.
	if _, ok := got["com.example:shared:1.0"]; ok {
		t.Errorf("shared 1.0 should have lost to 2.0")
	}
	if a, ok := got["com.example:shared:2.0"]; !ok || a.Scope != resolver.ScopeProvided {
		t.Errorf("shared: got %+v, want provided 2.0", a)
	}
	if len(got) != 5 {
		t.Errorf("got %d artifacts, want 5: %v", len(got), got)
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
		`downloadProvided "com.example:prov:2.0"`,
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("dependencies block missing %s, got:\n%s", want, block)
		}
	}
	if strings.Contains(block, "com.example:demo:jar:tests:2.0") {
		t.Fatalf("dependencies block still carries the raw 5-part coordinate:\n%s", block)
	}
}
