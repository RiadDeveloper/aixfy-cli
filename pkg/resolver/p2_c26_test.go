package resolver

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// C-P2-26: CacheBox.saveWithMerge and LocalRepository.Save wrote via
// a CreateTemp file and renamed it without a chmod, so the renamed
// index / cached artifact ended up 0600 (and a replace never kept
// the mode the file already had).
func TestP2C26_CacheBoxSavePreservesMode(t *testing.T) {
	dir := t.TempDir()
	boxPath := filepath.Join(dir, "box.json")
	// Replace case: the box file already exists with its own mode.
	if err := os.WriteFile(boxPath, []byte("{}"), 0640); err != nil {
		t.Fatal(err)
	}
	box, err := OpenCacheBox(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if err := box.Put("k", Artifact{Coordinate: "g:a:1.0"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	// Windows has no Unix permission bits: a file's mode always
	// reads back 0666 there, so the mode assertions only run on
	// Unix. The Get checks below run everywhere, so the test
	// still proves the save landed on Windows.
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(boxPath); err != nil || st.Mode().Perm() != 0640 {
			t.Fatalf("replaced box mode = %v, want 0640", st.Mode())
		}
	}
	if art, err := box.Get("k"); err != nil || art == nil || art.Coordinate != "g:a:1.0" {
		t.Fatalf("box Get after Put = %+v, err %v", art, err)
	}
	// Create-new case: a fresh box gets the 0644 default, not 0600.
	box2, err := OpenCacheBox(filepath.Join(dir, "fresh"), "box")
	if err != nil {
		t.Fatal(err)
	}
	if err := box2.Put("k", Artifact{Coordinate: "g:a:1.0"}); err != nil {
		t.Fatalf("Put (fresh): %v", err)
	}
	freshPath := filepath.Join(dir, "fresh", "box.json")
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(freshPath); err != nil || st.Mode().Perm() != 0644 {
			t.Fatalf("new box mode = %v, want 0644", st.Mode())
		}
	}
	if art, err := box2.Get("k"); err != nil || art == nil || art.Coordinate != "g:a:1.0" {
		t.Fatalf("fresh box Get after Put = %+v, err %v", art, err)
	}
}

func TestP2C26_LocalRepositorySavePreservesMode(t *testing.T) {
	dir := t.TempDir()
	repo := NewLocalRepository(dir, "test")
	rel := filepath.Join("g", "a", "1.0", "a-1.0.jar")
	full, err := repo.Save(rel, []byte("jar-bytes"))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	// Windows has no Unix permission bits: a file's mode always
	// reads back 0666 there, so the mode assertion only runs on
	// Unix. The content checks run everywhere.
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(full); err != nil || st.Mode().Perm() != 0644 {
			t.Fatalf("new cached file mode = %v, want 0644", st.Mode())
		}
	}
	if data, _ := os.ReadFile(full); string(data) != "jar-bytes" {
		t.Fatalf("new cached content = %q", data)
	}
	// Replace case: an already-cached file keeps its mode.
	if err := os.Chmod(full, 0640); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Save(rel, []byte("jar-bytes-2")); err != nil {
		t.Fatalf("Save (replace): %v", err)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(full); err != nil || st.Mode().Perm() != 0640 {
			t.Fatalf("replaced cached file mode = %v, want 0640", st.Mode())
		}
	}
	if data, _ := os.ReadFile(full); string(data) != "jar-bytes-2" {
		t.Fatalf("content = %q", data)
	}
}
