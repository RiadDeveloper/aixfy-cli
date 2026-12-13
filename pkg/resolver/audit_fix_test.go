package resolver

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Folded repros for the audit round-3 resolver fixes.

func writeFixPom(t *testing.T, local *LocalRepository, coord, pom string) {
	t.Helper()
	ac, err := ParseArtifactCoordinate(coord)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := local.Save(ac.PomPath(), []byte(pom)); err != nil {
		t.Fatal(err)
	}
}

// mkFixLocal creates a bare version directory with a pom, as the old
// auditor helper did.
func mkFixLocal(t *testing.T, dir, g, a, v string) {
	t.Helper()
	gp := strings.ReplaceAll(g, ".", "/")
	p := filepath.Join(dir, gp, a, v)
	if err := os.MkdirAll(p, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, a+"-"+v+".pom"), []byte("<project/>"), 0644); err != nil {
		t.Fatal(err)
	}
}

func pomDoc(g, a, v, inner string) string {
	return `<project><modelVersion>4.0.0</modelVersion><groupId>` + g + `</groupId><artifactId>` + a + `</artifactId><version>` + v + `</version><packaging>jar</packaging>` + inner + `</project>`
}

// errRepo is a Repository that always fails, for error-preservation tests.
type errRepo struct{ id string }

func (e *errRepo) ID() string       { return e.id }
func (e *errRepo) Location() string { return "err://" + e.id }
func (e *errRepo) FetchPom(ArtifactCoordinate) (*FetchResult, error) {
	return nil, fmt.Errorf("boom from %s", e.id)
}
func (e *errRepo) FetchArtifact(ArtifactCoordinate, string) (*FetchResult, error) {
	return nil, fmt.Errorf("boom from %s", e.id)
}
func (e *errRepo) ListVersions(string, string) ([]MavenVersion, error) {
	return nil, fmt.Errorf("boom from %s", e.id)
}
func (e *errRepo) FetchRaw(string) (*FetchResult, error) {
	return nil, fmt.Errorf("boom from %s", e.id)
}
func (e *errRepo) Close() error { return nil }

func TestFix_RangeSelectsNewestAcrossAllRepos(t *testing.T) {
	localDir := t.TempDir()
	mkFixLocal(t, localDir, "com.example", "lib", "2.5.0")
	ar := &ArtifactResolver{
		repos: []Repository{
			&fakeRepo{versions: map[string][]string{"com.example:lib": {"2.5.1", "2.5.0"}}},
		},
		localRepo:       NewLocalRepository(localDir, "local"),
		alreadyResolved: make(map[string]bool),
	}
	got, err := ar.resolveCoordVersion("com.example:lib:[2.0,3.0)", nil, nil)
	if err != nil || got != "2.5.1" {
		t.Fatalf("range must pick the newest in range across all repos, got %q err=%v", got, err)
	}
	ar2 := &ArtifactResolver{
		repos: []Repository{
			&fakeRepo{versions: map[string][]string{"com.example:lib": {"2.5.0"}}},
			&fakeRepo{versions: map[string][]string{"com.example:lib": {"2.5.1"}}},
		},
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	got2, _ := ar2.resolveCoordVersion("com.example:lib:[2.0,3.0)", nil, nil)
	if got2 != "2.5.1" {
		t.Fatalf("two remotes 2.5.0 then 2.5.1 must give 2.5.1, got %q", got2)
	}
}

func TestFix_DirectRangeCoordinateResolves(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0", ""))
	os.MkdirAll(filepath.Join(dir, "com", "example", "lib"), 0755)
	os.WriteFile(filepath.Join(dir, "com", "example", "lib", "maven-metadata.xml"), []byte(`<metadata><versioning><versions><version>1.5.0</version></versions></versioning></metadata>`), 0644)
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:lib:[1.0,2.0)", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("direct range coordinate must resolve: %v", err)
	}
	if len(arts) != 1 || arts[0].Coordinate != "com.example:lib:1.5.0" {
		t.Fatalf("expected one artifact com.example:lib:1.5.0, got %+v", arts)
	}
}

func TestFix_MultiRangeSpaceAfterComma(t *testing.T) {
	vr, err := ParseVersionRange("(,1.0], [1.2,)")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if !vr.Contains(ParseMavenVersion("1.5")) || !vr.Contains(ParseMavenVersion("0.9")) || vr.Contains(ParseMavenVersion("1.1")) {
		t.Fatalf("multi-range membership wrong: 1.5=%v 0.9=%v 1.1=%v", vr.Contains(ParseMavenVersion("1.5")), vr.Contains(ParseMavenVersion("0.9")), vr.Contains(ParseMavenVersion("1.1")))
	}
}

