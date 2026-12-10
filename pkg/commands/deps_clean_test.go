package commands

import (
	"os"
	"path/filepath"
	"testing"
)

func writeStoreFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCleanDepStoreDryRun(t *testing.T) {
	store := t.TempDir()
	// Two versions of lib: 1.0.0 is stale, 2.0.0 is newest (kept).
	writeStoreFile(t, filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0.jar"), "old-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0.pom"), "old-pom")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/2.0.0/lib-2.0.0.jar"), "new-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/2.0.0/lib-2.0.0.pom"), "new-pom")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/maven-metadata.xml"), "<metadata/>")
	// other: 1.0.0 is referenced by a box (kept), 0.9.0 is stale.
	writeStoreFile(t, filepath.Join(store, "com/example/other/1.0.0/other-1.0.0.jar"), "kept-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/other/0.9.0/other-0.9.0.jar"), "stale-jar")
	// A snapshot version (only version, so newest) is kept.
	writeStoreFile(t, filepath.Join(store, "org/foo/bar/1.0-SNAPSHOT/bar-1.0-SNAPSHOT.jar"), "snap-jar")
	// A directory that does not look like a version is never touched.
	writeStoreFile(t, filepath.Join(store, "com/example/weird/notaversion/weird-file.txt"), "weird")

	keep := map[string]bool{
		filepath.Join(store, "com/example/other/1.0.0/other-1.0.0.jar"): true,
	}

	removed, freed, kept, err := cleanDepStore(store, keep, true)
	if err != nil {
		t.Fatal(err)
	}
	// NEW-7: the stale lib 1.0.0 POM is kept even though its jar is
	// removed — POMs are the resolution graph and are never deleted.
	if removed != 2 {
		t.Fatalf("dry-run removed = %d, want 2 (lib 1.0.0 jar, other 0.9.0 jar)", removed)
	}
	if freed <= 0 {
		t.Fatalf("dry-run freed = %d, want > 0", freed)
	}
	if kept != 7 {
		t.Fatalf("dry-run kept = %d, want 7 (lib 1.0.0 pom, lib 2.0.0 jar+pom, metadata, other 1.0.0, snapshot, weird)", kept)
	}
	// Dry run deletes nothing.
	if _, err := os.Stat(filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0.jar")); err != nil {
		t.Fatal("dry-run deleted a file")
	}
}

func TestCleanDepStoreReal(t *testing.T) {
	store := t.TempDir()
	writeStoreFile(t, filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0.jar"), "old-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0.pom"), "old-pom")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/2.0.0/lib-2.0.0.jar"), "new-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/maven-metadata.xml"), "<metadata/>")
	writeStoreFile(t, filepath.Join(store, "com/example/other/1.0.0/other-1.0.0.jar"), "new-other-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/other/0.9.0/other-0.9.0.jar"), "stale-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/weird/notaversion/weird-file.txt"), "weird")

	removed, _, kept, err := cleanDepStore(store, map[string]bool{}, false)
	if err != nil {
		t.Fatal(err)
	}
	// NEW-7: the stale lib 1.0.0 POM survives the real run too.
	if removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}
	if kept != 5 {
		t.Fatalf("kept = %d, want 5 (lib 1.0.0 pom, lib 2.0.0 jar, metadata, other 1.0.0 jar, weird)", kept)
	}
	for _, gone := range []string{
		"com/example/lib/1.0.0/lib-1.0.0.jar",
		"com/example/other/0.9.0/other-0.9.0.jar",
	} {
		if _, err := os.Stat(filepath.Join(store, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s still exists after clean", gone)
		}
	}
	for _, stay := range []string{
		"com/example/lib/1.0.0/lib-1.0.0.pom",
		"com/example/lib/2.0.0/lib-2.0.0.jar",
		"com/example/lib/maven-metadata.xml",
		"com/example/other/1.0.0/other-1.0.0.jar",
		"com/example/weird/notaversion/weird-file.txt",
	} {
		if _, err := os.Stat(filepath.Join(store, stay)); err != nil {
			t.Fatalf("%s was removed, want it kept: %v", stay, err)
		}
	}
	// The 1.0.0 dir stays: its POM is still in it, so it is not empty.
	if _, err := os.Stat(filepath.Join(store, "com/example/lib/1.0.0")); err != nil {
		t.Fatal("1.0.0 dir was removed, want it kept (its POM is still there)")
	}
	if _, err := os.Stat(filepath.Join(store, "com/example/other/0.9.0")); !os.IsNotExist(err) {
		t.Fatal("empty 0.9.0 dir still exists after clean")
	}
	if _, err := os.Stat(filepath.Join(store, "com/example/lib")); err != nil {
		t.Fatal("artifact dir was removed, want it kept")
	}
}

