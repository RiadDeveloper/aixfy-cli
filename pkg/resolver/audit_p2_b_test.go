package resolver

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// Round-3 P2 (Auditor B) regression tests.

// B1: an explicitly empty <relativePath/> must NOT fall back to the
// filesystem ../pom.xml — the parent must come from the repository.
func TestP2B1_EmptyRelativePathSkipsFilesystem(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	// A filesystem parent next to the child, with a WRONG property.
	if err := os.MkdirAll(filepath.Join(dir, "com", "example", "app"), 0755); err != nil {
		t.Fatal(err)
	}
	fsParent := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version><properties><lib.ver>9.9.9</lib.ver></properties></project>`
	if err := os.WriteFile(filepath.Join(dir, "com", "example", "app", "pom.xml"), []byte(fsParent), 0644); err != nil {
		t.Fatal(err)
	}
	// The repository parent, with the right property.
	writeFixPom(t, local, "com.example:parent:1.0", `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version><properties><lib.ver>1.5.0</lib.ver></properties></project>`)
	childPom := `<project><modelVersion>4.0.0</modelVersion><artifactId>app</artifactId><parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>1.0</version><relativePath></relativePath></parent><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>${lib.ver}</version></dependency></dependencies></project>`
	writeFixPom(t, local, "com.example:app:1.0", childPom)
	writeFixPom(t, local, "com.example:lib:1.5.0", pomDoc("com.example", "lib", "1.5.0", ""))
	writeFixPom(t, local, "com.example:lib:9.9.9", pomDoc("com.example", "lib", "9.9.9", ""))
	ar := &ArtifactResolver{repos: nil, localRepo: local, alreadyResolved: make(map[string]bool)}
	arts, err := ar.ResolveArtifact("com.example:app:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	for _, a := range arts {
		if a.Coordinate == "com.example:lib:9.9.9" {
			t.Fatalf("empty relativePath must not use the filesystem parent, got %+v", arts)
		}
	}
	if len(arts) != 2 || arts[1].Coordinate != "com.example:lib:1.5.0" {
		t.Fatalf("expected app + lib:1.5.0 from the repository parent, got %+v", arts)
	}
}

// B2 (updated 2026-11-21, T5 3h): a profile gated on <os><version>
// used to be skipped with a warning that documented the limitation
// (OS-version detection was not implemented). The version is now
// detected (uname -r / sw_vers / RtlGetVersion), so the profile is
// evaluated on its merits: a non-matching version is plain inactive
// with no warning, and the live version activates. The warning now
// fires only when the version cannot be detected at all.
func TestP2B2_OSVersionProfileWarnsLimitation(t *testing.T) {
	pom := &Pom{GroupID: "g", ArtifactID: "a"}
	ok, why := profileActive(&ProfileActivation{OS: &ProfileOS{Version: "99.99"}}, pom, "")
	if ok || why != "" {
		t.Fatalf("a non-matching OS version must be plain inactive (no warning), got ok=%v why=%q", ok, why)
	}
	if v := mavenOSVersion(); v != "" {
		ok, why := profileActive(&ProfileActivation{OS: &ProfileOS{Version: v}}, pom, "")
		if !ok {
			t.Fatalf("the live OS version %q must activate its profile, got ok=%v why=%q", v, ok, why)
		}
	}
}

// B3: PomInterpolator already resolves nested ${a${b}} (P1 brace-counting
// scanner) — verify, and do not regress it.
func TestP2B3_InterpolatorNestedPlaceholder(t *testing.T) {
	pi := NewPomInterpolator()
	pom := &Pom{Properties: PropertyMap{"b": "foo", "afoo": "bar"}}
	got := pi.interpolateValue("${a${b}}", pi.buildPropertyMap(pom, nil, nil), &ProjectContext{Pom: pom})
	if got != "bar" {
		t.Fatalf("nested placeholder ${a${b}} must resolve to bar, got %q", got)
	}
}

// B4: Dependency.ConflictKey and ArtifactCoordinate.ConflictKey agree:
// g:a:type[:classifier]. (The audit's type-ignoring option was not
// taken: Maven matches dependencyManagement by g:a:type:classifier,
// and the pinned management-applier test requires an aar management
// entry not to apply to a jar dependency — so the unified definition
// is the type-inclusive one, the audit's stated alternative.)
func TestP2B4_ConflictKeyIgnoresType(t *testing.T) {
	jar := &Dependency{GroupID: "g", ArtifactID: "a", Type: "jar"}
	aar := &Dependency{GroupID: "g", ArtifactID: "a", Type: "aar"}
	if jar.ConflictKey() == aar.ConflictKey() {
		t.Fatalf("jar/aar ConflictKey must differ, both got %q", jar.ConflictKey())
	}
	coord, err := ParseArtifactCoordinate("g:a:aar:1.0")
	if err != nil {
		t.Fatal(err)
	}
	if coord.ConflictKey() != aar.ConflictKey() {
		t.Fatalf("coordinate ConflictKey %q must equal dependency ConflictKey %q", coord.ConflictKey(), aar.ConflictKey())
	}
	cls := &Dependency{GroupID: "g", ArtifactID: "a", Type: "jar", Classifier: "sources"}
	if cls.ConflictKey() != "g:a:jar:sources" {
		t.Fatalf("classifier ConflictKey must be g:a:jar:sources, got %q", cls.ConflictKey())
	}
}

// B5: an unparseable version range is an error, not a literal version.
func TestP2B5_UnparseableRangeErrors(t *testing.T) {
	ar := &ArtifactResolver{localRepo: NewLocalRepository(t.TempDir(), "local")}
	if _, err := ar.resolveCoordVersion("g:a:[1.0,2.0", nil, nil); err == nil {
		t.Fatalf("unparseable range [1.0,2.0 must return an error")
	}
}

// B6: HTTP 408 is retried like 429/5xx.
func TestP2B6_FetchRawRetries408ThenSucceeds(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusRequestTimeout)
			return
		}
		w.Write([]byte("pom-bytes"))
	}))
	defer srv.Close()
	remote := NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))
	res, err := remote.FetchRaw("com/example/lib/1.0/lib-1.0.pom")
	if err != nil {
		t.Fatalf("408 then 200 must succeed, got err=%v", err)
	}
	if res == nil || string(res.Content) != "pom-bytes" || hits.Load() != 2 {
		t.Fatalf("expected pom-bytes after 2 requests, got res=%v hits=%d", res, hits.Load())
	}
}

// B16: a POM declaring ISO-8859-1 with non-ASCII bytes parses (transcoded).
func TestP2B16_NonUTF8PomParses(t *testing.T) {
	// "caf\xe9" is café in ISO-8859-1; invalid UTF-8, so the old
	// pass-through CharsetReader failed to parse it.
	data := []byte("<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><project><modelVersion>4.0.0</modelVersion><groupId>g</groupId><artifactId>a</artifactId><version>1.0</version><description>caf\xe9</description></project>")
	pom, err := ParsePom(data)
	if err != nil {
		t.Fatalf("ISO-8859-1 POM must parse: %v", err)
	}
	if pom.Description != "café" {
		t.Fatalf("description must transcode to café, got %q", pom.Description)
	}
}

// B17: coordinates with path traversal are rejected; classifiers with
// "-" and "+" stay allowed.
func TestP2B17_CoordinateTraversalRejected(t *testing.T) {
	for _, bad := range []string{
		"com.example:../etc:1.0",
		"com/example:lib:1.0",
		"com.example:lib:..\\1.0",
		"g:a:1.0/../../x",
	} {
		if _, err := ParseArtifactCoordinate(bad); err == nil {
			t.Fatalf("coordinate %q must be rejected", bad)
		}
	}
	for _, good := range []string{
		"g:a:1.0",
		"g:a:jar:sources:1.0",
		"g:a:jar:my-classifier+1:1.0",
	} {
		if _, err := ParseArtifactCoordinate(good); err != nil {
			t.Fatalf("coordinate %q must parse: %v", good, err)
		}
	}
}
