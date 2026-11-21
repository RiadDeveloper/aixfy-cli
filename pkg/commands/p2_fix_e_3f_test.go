package commands

// P2 fix-E repro test (2026-11-21, T4 aarrename 3f): the repack and
// jar-normalise sorts use sort.Slice, which is NOT stable — two zip
// entries with the same name can come out in a different order, so a
// repacked AAR is not reproducible. The sort must be stable.

import (
	"archive/zip"
	"testing"
)

func TestFixE_SortZipEntriesStable(t *testing.T) {
	// Input found by probing sort.Slice with random name multisets:
	// this exact order makes pdqsort reorder equal names.
	names := []string{"a", "b", "e", "c", "d", "d", "e", "c", "d", "e", "a", "b", "b", "c", "d", "c", "a", "b", "d", "c", "d", "c", "e", "d", "a", "c", "c", "a", "a", "a", "d", "a", "a", "a", "c"}
	entries := make([]*zip.File, len(names))
	// The original index rides in the comment, so stability is
	// checkable after the sort.
	for i, name := range names {
		entries[i] = &zip.File{FileHeader: zip.FileHeader{Name: name, Comment: string(rune('a' + i))}}
	}
	sortZipEntries(entries)
	for i := 1; i < len(entries); i++ {
		if entries[i].Name == entries[i-1].Name && entries[i].Comment < entries[i-1].Comment {
			t.Fatalf("sort must be stable: equal names %q came out in changed order at positions %d/%d", entries[i].Name, i-1, i)
		}
		if entries[i].Name < entries[i-1].Name {
			t.Fatalf("sort must order by name: %q before %q at positions %d/%d", entries[i-1].Name, entries[i].Name, i-1, i)
		}
	}
}
