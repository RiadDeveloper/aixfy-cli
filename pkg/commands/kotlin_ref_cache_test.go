package commands

import (
	"os"
	"path/filepath"
	"testing"
)

// The cached/parallel Kotlin-reference scan must answer exactly
// what the serial mergedJarsRefKotlin answers — same jar, same
// first referencing class, same order semantics — including a
// class that merely contains the string "kotlin/" without a
// CONSTANT_Class reference to it (the substring pre-filter must
// not turn that into a hit).
func TestMergedJarsRefKotlinCachedEquivalence(t *testing.T) {
	real, err := os.ReadFile("testdata/kotlin_refs.class")
	if err != nil {
		t.Fatal(err)
	}
	plain := minimalClass(t, []string{"java/lang/Object"}, []int{1}, 2, 2)
	// Mentions kotlin/ in a Utf8 entry but no class reference
	// points at it.
	mentions := minimalClass(t, []string{"java/lang/Object", "kotlin/Unit"}, []int{1}, 2, 2)

	kotlinLib := makeSourcesJar(t, map[string][]byte{"com/lib/KtLib.class": real})
	plainLib := makeSourcesJar(t, map[string][]byte{"com/lib/Plain.class": plain})
	mentionsLib := makeSourcesJar(t, map[string][]byte{"com/lib/Mentions.class": mentions})
	missing := filepath.Join(t.TempDir(), "missing.jar")

	bc := &BuildCommand{} // nil fs: cache disabled, parallel scan
	lists := [][]string{
		nil,
		{plainLib},
		{mentionsLib},
		{kotlinLib},
		{plainLib, mentionsLib, kotlinLib},
		{kotlinLib, plainLib},
		{missing, kotlinLib},
		{missing},
	}
	for _, list := range lists {
		wantCls, wantJar, wantFound := mergedJarsRefKotlin(list)
		gotCls, gotJar, gotFound := bc.mergedJarsRefKotlinCached(list)
		if gotCls != wantCls || gotJar != wantJar || gotFound != wantFound {
			t.Fatalf("list %v: cached scan (%q, %q, %v), serial (%q, %q, %v)",
				list, gotCls, gotJar, gotFound, wantCls, wantJar, wantFound)
		}
	}
}
