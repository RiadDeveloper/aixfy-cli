package resolver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// FP2-7: a snapshot must stay resolvable after the remote goes
// away, from the local store. First the metadata itself is cached
// on a successful fetch, so a later offline resolution uses it;
// second, even with no metadata ever cached, a timestamped jar
// sitting in the version directory names the snapshot.
func TestSnapshotOfflineFromCachedMetadata(t *testing.T) {
	meta := `<metadata><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0-SNAPSHOT</version><versioning><snapshot><timestamp>20261128.120000</timestamp><buildNumber>1</buildNumber></snapshot></versioning></metadata>`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "maven-metadata.xml") {
			fmt.Fprint(w, meta)
			return
		}
		http.NotFound(w, r)
	}))
	local := NewLocalRepository(t.TempDir(), "local")
	repo := NewRemoteRepository(server.URL, "test", local)
	coord := ArtifactCoordinate{GroupID: "com.example", ArtifactID: "lib", Version: "1.0-SNAPSHOT", Packaging: "jar"}
	want := "com/example/lib/1.0-SNAPSHOT/lib-1.0-20261128.120000-1.jar"
	got, err := repo.resolveSnapshotPath(coord, "jar")
	if err != nil {
		t.Fatalf("online resolveSnapshotPath failed: %v", err)
	}
	if got != want {
		t.Fatalf("online snapshot path = %q, want %q", got, want)
	}
	// The metadata must have been cached locally (FP2-7: it never
	// was — snapshot metadata bypassed the caching path).
	if cached, err := local.FetchRaw("com/example/lib/1.0-SNAPSHOT/maven-metadata.xml"); err != nil || cached == nil {
		t.Fatalf("snapshot metadata was not cached locally (err %v)", err)
	}
	// Remote goes away: the same path must still resolve, from the
	// cached metadata — no error, no literal -SNAPSHOT fallback.
	server.Close()
	got, err = repo.resolveSnapshotPath(coord, "jar")
	if err != nil {
		t.Fatalf("offline resolveSnapshotPath failed: %v", err)
	}
	if got != want {
		t.Fatalf("offline snapshot path = %q, want %q", got, want)
	}
}

// FP2-7 (no metadata at all): a timestamped jar in the local
// version directory names the snapshot when the remote is down.
func TestSnapshotOfflineFromLocalDirScan(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	server.Close() // remote is down from the start
	local := NewLocalRepository(t.TempDir(), "local")
	// A previous successful sync left the timestamped jar (and a
	// sources jar, which must NOT be mistaken for the artifact).
	dir := "com/example/lib/1.0-SNAPSHOT"
	for _, name := range []string{
		"lib-1.0-20261128.120000-1.jar",
		"lib-1.0-20261128.120000-1-sources.jar",
		"lib-1.0-20261128.120000-1.jar.sha1",
	} {
		if _, err := local.Save(dir+"/"+name, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	repo := NewRemoteRepository(server.URL, "test", local)
	coord := ArtifactCoordinate{GroupID: "com.example", ArtifactID: "lib", Version: "1.0-SNAPSHOT", Packaging: "jar"}
	got, err := repo.resolveSnapshotPath(coord, "jar")
	if err != nil {
		t.Fatalf("offline resolveSnapshotPath from local dir failed: %v", err)
	}
	want := "com/example/lib/1.0-SNAPSHOT/lib-1.0-20261128.120000-1.jar"
	if got != want {
		t.Fatalf("offline snapshot path = %q, want %q", got, want)
	}
}

// FP2-7 (nothing cached): a fetch error with no local fallback
// still fails loudly — it must not silently resolve to the literal
// -SNAPSHOT filename no server serves.
func TestSnapshotOfflineWithNothingCachedStillErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	server.Close()
	local := NewLocalRepository(t.TempDir(), "local")
	repo := NewRemoteRepository(server.URL, "test", local)
	coord := ArtifactCoordinate{GroupID: "com.example", ArtifactID: "lib", Version: "1.0-SNAPSHOT", Packaging: "jar"}
	if _, err := repo.resolveSnapshotPath(coord, "jar"); err == nil {
		t.Fatalf("offline resolveSnapshotPath with nothing cached must fail, got nil error")
	}
}
func TestDP2_20_SnapshotTimestampWithoutBuildNumber(t *testing.T) {
	// Timestamp present, buildNumber absent, no snapshotVersions
	// entry for the jar: the timestamp branch must build the name.
	meta := `<metadata><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0-SNAPSHOT</version><versioning><snapshot><timestamp>20261120.120000</timestamp></snapshot></versioning></metadata>`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "maven-metadata.xml") {
			fmt.Fprint(w, meta)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	local := NewLocalRepository(t.TempDir(), "local")
	repo := NewRemoteRepository(server.URL, "test", local)
	coord := ArtifactCoordinate{GroupID: "com.example", ArtifactID: "lib", Version: "1.0-SNAPSHOT", Packaging: "jar"}
	got, err := repo.resolveSnapshotPath(coord, "jar")
	if err != nil {
		t.Fatalf("resolveSnapshotPath failed: %v", err)
	}
	want := "com/example/lib/1.0-SNAPSHOT/lib-1.0-20261120.120000.jar"
	if got != want {
		t.Fatalf("snapshot path = %q, want %q (no trailing dash without a buildNumber)", got, want)
	}
	// With a buildNumber the dashed form is unchanged (regression).
	meta2 := `<metadata><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0-SNAPSHOT</version><versioning><snapshot><timestamp>20261120.120000</timestamp><buildNumber>3</buildNumber></snapshot></versioning></metadata>`
	server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "maven-metadata.xml") {
			fmt.Fprint(w, meta2)
			return
		}
		http.NotFound(w, r)
	}))
	defer server2.Close()
	repo2 := NewRemoteRepository(server2.URL, "test", local)
	got, err = repo2.resolveSnapshotPath(coord, "jar")
	if err != nil {
		t.Fatalf("resolveSnapshotPath failed: %v", err)
	}
	want = "com/example/lib/1.0-SNAPSHOT/lib-1.0-20261120.120000-3.jar"
	if got != want {
		t.Fatalf("snapshot path with buildNumber = %q, want %q", got, want)
	}
}
