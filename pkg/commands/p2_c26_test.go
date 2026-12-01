package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// C-P2-26: replaceFileAtomic used to force 0644 on every write, so a
// file that already had another mode came back changed — and the
// sibling atomic-write sites never chmodded at all, leaving the
// mktemp 0600 on the renamed file.
func TestP2C26_ReplaceFileAtomicPreservesMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "components.json")
	if err := os.WriteFile(path, []byte("{}"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := replaceFileAtomic(path, []byte(`{"x":1}`)); err != nil {
		t.Fatalf("replaceFileAtomic: %v", err)
	}
	// Windows has no Unix permission bits: a file's mode always
	// reads back 0666 there, so the mode assertions only run on
	// Unix. The content checks below run everywhere.
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0640 {
			t.Fatalf("replaced file mode = %v, want 0640", st.Mode())
		}
	}
	if data, _ := os.ReadFile(path); string(data) != `{"x":1}` {
		t.Fatalf("content = %q", data)
	}
	// A new file gets the 0644 default, not the mktemp 0600.
	fresh := filepath.Join(dir, "fresh.json")
	if err := replaceFileAtomic(fresh, []byte("{}")); err != nil {
		t.Fatalf("replaceFileAtomic (new): %v", err)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(fresh); err != nil || st.Mode().Perm() != 0644 {
			t.Fatalf("new file mode = %v, want 0644", st.Mode())
		}
	}
}
