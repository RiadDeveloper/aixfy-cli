package commands

import "testing"

// mergeSkippedClassEntry: only error_prone_annotations' Modifier
// enum — the one class the old bundled R8 3.3.75 NPE-crashed on
// (drop kept as a safety net after the 8.13.25 upgrade — see
// mergeSkippedClassEntry). The rest of that jar (and every other
// jar) merges, because R8 needs the annotation classes a kept
// Guava class references.
func TestMergeSkippedClassEntry(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"com/google/errorprone/annotations/Modifier.class", true},
		{"com/google/errorprone/annotations/CanIgnoreReturnValue.class", false},
		{"com/google/errorprone/annotations/RequiredModifiers.class", false},
		{"com/google/common/base/Preconditions.class", false},
		{"com/google/common/hash/Hashing$Crc32cMethodHandles.class", false},
		{"META-INF/versions/9/com/google/errorprone/annotations/Modifier.class", false},
	}
	for _, c := range cases {
		if got := mergeSkippedClassEntry(c.name); got != c.want {
			t.Errorf("mergeSkippedClassEntry(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}
