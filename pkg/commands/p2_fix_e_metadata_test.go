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

// FIMP-11: appendToMetadataArrays must write components.json
// atomically (temp file + rename), like the other metadata writers
// since C-P2-26. A plain os.WriteFile truncates in place, so a kill
// mid-write leaves torn JSON; replaceFileAtomic swaps in a complete
// file instead. The identity is captured with File.Stat() on a
// handle opened BEFORE the write — NOT with os.Stat(): on Windows
// Go loads the file ID lazily by path, so an os.Stat FileInfo from
// before the rename resolves to the NEW file's ID afterwards and
// os.SameFile always says "same". The handle is closed right
// after the Stat, so it never blocks the rename (Go opens files
// on Windows without FILE_SHARE_DELETE).
func TestFixE_MetadataWriteIsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "components.json")
	if err := os.WriteFile(path, []byte(`[{"name":"Comp","assets":["a.png"]}]`), 0644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := f.Stat()
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := appendToMetadataArrays(path, "assets", []string{"b.png"}); err != nil {
		t.Fatalf("appendToMetadataArrays: %v", err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Fatalf("components.json was truncated in place — the write must replace the file atomically")
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "b.png") {
		t.Fatalf("appended asset missing from components.json:\n%s", out)
	}
}
