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
	if removed != 3 {
		t.Fatalf("dry-run removed = %d, want 3 (lib 1.0.0 jar+pom, other 0.9.0 jar)", removed)
	}
	if freed <= 0 {
		t.Fatalf("dry-run freed = %d, want > 0", freed)
	}
	if kept != 6 {
		t.Fatalf("dry-run kept = %d, want 6 (lib 2.0.0 jar+pom, metadata, other 1.0.0, snapshot, weird)", kept)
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
	if removed != 3 {
		t.Fatalf("removed = %d, want 3", removed)
	}
	if kept != 4 {
		t.Fatalf("kept = %d, want 4 (lib 2.0.0 jar, metadata, other 1.0.0 jar, weird)", kept)
	}
	for _, gone := range []string{
		"com/example/lib/1.0.0/lib-1.0.0.jar",
		"com/example/lib/1.0.0/lib-1.0.0.pom",
		"com/example/other/0.9.0/other-0.9.0.jar",
	} {
		if _, err := os.Stat(filepath.Join(store, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s still exists after clean", gone)
		}
	}
	for _, stay := range []string{
		"com/example/lib/2.0.0/lib-2.0.0.jar",
		"com/example/lib/maven-metadata.xml",
		"com/example/other/1.0.0/other-1.0.0.jar",
		"com/example/weird/notaversion/weird-file.txt",
	} {
		if _, err := os.Stat(filepath.Join(store, stay)); err != nil {
			t.Fatalf("%s was removed, want it kept: %v", stay, err)
		}
	}
	// Empty version directories are removed, the artifact dir stays.
	if _, err := os.Stat(filepath.Join(store, "com/example/lib/1.0.0")); !os.IsNotExist(err) {
		t.Fatal("empty 1.0.0 dir still exists after clean")
	}
	if _, err := os.Stat(filepath.Join(store, "com/example/other/0.9.0")); !os.IsNotExist(err) {
		t.Fatal("empty 0.9.0 dir still exists after clean")
	}
	if _, err := os.Stat(filepath.Join(store, "com/example/lib")); err != nil {
		t.Fatal("artifact dir was removed, want it kept")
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
