package resolver

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Round-3 P1 fixes (R3-P1-3/4/5/6/9/10/11), one test per finding.

// P1-3: PomInterpolator must handle ${foo:-default}, the same default
// syntax interpolateVersionPass already supports.
func TestP1_3_InterpolatorDefaultSyntax(t *testing.T) {
	pi := NewPomInterpolator()
	pom := &Pom{GroupID: "g", ArtifactID: "app", Version: "1.0",
		Properties: PropertyMap{"bar": "4.0"},
		Dependencies: []Dependency{
			{GroupID: "g", ArtifactID: "a", Version: "${foo:-2.0}"},
			{GroupID: "g", ArtifactID: "b", Version: "${bar:-2.0}"},
			{GroupID: "g", ArtifactID: "c", Version: "${missing:-${bar}}"},
		}}
	eff := pi.Interpolate(pom, nil, nil, "")
	if eff.Pom.Dependencies[0].Version != "2.0" {
		t.Fatalf("${foo:-2.0} with foo absent must give 2.0, got %q", eff.Pom.Dependencies[0].Version)
	}
	if eff.Pom.Dependencies[1].Version != "4.0" {
		t.Fatalf("${bar:-2.0} with bar=4.0 must give 4.0, got %q", eff.Pom.Dependencies[1].Version)
	}
	if eff.Pom.Dependencies[2].Version != "4.0" {
		t.Fatalf("${missing:-${bar}} must give 4.0, got %q", eff.Pom.Dependencies[2].Version)
	}
	// No default and no property: left unresolved, as before.
	pom2 := &Pom{GroupID: "g", ArtifactID: "app", Version: "1.0",
		Dependencies: []Dependency{{GroupID: "g", ArtifactID: "a", Version: "${nope}"}}}
	if got := pi.Interpolate(pom2, nil, nil, "").Pom.Dependencies[0].Version; got != "${nope}" {
		t.Fatalf("unresolvable ${nope} without a default must stay literal, got %q", got)
	}
}

