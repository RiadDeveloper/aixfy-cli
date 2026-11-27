package docs

import (
	"os"
	"path/filepath"
	"testing"
)

// C-P2-26: writeFileAtomic used to force 0644 on every write, so a
// documentation file that already had another mode came back
// changed.
func TestP2C26_WriteFileAtomicPreservesMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "documentation.md")
	if err := os.WriteFile(path, []byte("old"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(path, []byte("new")); err != nil {
		t.Fatalf("writeFileAtomic: %v", err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0640 {
		t.Fatalf("replaced file mode = %v, want 0640", st.Mode())
	}
	if data, _ := os.ReadFile(path); string(data) != "new" {
		t.Fatalf("content = %q", data)
	}
}
