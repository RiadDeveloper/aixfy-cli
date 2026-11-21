package commands

// P2 fix-E repro test (2026-11-21, T4 metadata):
// appendToMetadataArrays silently overwrote a non-array field with
// the new array, losing the old value.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFixE_MetadataNonArrayField(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "components.json")
	// "assets" is a string here, not an array — appending must fail,
	// not silently replace it with an array.
	if err := os.WriteFile(path, []byte(`[{"name":"Comp","assets":"logo.png"}]`), 0644); err != nil {
		t.Fatal(err)
	}
	err := appendToMetadataArrays(path, "assets", []string{"other.png"})
	if err == nil {
		t.Fatalf("appending to a non-array field must fail loudly, not silently overwrite it")
	}
	after, _ := os.ReadFile(path)
	if !strings.Contains(string(after), `"assets":"logo.png"`) && !strings.Contains(string(after), `"assets": "logo.png"`) {
		t.Fatalf("the file must be left untouched on error:\n%s", after)
	}
}
