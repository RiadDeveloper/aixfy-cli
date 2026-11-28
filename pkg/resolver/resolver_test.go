package resolver

import (
	"os"
	"path/filepath"
	"testing"
)

// fakeRepo is a minimal in-memory Repository for tests.
type fakeRepo struct {
	versions map[string][]string // "group:artifact" -> versions
}

func (f *fakeRepo) ID() string       { return "fake" }
func (f *fakeRepo) Location() string { return "fake" }
func (f *fakeRepo) FetchPom(coord ArtifactCoordinate) (*FetchResult, error) {
	return nil, nil
}
func (f *fakeRepo) FetchArtifact(coord ArtifactCoordinate, extension string) (*FetchResult, error) {
	return nil, nil
}
func (f *fakeRepo) ListVersions(groupId, artifactId string) ([]MavenVersion, error) {
	vs, ok := f.versions[groupId+":"+artifactId]
	if !ok {
		return nil, nil
	}
	var out []MavenVersion
	for _, v := range vs {
		out = append(out, ParseMavenVersion(v))
	}
	return out, nil
}
func (f *fakeRepo) FetchRaw(path string) (*FetchResult, error) { return nil, nil }
func (f *fakeRepo) Close() error                               { return nil }

// Exact ranges like [2.5.1] name one version and must resolve without
// any metadata lookup (no local cache, no network).
func TestResolveCoordVersionExactRangeNoLookup(t *testing.T) {
	ar := &ArtifactResolver{
		repos:           nil,
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	got, err := ar.resolveCoordVersion("androidx.lifecycle:lifecycle-common:[2.5.1]", nil, nil)
	if err != nil {
		t.Fatalf("resolveCoordVersion returned error: %v", err)
	}
	if got != "2.5.1" {
		t.Fatalf("expected 2.5.1, got %q", got)
	}
}

// A stale local cache (only versions outside the range) must not stop
// the resolver from asking the remotes — this is the androidx
// lifecycle-common [2.5.1] bug: the local dir scan found only 2.3.1,
// so the old code never consulted Google Maven and returned the raw
// range string, which then failed to fetch a POM.
func TestResolveCoordVersionStaleLocalCacheFallsBackToRemote(t *testing.T) {
	localDir := t.TempDir()
	// Simulate a stale local cache: only version 1.0.0 was downloaded.
	if err := os.MkdirAll(filepath.Join(localDir, "com", "example", "lib", "1.0.0"), 0755); err != nil {
		t.Fatal(err)
	}
	ar := &ArtifactResolver{
		repos: []Repository{
			&fakeRepo{versions: map[string][]string{
				"com.example:lib": {"2.5.1", "2.5.0"},
			}},
		},
		localRepo:       NewLocalRepository(localDir, "local"),
		alreadyResolved: make(map[string]bool),
	}
	got, err := ar.resolveCoordVersion("com.example:lib:[2.0,3.0)", nil, nil)
	if err != nil {
		t.Fatalf("resolveCoordVersion returned error: %v", err)
	}
	if got != "2.5.1" {
		t.Fatalf("expected 2.5.1 from the remote, got %q", got)
	}
}

// When no version matches anywhere, resolving the range is an error
// (P2 3f): returning the raw range string as the "version" only
// surfaced later as a confusing "unable to find POM for …:[2.0,3.0)".
func TestResolveCoordVersionNoMatchErrors(t *testing.T) {
	ar := &ArtifactResolver{
		repos: []Repository{
			&fakeRepo{versions: map[string][]string{
				"com.example:lib": {"1.0.0"},
			}},
		},
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	got, err := ar.resolveCoordVersion("com.example:lib:[2.0,3.0)", nil, nil)
	if err == nil {
		t.Fatalf("expected error, got version %q", got)
	}
	if got != "" {
		t.Fatalf("expected empty version on error, got %q", got)
	}
}

// FP2-5: interpolateVersion must match the interpolator's property
// rules (PomInterpolator.resolveProperty, D-P2-15) — three gaps in
// one function:
// (a) an explicitly-empty property + ":-" default resolves to the
// default, not "";
// (b) ${env.FOO} resolves from the environment;
// (c) Java system properties (${java.version}, ${os.name}) resolve.
func TestInterpolateVersionPropertyRules(t *testing.T) {
	ar := &ArtifactResolver{}
	depPom := &Pom{Properties: map[string]string{"empty": "", "v": "1.5"}}

	// (a) Empty property + default -> default.
	got, err := ar.interpolateVersion("${empty:-2.0}", depPom, nil)
	if err != nil {
		t.Fatalf("interpolateVersion empty+default: %v", err)
	}
	if got != "2.0" {
		t.Fatalf("explicitly-empty property with default must resolve to the default, got %q", got)
	}
	// (a) Empty property without a default still resolves empty
	// (D-P2-15: explicitly empty IS resolved, to "").
	got, err = ar.interpolateVersion("${empty}", depPom, nil)
	if err != nil {
		t.Fatalf("interpolateVersion empty: %v", err)
	}
	if got != "" {
		t.Fatalf("explicitly-empty property without a default must resolve to \"\", got %q", got)
	}
	// (a) Non-empty property ignores the default.
	got, err = ar.interpolateVersion("${v:-2.0}", depPom, nil)
	if err != nil {
		t.Fatalf("interpolateVersion non-empty+default: %v", err)
	}
	if got != "1.5" {
		t.Fatalf("non-empty property must keep its value, got %q", got)
	}

	// (b) env.* resolves; unset + default -> default; unset without
	// a default still errors.
	t.Setenv("AIXFY_FP25_VERSION", "3.1")
	got, err = ar.interpolateVersion("${env.AIXFY_FP25_VERSION}", depPom, nil)
	if err != nil {
		t.Fatalf("interpolateVersion env: %v", err)
	}
	if got != "3.1" {
		t.Fatalf("env property must resolve, got %q", got)
	}
	t.Setenv("AIXFY_FP25_EMPTY", "")
	got, err = ar.interpolateVersion("${env.AIXFY_FP25_EMPTY:-2.0}", depPom, nil)
	if err != nil {
		t.Fatalf("interpolateVersion empty env+default: %v", err)
	}
	if got != "2.0" {
		t.Fatalf("set-but-empty env var with a default must resolve to the default, got %q", got)
	}
	got, err = ar.interpolateVersion("${env.AIXFY_FP25_MISSING:-2.0}", depPom, nil)
	if err != nil {
		t.Fatalf("interpolateVersion missing env+default: %v", err)
	}
	if got != "2.0" {
		t.Fatalf("unset env var with a default must resolve to the default, got %q", got)
	}
	if _, err = ar.interpolateVersion("${env.AIXFY_FP25_MISSING}", depPom, nil); err == nil {
		t.Fatalf("unset env var without a default must error")
	}

	// (c) System properties resolve — os.name is always non-empty
	// on every platform; java.version resolves whenever the JDK
	// probe finds one (it does in this environment).
	got, err = ar.interpolateVersion("${os.name}", depPom, nil)
	if err != nil {
		t.Fatalf("interpolateVersion os.name: %v", err)
	}
	if got == "" {
		t.Fatalf("os.name must resolve to a non-empty value")
	}
	if want := NewJavaSystemProperties().GetProperty("os.name"); got != want {
		t.Fatalf("os.name: got %q, want %q", got, want)
	}
	if want := NewJavaSystemProperties().GetProperty("java.version"); want != "" {
		got, err = ar.interpolateVersion("${java.version}", depPom, nil)
		if err != nil {
			t.Fatalf("interpolateVersion java.version: %v", err)
		}
		if got != want {
			t.Fatalf("java.version: got %q, want %q", got, want)
		}
	}
}

// TestInterpolateVersionNearestParentWins pins the D-P1-1 fix:
// parentsOfDepPom is nearest-first, so a farthest-ancestor-wins
// iteration inverted Maven's nearest-definition-wins rule.
func TestInterpolateVersionNearestParentWins(t *testing.T) {
	ar := &ArtifactResolver{}
	depPom := &Pom{Properties: map[string]string{}}
	parents := []Pom{
		{Properties: map[string]string{"v": "near"}},
		{Properties: map[string]string{"v": "far"}},
	}
	got, err := ar.interpolateVersion("${v}", depPom, parents)
	if err != nil {
		t.Fatalf("interpolateVersion: %v", err)
	}
	if got != "near" {
		t.Fatalf("nearest parent must win: got %q, want %q", got, "near")
	}
	// The dependent POM's own property beats every parent.
	depPom.Properties["v"] = "own"
	got, err = ar.interpolateVersion("${v}", depPom, parents)
	if err != nil {
		t.Fatalf("interpolateVersion: %v", err)
	}
	if got != "own" {
		t.Fatalf("dependent POM must win: got %q, want %q", got, "own")
	}
}

// TestResolveCoordVersionMatchesType pins the D-P1-4 fix:
// dependencyManagement matches on group:artifact:type:classifier,
// so an aar-managed version must not leak into a jar dependency.
func TestResolveCoordVersionMatchesType(t *testing.T) {
	ar := &ArtifactResolver{
		repos:           nil,
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	depPom := &Pom{
		DependencyManagement: []Dependency{
			{GroupID: "g", ArtifactID: "a", Type: "aar", Version: "2.0"},
			{GroupID: "g", ArtifactID: "a", Type: "jar", Version: "1.0"},
		},
	}
	got, err := ar.resolveCoordVersion("g:a:aar:", depPom, nil)
	if err != nil {
		t.Fatalf("resolveCoordVersion (aar): %v", err)
	}
	if got != "2.0" {
		t.Fatalf("aar coord must take the aar-managed version: got %q, want %q", got, "2.0")
	}
	got, err = ar.resolveCoordVersion("g:a:", depPom, nil)
	if err != nil {
		t.Fatalf("resolveCoordVersion (jar): %v", err)
	}
	if got != "1.0" {
		t.Fatalf("jar coord must take the jar-managed version: got %q, want %q", got, "1.0")
	}
}

// TestPropertyMatchesIgnoresPomProperties pins the D-P1-3 fix:
// Maven's <property> activation never consults the POM's own
// <properties> — only user/system properties.
func TestPropertyMatchesIgnoresPomProperties(t *testing.T) {
	pom := &Pom{Properties: map[string]string{"my.flag": "yes"}}
	if propertyMatches(&ProfileProperty{Name: "my.flag"}, pom) {
		t.Fatalf("a property defined only in the POM's <properties> must not activate the profile")
	}
	// An environment variable of the same name DOES activate it.
	t.Setenv("my.flag", "yes")
	if !propertyMatches(&ProfileProperty{Name: "my.flag", Value: "yes"}, pom) {
		t.Fatalf("an environment property with the matching value must activate the profile")
	}
	if propertyMatches(&ProfileProperty{Name: "my.flag", Value: "no"}, pom) {
		t.Fatalf("an environment property with a different value must not activate the profile")
	}
}
