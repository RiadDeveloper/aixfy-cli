package resolver

import (
	"os"
	"path/filepath"
	"testing"
)

// R2-R1: snapshot metadata values flow unsanitized into file paths —
// a malicious repository's maven-metadata.xml could make the
// resolver write outside the local store (LocalRepository.Save joins
// the snapshot path under the store).
func TestR2R1_SnapshotMetadataTraversalRejected(t *testing.T) {
	coord, err := ParseArtifactCoordinate("com.example:lib:1.0-SNAPSHOT")
	if err != nil {
		t.Fatal(err)
	}
	malicious := []MetadataSnapshot{
		{SnapshotVersions: []SnapshotVersionXml{{Extension: "jar", Value: "1.0-20260101.120000-1/../../evil"}}},
		{SnapshotVersions: []SnapshotVersionXml{{Extension: "jar", Value: "..\\..\\evil"}}},
		{Timestamp: "../../evil", BuildNumber: "1"},
		{Timestamp: "20260101.120000", BuildNumber: "1/../../evil"},
		{Timestamp: "20260101.120000", BuildNumber: ".."},
	}
	for i, meta := range malicious {
		if p, ok := snapshotPathFromMetadata(coord, "jar", &meta); ok {
			t.Errorf("case %d: malicious metadata produced path %q, want rejected", i, p)
		}
	}
	// A legitimate timestamped snapshot still resolves.
	legit := &MetadataSnapshot{
		SnapshotVersions: []SnapshotVersionXml{{Extension: "jar", Value: "1.0-20260101.120000-1"}},
	}
	p, ok := snapshotPathFromMetadata(coord, "jar", legit)
	if !ok {
		t.Fatal("legitimate snapshot metadata must resolve")
	}
	want := "com/example/lib/1.0-SNAPSHOT/lib-1.0-20260101.120000-1.jar"
	if p != want {
		t.Fatalf("legitimate snapshot path = %q, want %q", p, want)
	}
	legitTs := &MetadataSnapshot{Timestamp: "20260101.120000", BuildNumber: "3"}
	p, ok = snapshotPathFromMetadata(coord, "jar", legitTs)
	if !ok {
		t.Fatal("legitimate timestamp/buildNumber metadata must resolve")
	}
	want = "com/example/lib/1.0-SNAPSHOT/lib-1.0-20260101.120000-3.jar"
	if p != want {
		t.Fatalf("timestamp snapshot path = %q, want %q", p, want)
	}
}

// Defense in depth for the same class: LocalRepository.Save must
// refuse any path that escapes the store, whatever caller built it.
func TestR2R1_LocalRepositorySaveRefusesEscape(t *testing.T) {
	root := t.TempDir()
	local := NewLocalRepository(filepath.Join(root, "store"), "local")
	if _, err := local.Save("../escape.txt", []byte("pwned")); err == nil {
		t.Fatal("Save with a .. path must fail")
	}
	if _, err := os.Stat(filepath.Join(root, "escape.txt")); !os.IsNotExist(err) {
		t.Fatal("Save with a .. path must not write outside the store")
	}
	if _, err := local.Save("com/example/lib/1.0/lib-1.0.jar", []byte("ok")); err != nil {
		t.Fatalf("Save with a legitimate relative path must succeed: %v", err)
	}
}