// P1-4: a POM declaring <version>${revision}</version> must resolve
// under its interpolated version, not the literal placeholder.
func TestP1_4_OwnRevisionInterpolated(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "${revision}",
		`<properties><revision>1.0</revision></properties>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	if len(arts) != 1 || arts[0].Coordinate != "com.example:app:1.0" {
		t.Fatalf("expected one artifact com.example:app:1.0, got %+v", arts)
	}
}

// P1-4 (parent chain): ${revision} defined in the parent POM.
func TestP1_4_RevisionFromParentProperties(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:parent:1.0", pomDoc("com.example", "parent", "1.0",
		`<properties><revision>2.0</revision></properties>`))
	child := `<project><modelVersion>4.0.0</modelVersion><artifactId>app</artifactId><version>${revision}</version><packaging>jar</packaging><parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version></parent></project>`
	writeFixPom(t, local, "com.example:app:2.0", child)
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:2.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	if len(arts) != 1 || arts[0].Coordinate != "com.example:app:2.0" {
		t.Fatalf("expected one artifact com.example:app:2.0, got %+v", arts)
	}
}

// P1-5: snapshot resolution must consult the next repo when the first
// has no snapshot metadata, not take the first repo's fallback path.
func TestP1_5_SnapshotFallsThroughToNextRepo(t *testing.T) {
	meta := `<metadata><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0-SNAPSHOT</version><versioning><snapshot><timestamp>20261120.120000</timestamp><buildNumber>1</buildNumber></snapshot><snapshotVersions><snapshotVersion><extension>jar</extension><value>1.0-20261120.120000-1</value></snapshotVersion></snapshotVersions></versioning></metadata>`
	repoWithMeta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "maven-metadata.xml") {
			fmt.Fprint(w, meta)
			return
		}
		http.NotFound(w, r)
	}))
	defer repoWithMeta.Close()
	repoWithoutMeta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer repoWithoutMeta.Close()

	local := NewLocalRepository(t.TempDir(), "local")
	ar := &ArtifactResolver{
		repos: []Repository{
			NewRemoteRepository(repoWithoutMeta.URL, "empty", local),
			NewRemoteRepository(repoWithMeta.URL, "has-meta", local),
		},
		localRepo:       local,
		alreadyResolved: make(map[string]bool),
	}
	coord := ArtifactCoordinate{GroupID: "com.example", ArtifactID: "lib", Version: "1.0-SNAPSHOT", Packaging: "jar"}
	got, err := ar.resolveSnapshotPath(coord, "jar")
	if err != nil {
		t.Fatalf("resolveSnapshotPath failed: %v", err)
	}
	want := "com/example/lib/1.0-SNAPSHOT/lib-1.0-20261120.120000-1.jar"
	if got != want {
		t.Fatalf("snapshot path must come from the repo that has metadata, got %q want %q", got, want)
	}
	// A repo with no metadata reports the sentinel, not a fallback path.
	empty := NewRemoteRepository(repoWithoutMeta.URL, "empty", local)
	if _, err := empty.resolveSnapshotPath(coord, "jar"); !errors.Is(err, errSnapshotMetadataMissing) {
		t.Fatalf("missing metadata must return errSnapshotMetadataMissing, got err=%v", err)
	}
	// All repos missing metadata: last-resort base path, after all tried.
	ar2 := &ArtifactResolver{
		repos:           []Repository{NewRemoteRepository(repoWithoutMeta.URL, "empty", local)},
		localRepo:       local,
		alreadyResolved: make(map[string]bool),
	}
	got, err = ar2.resolveSnapshotPath(coord, "jar")
	if err != nil || got != "com/example/lib/1.0-SNAPSHOT/lib-1.0-SNAPSHOT.jar" {
		t.Fatalf("all repos missing metadata must fall back to the base path, got %q err=%v", got, err)
	}
}

// P1-6: a checksum fetch that errors (after retries) must fail the
// fetch, not silently accept the artifact unverified. A 404 (no
// checksum published) still succeeds.
func TestP1_6_ChecksumFetchErrorFails(t *testing.T) {
	content := []byte("jar-bytes-here")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ".sha256"):
			http.Error(w, "rate limited", http.StatusTooManyRequests)
		case strings.HasSuffix(r.URL.Path, ".sha512"), strings.HasSuffix(r.URL.Path, ".sha1"), strings.HasSuffix(r.URL.Path, ".md5"):
			http.NotFound(w, r)
		default:
			w.Write(content)
		}
	}))
	defer server.Close()
	local := NewLocalRepository(t.TempDir(), "local")
	remote := NewRemoteRepository(server.URL, "test", local)
	coord := ArtifactCoordinate{GroupID: "com.example", ArtifactID: "lib", Version: "1.0", Packaging: "jar"}
	if _, err := remote.FetchArtifact(coord, "jar"); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("a failing checksum fetch must fail with a checksum error, got err=%v", err)
	}
	// The unverified artifact must not have been cached.
	if res, _ := local.FetchRaw(coord.ArtifactFilePath("jar")); res != nil {
		t.Fatalf("unverified artifact must not be cached")
	}
}

func TestP1_6_NoChecksumPublishedStillSucceeds(t *testing.T) {
	content := []byte("jar-bytes-here")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") || strings.HasSuffix(r.URL.Path, ".sha512") ||
			strings.HasSuffix(r.URL.Path, ".sha1") || strings.HasSuffix(r.URL.Path, ".md5") {
			http.NotFound(w, r)
			return
		}
		w.Write(content)
	}))
	defer server.Close()
	local := NewLocalRepository(t.TempDir(), "local")
	remote := NewRemoteRepository(server.URL, "test", local)
	coord := ArtifactCoordinate{GroupID: "com.example", ArtifactID: "lib", Version: "1.0", Packaging: "jar"}
	if _, err := remote.FetchArtifact(coord, "jar"); err != nil {
		t.Fatalf("no published checksum must still succeed: %v", err)
	}
}

// P1-9: wildcard and classifier exclusions.
func TestP1_9_ExclusionMatching(t *testing.T) {
	cases := []struct {
		ex, coord string
		want      bool
	}{
		{"g:a", "g:a:1.0", true},
		{"g:a", "g:a:jar:1.0", true},
		{"g:a", "g:a:jar:sources:1.0", true},
		{"g:a", "g:b:1.0", false},
		{"*:*", "g:a:1.0", true},
		{"g:*", "g:a:1.0", true},
		{"*:a", "g:a:1.0", true},
		{"g:a:*", "g:a:1.0", true},
		{"g:a:1.0", "g:a:1.0", true},
		{"g:a:2.0", "g:a:1.0", false},
		{"g:a:sources", "g:a:jar:sources:1.0", true},
		{"g:a:sources", "g:a:jar:1.0", false},
		{"g:a:1.0", "g:a:jar:sources:1.0", true},
		{"g:a:jar:sources:1.0", "g:a:jar:sources:1.0", true},
		{"g:a:jar:sources:1.0", "g:a:jar:1.0", false},
		{"g:a:jar:2.0", "g:a:jar:1.0", false},
		{"g:a:sources:1.0", "g:a:jar:sources:1.0", true},
	}
	for _, c := range cases {
		if got := exclusionMatches(c.ex, c.coord); got != c.want {
			t.Errorf("exclusionMatches(%q, %q) = %v, want %v", c.ex, c.coord, got, c.want)
		}
	}
}

// P1-9 (integration): a wildcard exclusion on a dependency edge
// excludes the transitive artifact.
func TestP1_9_WildcardExclusionApplied(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:util:1.0", pomDoc("com.example", "util", "1.0", ""))
	writeFixPom(t, local, "com.example:lib:1.0", pomDoc("com.example", "lib", "1.0",
		`<dependencies><dependency><groupId>com.example</groupId><artifactId>util</artifactId><version>1.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version><exclusions><exclusion><groupId>*</groupId><artifactId>*</artifactId></exclusion></exclusions></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	for _, a := range arts {
		if a.Coordinate == "com.example:util:1.0" {
			t.Fatalf("wildcard-excluded util must not be resolved, got %+v", arts)
		}
	}
	if len(arts) != 2 {
		t.Fatalf("expected app + lib only, got %+v", arts)
	}
}

