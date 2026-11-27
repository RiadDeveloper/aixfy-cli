package resolver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// D-P2-20: a snapshot timestamp without a buildNumber produced a
// trailing-dash filename (lib-1.0-20261120.120000-.jar) — a file no
// repository ever publishes, so the fetch 404s. Maven's timestamped
// snapshot is base-timestamp when there is no buildNumber; the dash
// (and the number) only appear together with one.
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
