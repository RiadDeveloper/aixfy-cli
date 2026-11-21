package resolver

// P2 fix-F repro tests (2026-11-21, T5 7e): CacheBox.save returned
// os.Rename's error directly, leaving the temp file behind. A
// failed save (e.g. the destination became a directory) littered
// the cache dir with orphaned .tmp files on every retry. The temp
// file must be removed when the rename fails.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFixF_CacheBoxSaveRemovesTmpOnRenameFailure(t *testing.T) {
	dir := t.TempDir()
	box, err := OpenCacheBox(dir, "testbox")
	if err != nil {
		t.Fatal(err)
	}
	// Make the rename fail: the destination is an existing
	// directory, so os.Rename(tmp, dir) errors on Linux.
	destDir := filepath.Join(dir, "destdir")
	if err := os.MkdirAll(destDir, 0755); err != nil {
		t.Fatal(err)
	}
	box.filepath = destDir
	if err := box.Put("k", Artifact{Coordinate: "g:a:1.0"}); err == nil {
		t.Fatalf("renaming onto a directory must fail")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		// The lock file is removed by release; only an orphaned
		// .tmp.<pid>.<nanos> file would remain.
		if strings.Contains(e.Name(), ".tmp.") {
			t.Fatalf("orphaned temp file left after failed save: %s", e.Name())
		}
	}
}
