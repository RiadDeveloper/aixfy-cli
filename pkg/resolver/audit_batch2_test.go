package resolver

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Repro (D17): "1" and "1.0" are distinct published versions, but
// canonical("1") == canonical("1.0") == "1" (correct Maven semantics —
// the two versions compare equal). CompositeRepository.ListVersions
// used to dedup on the canonical form, so one of the two was silently
// lost from deps outdated / range resolution. The dedup key must be
// the original spelling, so both survive.
func TestAuditCanonicalDedupOneVsOneZero(t *testing.T) {
	v1 := ParseMavenVersion("1")
	v10 := ParseMavenVersion("1.0")
	t.Logf("canonical(1)=%q canonical(1.0)=%q (equal by design)", v1.Canonical, v10.Canonical)

	comp := NewCompositeRepository([]Repository{
		&fakeRepo{versions: map[string][]string{
			"com.example:demo": {"1", "1.0"},
		}},
	}, "test")
	versions, err := comp.ListVersions("com.example", "demo")
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("BUG: ListVersions returned %d versions, want 2 (\"1\" and \"1.0\"): %v", len(versions), versions)
	}
	seen := map[string]bool{}
	for _, v := range versions {
		seen[v.Original] = true
	}
	if !seen["1"] || !seen["1.0"] {
		t.Fatalf("BUG: ListVersions lost a version: %v", versions)
	}
}

// The same spelling from two repos must still dedup to one entry.
func TestAuditListVersionsDedupsIdenticalSpelling(t *testing.T) {
	comp := NewCompositeRepository([]Repository{
		&fakeRepo{versions: map[string][]string{"com.example:demo": {"1.0", "2.0"}}},
		&fakeRepo{versions: map[string][]string{"com.example:demo": {"1.0", "2.0"}}},
	}, "test")
	versions, err := comp.ListVersions("com.example", "demo")
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("ListVersions returned %d versions, want 2: %v", len(versions), versions)
	}
}

// End to end over real HTTP: a remote repo publishing both "1" and
// "1.0" in its maven-metadata.xml must yield both from the composite
// ListVersions — the same path `deps outdated` uses.
func TestAuditListVersionsKeepsOneAndOneZeroOverHTTP(t *testing.T) {
	const metadata = `<metadata><groupId>com.example</groupId><artifactId>demo</artifactId>` +
		`<versioning><versions><version>1</version><version>1.0</version>` +
		`<version>2.0</version></versions></versioning></metadata>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/com/example/demo/maven-metadata.xml" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(metadata))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	remote := NewRemoteRepository(srv.URL, "test", NewLocalRepository(t.TempDir(), "local"))
	defer remote.Close()
	comp := NewCompositeRepository([]Repository{remote}, "test")
	versions, err := comp.ListVersions("com.example", "demo")
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	if len(versions) != 3 {
		t.Fatalf("BUG: ListVersions returned %d versions, want 3 (\"1\", \"1.0\", \"2.0\"): %v", len(versions), versions)
	}
	seen := map[string]bool{}
	for _, v := range versions {
		seen[v.Original] = true
	}
	if !seen["1"] || !seen["1.0"] || !seen["2.0"] {
		t.Fatalf("BUG: ListVersions lost a version: %v", versions)
	}
}

// A metadata fetch that FAILS (500 after retries) must surface as an
// error, not as an empty list: the empty list used to mean "artifact
// not in this repo", so `deps outdated` reported a present artifact
// as "not found in the repository" after a timeout or rate-limit.
// A genuine 404 still means a miss (empty list, no error).
func TestAuditListVersionsFetchFailureIsAnError(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()
	remote := NewRemoteRepository(failing.URL, "failing", NewLocalRepository(t.TempDir(), "local"))
	defer remote.Close()
	if _, err := remote.ListVersions("com.example", "demo"); err == nil {
		t.Fatal("ListVersions on a failing repo returned no error — a failed fetch must not look like a miss")
	}

	missing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer missing.Close()
	remote2 := NewRemoteRepository(missing.URL, "missing", NewLocalRepository(t.TempDir(), "local"))
	defer remote2.Close()
	versions, err := remote2.ListVersions("com.example", "demo")
	if err != nil {
		t.Fatalf("ListVersions on a 404 repo returned an error: %v", err)
	}
	if len(versions) != 0 {
		t.Fatalf("ListVersions on a 404 repo returned %d versions, want 0", len(versions))
	}
}