func TestFix_IntersectSoftOutsideHardIsEmpty(t *testing.T) {
	soft := SoftRequirement{Version: ParseMavenVersion("1.0")}
	hard, _ := ParseVersionRange("[2.0,3.0)")
	if got := soft.Intersect(hard); got != nil {
		t.Fatalf("soft 1.0 ∩ hard [2.0,3.0) must be nil, got %v", got)
	}
	if got := hard.Intersect(soft); got != nil {
		t.Fatalf("hard [2.0,3.0) ∩ soft 1.0 must be nil, got %v", got)
	}
	multi, _ := ParseVersionRange("(,1.0],[2.0,3.0)")
	if got := multi.Intersect(soft); got == nil {
		t.Fatalf("multi (,1.0],[2.0,3.0) ∩ soft 1.0 must be 1.0 (contained), got nil")
	}
	softOutside := SoftRequirement{Version: ParseMavenVersion("1.5")}
	if got := multi.Intersect(softOutside); got != nil {
		t.Fatalf("multi ∩ soft 1.5 must be nil, got %v", got)
	}
	// Contained soft versions still intersect to the soft version.
	soft2 := SoftRequirement{Version: ParseMavenVersion("2.5")}
	if got := hard.Intersect(soft2); got == nil {
		t.Fatalf("hard [2.0,3.0) ∩ soft 2.5 must be 2.5, got nil")
	}
}

func TestFix_VersionStrFourAndFivePart(t *testing.T) {
	if got := (&Artifact{Coordinate: "g:a:aar:cls:1.0"}).VersionStr(); got != "1.0" {
		t.Fatalf("5-part VersionStr=%q, want 1.0", got)
	}
	if got := (&Artifact{Coordinate: "g:a:jar:1.0"}).VersionStr(); got != "1.0" {
		t.Fatalf("4-part VersionStr=%q, want 1.0", got)
	}
	if got := (&Artifact{Coordinate: "g:a:1.0"}).VersionStr(); got != "1.0" {
		t.Fatalf("3-part VersionStr=%q, want 1.0", got)
	}
}

func TestFix_RelocationFollowed(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0",
		`<distributionManagement><relocation><groupId>com.example</groupId><artifactId>lib2</artifactId><version>1.5.0</version><message>moved</message></relocation></distributionManagement>`))
	writeFixPom(t, local, "com.example:lib2:1.5.0", pomDoc("com.example", "lib2", "1.5.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:lib:1.5.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("relocated artifact must resolve: %v", err)
	}
	// A relocation marker under the requested coordinates edges to
	// the relocated artifact (relocation seed-miss fix): the
	// relocated jar must be second, not first.
	if len(arts) != 2 || arts[0].Coordinate != "com.example:lib:1.5.0" || arts[1].Coordinate != "com.example:lib2:1.5.0" {
		t.Fatalf("expected marker + relocated coordinates, got %+v", arts)
	}
	if !strings.HasSuffix(arts[1].ArtifactFile, filepath.Join("com", "example", "lib2", "1.5.0", "lib2-1.5.0.jar")) {
		t.Fatalf("artifact file must be the relocated jar, got %s", arts[1].ArtifactFile)
	}
}

