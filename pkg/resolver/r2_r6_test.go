package resolver

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// R2-R6: LocalRepository.Save and CacheBox.saveWithMerge wrote via
// temp+rename with no fsync: a crash after the rename could leave a
// zero-length (or stale) file behind even though the write
// "succeeded" — the same class FIMP-22/D-P2-38 fixed for the
// build-state record and the atomic file copies. Both paths now
// tmp.Sync() before the rename and sync the directory after it.
// Durability itself is not observable from inside the process, so
// these tests pin the observable contract (content, mode, no temp
// litter); the fix was verified with strace — pre-fix zero fsync
// syscalls on either path, post-fix an fsync of the temp file
// before the rename plus a directory fsync after it.

func TestLocalRepositorySaveContentAndMode(t *testing.T) {
	dir := t.TempDir()
	local := NewLocalRepository(dir, "local")
	content := []byte("test content for fsync check")
	saved, err := local.Save("org/example/lib/1.0/lib-1.0.pom", content)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := os.ReadFile(saved)
	if err != nil {
		t.Fatalf("read saved file: %v", err)
	}
	if string(got) != string(content) {
		t.Fatalf("saved content = %q, want %q", got, content)
	}
	fi, err := os.Stat(saved)
	if err != nil {
		t.Fatalf("stat saved file: %v", err)
	}
	// Windows has no Unix permission bits: a file's mode always
	// reads back 0666 there, so the mode assertion only runs on
	// Unix. The content and no-litter checks run everywhere.
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0644 {
		t.Fatalf("saved file mode = %o, want 0644", fi.Mode().Perm())
	}
	// No temp litter: the .aixfy-save-* file must have been renamed
	// away, not left behind.
	entries, err := os.ReadDir(filepath.Join(dir, "org", "example", "lib", "1.0"))
	if err != nil {
		t.Fatalf("read saved dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("saved dir has %d entries, want exactly the saved file: %v", len(entries), entries)
	}
	// Overwrite keeps the content correct too.
	if _, err := local.Save("org/example/lib/1.0/lib-1.0.pom", []byte("v2")); err != nil {
		t.Fatalf("Save overwrite: %v", err)
	}
	got, err = os.ReadFile(saved)
	if err != nil {
		t.Fatalf("read overwritten file: %v", err)
	}
	if string(got) != "v2" {
		t.Fatalf("overwritten content = %q, want %q", got, "v2")
	}
}

func TestCacheBoxSaveContentAndNoTempLitter(t *testing.T) {
	dir := t.TempDir()
	box, err := OpenCacheBox(dir, "test")
	if err != nil {
		t.Fatalf("OpenCacheBox: %v", err)
	}
	if err := box.Put("org.example:lib:1.0", Artifact{Coordinate: "org.example:lib:1.0", Scope: ScopeCompile}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := box.Get("org.example:lib:1.0")
	if err != nil || got == nil {
		t.Fatalf("Get after Put: %v / %v", err, got)
	}
	// Re-open from disk: the Put must have survived a fresh handle.
	box2, err := OpenCacheBox(dir, "test")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, err = box2.Get("org.example:lib:1.0")
	if err != nil || got == nil {
		t.Fatalf("Get after reopen: %v / %v", err, got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read box dir: %v", err)
	}
	for _, e := range entries {
		if len(e.Name()) > len(".aixfy-save-") && e.Name()[:len(".aixfy-save-")] == ".aixfy-save-" {
			t.Fatalf("temp file left behind in box dir: %s", e.Name())
		}
	}
}