// A missing-sources marker is a derived record, not content:
// cleaning the store removes it even from the newest version
// dir, so the next sync re-probes instead of trusting it.
func TestCleanDepStoreRemovesMissingSourcesMarkers(t *testing.T) {
	store := t.TempDir()
	writeStoreFile(t, filepath.Join(store, "com/example/lib/2.0.0/lib-2.0.0.jar"), "new-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/2.0.0/lib-2.0.0-sources.jar.aixfy-missing"), "missing")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0-sources.jar.aixfy-missing"), "missing")

	removed, _, kept, err := cleanDepStore(store, map[string]bool{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("removed = %d, want 2 (both markers)", removed)
	}
	if kept != 1 {
		t.Fatalf("kept = %d, want 1 (the newest jar)", kept)
	}
	for _, gone := range []string{
		"com/example/lib/2.0.0/lib-2.0.0-sources.jar.aixfy-missing",
		"com/example/lib/1.0.0/lib-1.0.0-sources.jar.aixfy-missing",
	} {
		if _, err := os.Stat(filepath.Join(store, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s still exists after clean", gone)
		}
	}
	if _, err := os.Stat(filepath.Join(store, "com/example/lib/2.0.0/lib-2.0.0.jar")); err != nil {
		t.Fatalf("newest jar was removed, want it kept: %v", err)
	}
}

func TestCleanDepStoreKeepsPomsAndSidecars(t *testing.T) {
	store := t.TempDir()
	// NEW-7: a stale version's jar goes, but its POM and the POM's
	// checksum stay — the resolver needs them to re-resolve.
	writeStoreFile(t, filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0.jar"), "old-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0.jar.sha1"), "old-jar-sha1")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0.pom"), "old-pom")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0.pom.sha1"), "old-pom-sha1")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/2.0.0/lib-2.0.0.jar"), "new-jar")
	// A box-referenced jar keeps its own checksum sidecars too.
	keep := map[string]bool{
		filepath.Join(store, "com/example/other/1.0.0/other-1.0.0.jar"): true,
	}
	writeStoreFile(t, filepath.Join(store, "com/example/other/1.0.0/other-1.0.0.jar"), "kept-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/other/1.0.0/other-1.0.0.jar.sha1"), "kept-jar-sha1")
	writeStoreFile(t, filepath.Join(store, "com/example/other/1.0.0/other-1.0.0.jar.md5"), "kept-jar-md5")
	writeStoreFile(t, filepath.Join(store, "com/example/other/1.0.0/other-1.0.0.pom"), "kept-pom")

	removed, _, kept, err := cleanDepStore(store, keep, false)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("removed = %d, want 2 (stale jar + its orphaned .sha1)", removed)
	}
	if kept != 7 {
		t.Fatalf("kept = %d, want 7", kept)
	}
	for _, gone := range []string{
		"com/example/lib/1.0.0/lib-1.0.0.jar",
		"com/example/lib/1.0.0/lib-1.0.0.jar.sha1",
	} {
		if _, err := os.Stat(filepath.Join(store, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s still exists after clean", gone)
		}
	}
	for _, stay := range []string{
		"com/example/lib/1.0.0/lib-1.0.0.pom",
		"com/example/lib/1.0.0/lib-1.0.0.pom.sha1",
		"com/example/lib/2.0.0/lib-2.0.0.jar",
		"com/example/other/1.0.0/other-1.0.0.jar",
		"com/example/other/1.0.0/other-1.0.0.jar.sha1",
		"com/example/other/1.0.0/other-1.0.0.jar.md5",
		"com/example/other/1.0.0/other-1.0.0.pom",
	} {
		if _, err := os.Stat(filepath.Join(store, stay)); err != nil {
			t.Fatalf("%s was removed, want it kept: %v", stay, err)
		}
	}
}

func TestCleanDepStoreEmpty(t *testing.T) {
	store := t.TempDir()
	removed, freed, kept, err := cleanDepStore(store, map[string]bool{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 || freed != 0 || kept != 0 {
		t.Fatalf("empty store: removed=%d freed=%d kept=%d, want all 0", removed, freed, kept)
	}
}

func TestLooksLikeVersion(t *testing.T) {
	if !looksLikeVersion("1.0.0") || !looksLikeVersion("2.4.21") || !looksLikeVersion("1.0-SNAPSHOT") {
		t.Fatal("numeric versions must look like versions")
	}
	if looksLikeVersion("notaversion") || looksLikeVersion("") || looksLikeVersion("v1.0") {
		t.Fatal("non-numeric names must not look like versions")
	}
}