func TestFix_RelocationLoopFails(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:a:1.0", pomDoc("com.example", "a", "1.0",
		`<distributionManagement><relocation><groupId>com.example</groupId><artifactId>b</artifactId><version>1.0</version></relocation></distributionManagement>`))
	writeFixPom(t, local, "com.example:b:1.0", pomDoc("com.example", "b", "1.0",
		`<distributionManagement><relocation><groupId>com.example</groupId><artifactId>a</artifactId><version>1.0</version></relocation></distributionManagement>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	if _, err := ar.ResolveArtifact("com.example:a:1.0", ScopeCompile, nil); err == nil {
		t.Fatalf("a relocation loop must fail with a clear error")
	}
}

func TestFix_ProfileDepsAppliedWhenJdkKnown(t *testing.T) {
	t.Setenv("JAVA_VERSION", "17")
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0",
		`<profiles><profile><id>jdk17</id><activation><jdk>17</jdk></activation><dependencies><dependency><groupId>com.example</groupId><artifactId>util</artifactId><version>1.0</version></dependency></dependencies></profile></profiles>`))
	writeFixPom(t, local, "com.example:util:1.0", pomDoc("com.example", "util", "1.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:lib:1.5.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	var coords []string
	for _, a := range arts {
		coords = append(coords, a.Coordinate)
	}
	if len(coords) != 2 || coords[1] != "com.example:util:1.0" {
		t.Fatalf("jdk17 profile dependency must be resolved, got %v", coords)
	}
}

func TestFix_ProfileOsActivation(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	// The family that matches this machine, and one that must not:
	// linux is unix-family, darwin is its own mac family (real
	// Maven does NOT count mac as unix), windows is neither unix
	// nor mac. The pom carries one profile per family so the test
	// checks both directions at once on every OS.
	var applies, notApplies string
	switch runtime.GOOS {
	case "darwin":
		applies, notApplies = "mac", "unix"
	case "windows":
		applies, notApplies = "windows", "unix"
	default: // linux and other Unix-likes
		applies, notApplies = "unix", "windows"
	}
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0",
		`<profiles>`+
			`<profile><id>this-os</id><activation><os><family>`+applies+`</family></os></activation><dependencies><dependency><groupId>com.example</groupId><artifactId>util</artifactId><version>1.0</version></dependency></dependencies></profile>`+
			`<profile><id>other-os</id><activation><os><family>`+notApplies+`</family></os></activation><dependencies><dependency><groupId>com.example</groupId><artifactId>other</artifactId><version>1.0</version></dependency></dependencies></profile>`+
			`</profiles>`))
	writeFixPom(t, local, "com.example:util:1.0", pomDoc("com.example", "util", "1.0", ""))
	writeFixPom(t, local, "com.example:other:1.0", pomDoc("com.example", "other", "1.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:lib:1.5.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	var coords []string
	for _, a := range arts {
		coords = append(coords, a.Coordinate)
	}
	if len(coords) != 2 || coords[1] != "com.example:util:1.0" {
		t.Fatalf("only the %q-family profile must apply on %s, got %v", applies, runtime.GOOS, coords)
	}
}

func TestFix_ParentCycleFails(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	child := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>a</artifactId><version>1.0</version><parent><groupId>com.example</groupId><artifactId>b</artifactId><version>1.0</version></parent></project>`
	parent := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>b</artifactId><version>1.0</version><parent><groupId>com.example</groupId><artifactId>a</artifactId><version>1.0</version></parent></project>`
	writeFixPom(t, local, "com.example:a:1.0", child)
	writeFixPom(t, local, "com.example:b:1.0", parent)
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	_, err := ar.ResolveArtifact("com.example:a:1.0", ScopeCompile, nil)
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("a parent cycle must fail with a cycle error, got err=%v", err)
	}
}

// A store-cached remote POM's <relativePath> is never honoured:
// the parent resolves through the repositories like every other
// POM, so a pom.xml planted above the store entry (here carrying
// a different lib.ver) cannot become the trusted parent. The
// repository parent's property wins.
func TestFix_ParentRelativePathIgnoredForStorePom(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	planted := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version><properties><lib.ver>9.9</lib.ver></properties></project>`
	if err := os.MkdirAll(filepath.Join(dir, "com", "example", "app"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "com", "example", "app", "pom.xml"), []byte(planted), 0644); err != nil {
		t.Fatal(err)
	}
	repoParent := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version><properties><lib.ver>1.5.0</lib.ver></properties></project>`
	writeFixPom(t, local, "com.example:parent:1.0", repoParent)
	childPom := `<project><modelVersion>4.0.0</modelVersion><artifactId>app</artifactId><parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version><relativePath>../pom.xml</relativePath></parent><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>${lib.ver}</version></dependency></dependencies></project>`
	writeFixPom(t, local, "com.example:app:1.0", childPom)
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("parent must resolve through the repository: %v", err)
	}
	var coords []string
	for _, a := range arts {
		coords = append(coords, a.Coordinate)
	}
	if len(coords) != 2 || coords[1] != "com.example:lib:1.5.0" {
		t.Fatalf("expected app + lib:1.5.0 (repository parent's property, not the planted relativePath one), got %v", coords)
	}
}

func TestFix_ExclusionsApplied(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:util:1.0", pomDoc("com.example", "util", "1.0", ""))
	writeFixPom(t, local, "com.example:lib:1.0", pomDoc("com.example", "lib", "1.0",
		`<dependencies><dependency><groupId>com.example</groupId><artifactId>util</artifactId><version>1.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version><exclusions><exclusion><groupId>com.example</groupId><artifactId>util</artifactId></exclusion></exclusions></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	for _, a := range arts {
		if a.Coordinate == "com.example:util:1.0" {
			t.Fatalf("excluded util must not be resolved, got %+v", arts)
		}
	}
	if len(arts) != 2 {
		t.Fatalf("expected app + lib only, got %+v", arts)
	}
}

func TestFix_ManagementApplierFillsVersionAndScope(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0", ""))
	// The dependency has no version; dependencyManagement supplies it.
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.5.0</version></dependency></dependencies></dependencyManagement>`+
			`<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	if len(arts) != 2 || arts[1].Coordinate != "com.example:lib:1.5.0" {
		t.Fatalf("managed version must apply, got %+v", arts)
	}
	// Direct unit check of the applier: version/scope defaults fill
	// from management when the management entry matches (Maven matches
	// management by group:artifact:type:classifier, so a differently
	// typed entry does not apply).
	managed := []Dependency{{GroupID: "g", ArtifactID: "a", Version: "2.0", Type: "jar", Scope: ScopeTestMediated, ScopeExplicit: true}}
	deps := []Dependency{{GroupID: "g", ArtifactID: "a", Type: "jar", Scope: ScopeCompileMediated}}
	out := DependencyManagementApplier{}.Apply(deps, managed)
	if out[0].Version != "2.0" || out[0].Type != "jar" || out[0].Scope != ScopeTestMediated {
		t.Fatalf("applier must fill version/scope from management, got %+v", out[0])
	}
	managedAar := []Dependency{{GroupID: "g", ArtifactID: "a", Version: "3.0", Type: "aar", Scope: ScopeTestMediated, ScopeExplicit: true}}
	outAar := DependencyManagementApplier{}.Apply(deps, managedAar)
	if outAar[0].Version != "" {
		t.Fatalf("a differently-typed management entry must not apply, got %+v", outAar[0])
	}
}

func TestFix_UnresolvableBomFails(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "com.example:app:1.0", pomDoc("com.example", "app", "1.0",
		`<dependencyManagement><dependencies><dependency><groupId>com.example</groupId><artifactId>missing-bom</artifactId><version>1.0</version><type>pom</type><scope>import</scope></dependency></dependencies></dependencyManagement>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	_, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err == nil || !strings.Contains(err.Error(), "BOM") {
		t.Fatalf("an unresolvable BOM import must fail with a BOM error, got err=%v", err)
	}
}

func TestFix_EmbeddedInterpolationAndDefaults(t *testing.T) {
	pom := &Pom{GroupID: "com.example", ArtifactID: "app", Version: "1.0",
		Properties: PropertyMap{"rev": "2", "base": "1.0"}}
	ar := &ArtifactResolver{localRepo: NewLocalRepository(t.TempDir(), "local"), alreadyResolved: make(map[string]bool)}
	got, err := ar.resolveCoordVersion("com.example:lib:1.0-${rev}", pom, nil)
	if err != nil || got != "1.0-2" {
		t.Fatalf("embedded ${rev} must resolve to 1.0-2, got %q err=%v", got, err)
	}
	got, err = ar.resolveCoordVersion("com.example:lib:${missing:-9.9}", pom, nil)
	if err != nil || got != "9.9" {
		t.Fatalf("${missing:-default} must resolve to the default, got %q err=%v", got, err)
	}
	got, err = ar.resolveCoordVersion("com.example:lib:${project.version}", pom, nil)
	if err != nil || got != "1.0" {
		t.Fatalf("${project.version} must resolve to 1.0, got %q err=%v", got, err)
	}
	if _, err := ar.resolveCoordVersion("com.example:lib:${nope}", pom, nil); err == nil {
		t.Fatalf("an unresolvable placeholder must still error")
	}
}

func TestFix_PlusVersionResolvesAsRange(t *testing.T) {
	ar := &ArtifactResolver{
		repos:           []Repository{&fakeRepo{versions: map[string][]string{"com.example:lib": {"1.0", "1.5", "2.0"}}}},
		localRepo:       NewLocalRepository(t.TempDir(), "local"),
		alreadyResolved: make(map[string]bool),
	}
	got, err := ar.resolveCoordVersion("com.example:lib:1.+", nil, nil)
	if err != nil || got != "1.5" {
		t.Fatalf("1.+ must resolve to the newest 1.x (1.5), got %q err=%v", got, err)
	}
}

func TestFix_CompositePreservesErrors(t *testing.T) {
	c := NewCompositeRepository([]Repository{&errRepo{id: "r1"}, &errRepo{id: "r2"}}, "test")
	if _, err := c.FetchPom(ArtifactCoordinate{GroupID: "g", ArtifactID: "a", Version: "1"}); err == nil || !strings.Contains(err.Error(), "r1") || !strings.Contains(err.Error(), "r2") {
		t.Fatalf("CompositeRepository must preserve per-repo errors, got err=%v", err)
	}
	if _, err := c.ListVersions("g", "a"); err == nil {
		t.Fatalf("ListVersions with all repos failing must return an error")
	}
}

func TestFix_ChecksumVerification(t *testing.T) {
	content := []byte("jar-bytes-here")
	sum := sha256.Sum256(content)
	goodHex := hex.EncodeToString(sum[:])
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ".sha256"):
			fmt.Fprint(w, goodHex)
		case strings.HasSuffix(r.URL.Path, ".sha1"), strings.HasSuffix(r.URL.Path, ".md5"), strings.HasSuffix(r.URL.Path, ".sha512"):
			http.NotFound(w, r)
		default:
			w.Write(content)
		}
	}))
	defer server.Close()
	local := NewLocalRepository(t.TempDir(), "local")
	remote := NewRemoteRepository(server.URL, "test", local)
	coord := ArtifactCoordinate{GroupID: "com.example", ArtifactID: "lib", Version: "1.0", Packaging: "jar"}
	// Good checksum: fetch succeeds and caches.
	if _, err := remote.FetchArtifact(coord, "jar"); err != nil {
		t.Fatalf("fetch with a good sha256 must succeed: %v", err)
	}
	// Corrupt the cached file, keeping the cached .sha256: the next
	// fetch must detect the mismatch and re-download, not serve the
	// corrupt bytes.
	cachedPath := filepath.Join(local.RepositoryPath, coord.ArtifactFilePath("jar"))
	if err := os.WriteFile(cachedPath, []byte("corrupt"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := remote.FetchArtifact(coord, "jar")
	if err != nil {
		t.Fatalf("re-download after checksum mismatch must succeed: %v", err)
	}
	if string(res.Content) != string(content) {
		t.Fatalf("expected the re-downloaded bytes, got %q", res.Content)
	}
}

func TestFix_LocalSaveIsAtomicAndClean(t *testing.T) {
	local := NewLocalRepository(t.TempDir(), "local")
	if _, err := local.Save("com/example/lib/1.0/lib-1.0.jar", []byte("x")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(local.RepositoryPath, "com", "example", "lib", "1.0"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp.") {
			t.Fatalf("Save must not leave temp files behind, found %s", e.Name())
		}
	}
	box, err := OpenCacheBox(t.TempDir(), "artifacts")
	if err != nil {
		t.Fatal(err)
	}
	if err := box.Put("com.example:lib:1.0", Artifact{Coordinate: "com.example:lib:1.0"}); err != nil {
		t.Fatal(err)
	}
	entries, _ = os.ReadDir(filepath.Dir(box.filepath))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp.") {
			t.Fatalf("CacheBox save must not leave temp files behind, found %s", e.Name())
		}
	}
}

// TestFix_S46_MavenComparableVersionParity — S46, PROVEN with Maven's own
// ComparableVersion (maven-artifact 3.10.0, run here 2026-11-18): the old
// parser said 1.0-a1 > 1.0-alpha-1 and 1.0-alpha1 == 1.0-alpha.1, while
// Maven says 0 and -1. Signs below are Maven's results; where Maven's
// magnitude comes from qualifier string comparison (e.g. -7 for
// "1.a1" vs "1-a-1", "alpha" vs "a"), only the sign is asserted.
func TestFix_S46_MavenComparableVersionParity(t *testing.T) {
	pairs := []struct {
		a, b string
		want int
	}{
		{"1.0-a1", "1.0-alpha-1", 0},
		{"1.0-alpha1", "1.0-alpha.1", -1},
		{"1.0a1", "1.0-a1", 0},
		{"1.0a", "1.0-a", 0},
		{"1.0-1a", "1.0-1-a", 0},
		{"1.0-alpha-1", "1.0-alpha.1", -1},
		{"1.0-rc1", "1.0-rc.1", -1},
		{"1.0-1", "1.0.1", -1},
		{"1.0a1", "1.0a.1", -1},
		{"1.0-1.1", "1.0-1-1", 1},
		{"1.0-b2", "1.0-beta-2", 0},
		{"1.0-m1", "1.0-milestone-1", 0},
		{"1.a1", "1-a-1", -1},
		{"1.a1", "1.a.1", 1},
		{"1.0-SNAPSHOT", "1.0", -1},
		{"1.0-alpha", "1.0-beta", -1},
		{"1.0", "1.0.0", 0},
		{"1.0-sp", "1.0", 1},
		{"1.0-rc1", "1.0", -1},
		{"1.0-foo", "1.0", 1},
		{"1.0-preview", "1.0", 1},
		{"1.0.1", "1.0-alpha", 1},
		{"1.0-alpha", "1.0", -1},
		{"2.0", "10.0", -1},
		{"1.0-a.x1", "1.0-a-x-1", 0},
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
	// Maven-equal versions must also be Equal (same canonical).
	if !ParseMavenVersion("1.0-a1").Equal(ParseMavenVersion("1.0-alpha-1")) {
		t.Errorf("1.0-a1 should Equal 1.0-alpha-1, canonicals %q vs %q",
			ParseMavenVersion("1.0-a1").Canonical, ParseMavenVersion("1.0-alpha-1").Canonical)
	}
	if !ParseMavenVersion("1.0a").Equal(ParseMavenVersion("1.0-a")) {
		t.Errorf("1.0a should Equal 1.0-a, canonicals %q vs %q",
			ParseMavenVersion("1.0a").Canonical, ParseMavenVersion("1.0-a").Canonical)
	}
}

// TestFix_DependencyCycleDetected (round 3, R3-P0-1): a -> b -> a used
// to recurse until the process died with a stack overflow, because
// alreadyResolved is only set after the recursive calls return.
// It must now fail with a clear cycle error.
func TestFix_DependencyCycleDetected(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "g:a:1.0", pomDoc("g", "a", "1.0",
		`<dependencies><dependency><groupId>g</groupId><artifactId>b</artifactId><version>1.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "g:b:1.0", pomDoc("g", "b", "1.0",
		`<dependencies><dependency><groupId>g</groupId><artifactId>a</artifactId><version>1.0</version></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	_, err := ar.ResolveArtifact("g:a:1.0", ScopeCompile, nil)
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cyclic dependencies must fail with a cycle error, got err=%v", err)
	}
}

// TestFix_DependencyCycleSelfReference: a direct self-dependency
// (a -> a) is a cycle too and must fail the same way, not recurse.
func TestFix_DependencyCycleSelfReference(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "g:a:1.0", pomDoc("g", "a", "1.0",
		`<dependencies><dependency><groupId>g</groupId><artifactId>a</artifactId><version>1.0</version></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	_, err := ar.ResolveArtifact("g:a:1.0", ScopeCompile, nil)
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("self-dependency must fail with a cycle error, got err=%v", err)
	}
}

// TestFix_DiamondStillResolves: the cycle guard must not break the
// legitimate diamond (a -> b, a -> c -> b) — b resolves once.
func TestFix_DiamondStillResolves(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	writeFixPom(t, local, "g:a:1.0", pomDoc("g", "a", "1.0",
		`<dependencies><dependency><groupId>g</groupId><artifactId>b</artifactId><version>1.0</version></dependency><dependency><groupId>g</groupId><artifactId>c</artifactId><version>1.0</version></dependency></dependencies>`))
	writeFixPom(t, local, "g:b:1.0", pomDoc("g", "b", "1.0", ``))
	writeFixPom(t, local, "g:c:1.0", pomDoc("g", "c", "1.0",
		`<dependencies><dependency><groupId>g</groupId><artifactId>b</artifactId><version>1.0</version></dependency></dependencies>`))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("g:a:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("diamond must resolve: %v", err)
	}
	seen := map[string]int{}
	for _, a := range arts {
		seen[a.Coordinate]++
	}
	if seen["g:b:1.0"] != 1 || seen["g:c:1.0"] != 1 || seen["g:a:1.0"] != 1 {
		t.Fatalf("diamond must yield a, b, c exactly once each, got %+v", arts)
	}
}