// P1-10: a "foo-bom" management entry must not supply the version for
// artifact "foo"; matching is exact groupId:artifactId.
func TestP1_10_NoSpuriousBomMatch(t *testing.T) {
	ar := &ArtifactResolver{localRepo: NewLocalRepository(t.TempDir(), "local"), alreadyResolved: make(map[string]bool)}
	// foo-bom listed first: the old first-match-wins code returned 2.0.
	pom := &Pom{GroupID: "g", ArtifactID: "app", Version: "1.0",
		DependencyManagement: []Dependency{
			{GroupID: "g", ArtifactID: "foo-bom", Version: "2.0"},
			{GroupID: "g", ArtifactID: "foo", Version: "1.0"},
		}}
	got, err := ar.resolveCoordVersion("g:foo:", pom, nil)
	if err != nil || got != "1.0" {
		t.Fatalf("managed foo must resolve to 1.0, got %q err=%v", got, err)
	}
	// Only foo-bom managed: foo has no version at all.
	pomOnlyBom := &Pom{GroupID: "g", ArtifactID: "app", Version: "1.0",
		DependencyManagement: []Dependency{
			{GroupID: "g", ArtifactID: "foo-bom", Version: "2.0"},
		}}
	if _, err := ar.resolveCoordVersion("g:foo:", pomOnlyBom, nil); err == nil {
		t.Fatalf("foo with only foo-bom managed must fail to resolve a version")
	}
	// Same rule for the parent chain.
	parent := Pom{GroupID: "g", ArtifactID: "parent", Version: "1.0",
		DependencyManagement: []Dependency{
			{GroupID: "g", ArtifactID: "foo-bom", Version: "2.0"},
			{GroupID: "g", ArtifactID: "foo", Version: "1.0"},
		}}
	got, err = ar.resolveCoordVersion("g:foo:", nil, []Pom{parent})
	if err != nil || got != "1.0" {
		t.Fatalf("parent-managed foo must resolve to 1.0, got %q err=%v", got, err)
	}
}

// P1-11: the same artifact resolved under different exclusion sets
// must not be memoised away — the diamond's second branch still gets
// the artifact the first branch excluded transitively.
func TestP1_11_MemoKeyIncludesExclusions(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "g:y:1.0", pomDoc("g", "y", "1.0", ""))
	writeFixPom(t, local, "g:x:1.0", pomDoc("g", "x", "1.0",
		`<dependencies><dependency><groupId>g</groupId><artifactId>y</artifactId><version>1.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "g:b:1.0", pomDoc("g", "b", "1.0",
		`<dependencies><dependency><groupId>g</groupId><artifactId>x</artifactId><version>1.0</version><exclusions><exclusion><groupId>g</groupId><artifactId>y</artifactId></exclusion></exclusions></dependency></dependencies>`))
	writeFixPom(t, local, "g:c:1.0", pomDoc("g", "c", "1.0",
		`<dependencies><dependency><groupId>g</groupId><artifactId>x</artifactId><version>1.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "g:a:1.0", pomDoc("g", "a", "1.0",
		`<dependencies><dependency><groupId>g</groupId><artifactId>b</artifactId><version>1.0</version></dependency><dependency><groupId>g</groupId><artifactId>c</artifactId><version>1.0</version></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("g:a:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	seen := map[string]bool{}
	for _, a := range arts {
		seen[a.Coordinate] = true
	}
	for _, want := range []string{"g:a:1.0", "g:b:1.0", "g:c:1.0", "g:x:1.0", "g:y:1.0"} {
		if !seen[want] {
			t.Fatalf("expected %s in results (y must survive via branch c), got %+v", want, arts)
		}
	}
}
