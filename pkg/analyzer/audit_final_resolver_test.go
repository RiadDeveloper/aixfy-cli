package analyzer

// Regression tests for the final-round audit (2026-11-23), slice
// ANALYZER + RESOLVER: source-scanner edge cases and the
// analyzer/processor agreement on member nesting.

import "testing"

func TestFinalResolverScanEdges(t *testing.T) {
	cases := []struct {
		name     string
		lang     string
		src      string
		wantName string
		wantRet  string
		wantN    int
	}{
		{
			"java varargs + generic return",
			"java",
			"package p;\npublic class W extends AndroidNonvisibleComponent {\n" +
				"  @SimpleFunction\n  public java.util.Map<String, Object> Combine(String... parts) { return null; }\n}\n",
			"Combine", "java.util.Map<String, Object>", 1,
		},
		{
			"java annotation on param",
			"java",
			"package p;\npublic class W extends AndroidNonvisibleComponent {\n" +
				"  @SimpleFunction\n  public void SetMode(@Options(Mode.class) String mode) {}\n}\n",
			"SetMode", "void", 1,
		},
		{
			"kotlin default value with parens",
			"kotlin",
			"package p\nclass W : AndroidNonvisibleComponent() {\n" +
				"  @SimpleFunction\n  fun Greet(x: Int = foo(1)) : String { return \"\" }\n}\n",
			"Greet", "String", 1,
		},
		{
			"kotlin function-type param",
			"kotlin",
			"package p\nclass W : AndroidNonvisibleComponent() {\n" +
				"  @SimpleFunction\n  fun Apply(f: (Int, String) -> Unit) {}\n}\n",
			"Apply", "Unit", 1,
		},
		{
			"java throws clause",
			"java",
			"package p;\npublic class W extends AndroidNonvisibleComponent {\n" +
				"  @SimpleFunction\n  public void Load() throws java.io.IOException {}\n}\n",
			"Load", "void", 1,
		},
		{
			"java generic method type params",
			"java",
			"package p;\npublic class W extends AndroidNonvisibleComponent {\n" +
				"  @SimpleFunction\n  public <T> T First(java.util.List<T> xs) { return null; }\n}\n",
			"First", "T", 1,
		},
		{
			"kotlin nullable + generic return",
			"kotlin",
			"package p\nclass W : AndroidNonvisibleComponent() {\n" +
				"  @SimpleFunction\n  fun Find(): Map<String, Int>? { return null }\n}\n",
			"Find", "Map<String, Int>?", 1,
		},
		{
			// Annotation and method on one line: the depth is
			// read before the line's braces, so it still counts
			// as a direct member.
			"java same-line annotation and method",
			"java",
			"package p;\npublic class W extends AndroidNonvisibleComponent {\n" +
				"  @SimpleFunction public void Same() {}\n}\n",
			"Same", "void", 1,
		},
		{
			// The processor only emits enclosed elements of the
			// @DesignerComponent class itself, so a @SimpleFunction
			// inside an inner class is never a block — the
			// analyzer must not attribute it to the outer class
			// either (an ERROR rule on it used to fail a build
			// the processor would have compiled fine).
			"java inner class method dropped",
			"java",
			"package p;\npublic class W extends AndroidNonvisibleComponent {\n" +
				"  public static class Inner {\n" +
				"    @SimpleFunction\n    public void InnerFn() {}\n" +
				"  }\n  @SimpleFunction\n  public void OuterFn() {}\n}\n",
			"OuterFn", "void", 1,
		},
		{
			// Same shape in Kotlin: a companion-object member is
			// not a block of the component.
			"kotlin companion object member dropped",
			"kotlin",
			"package p\nclass W : AndroidNonvisibleComponent() {\n" +
				"  companion object {\n" +
				"    @SimpleFunction\n    fun Helper() {}\n" +
				"  }\n  @SimpleFunction\n  fun Outer() {}\n}\n",
			"Outer", "Unit", 1,
		},
	}
	for _, c := range cases {
		ext := map[string]string{"java": "java", "kotlin": "kt"}[c.lang]
		sf := scanTestFile(t, "W."+ext, c.lang, c.src)
		decls := scanBlocks(sf)
		if len(decls) != c.wantN {
			t.Errorf("%s: want %d decls, got %+v", c.name, c.wantN, decls)
			continue
		}
		if c.wantName != "" && len(decls) > 0 {
			if decls[0].Name != c.wantName || decls[0].ReturnType != c.wantRet {
				t.Errorf("%s: got name=%q ret=%q, want %q/%q", c.name, decls[0].Name, decls[0].ReturnType, c.wantName, c.wantRet)
			}
		}
	}
}

// Final round (2026-11-23): fully-qualified Kotlin spellings compile
// to the same JVM types as the simple names (kotlin.String is a
// typealias for java.lang.String, kotlin.collections.List for
// java.util.List), so the processor accepts them — the analyzer must
// too. A nullable qualified primitive is still rejected (it boxes).
func TestFinalResolverKotlinQualifiedTypes(t *testing.T) {
	empty := map[string]bool{}
	for _, typ := range []string{
		"kotlin.String", "kotlin.collections.List<String>",
		"kotlin.collections.MutableList<kotlin.String>",
		"kotlin.Int", "kotlin.Unit", "kotlin.Any",
		"List<kotlin.String>", "kotlin.collections.List<kotlin.Int>",
	} {
		if ok, reason := yailTypeOK(typ, "kotlin", nil, empty, empty); !ok {
			t.Errorf("yailTypeOK(%q, kotlin) = false (%s), want true", typ, reason)
		}
	}
	if ok, _ := yailTypeOK("kotlin.Int?", "kotlin", nil, empty, empty); ok {
		t.Errorf("yailTypeOK(kotlin.Int?, kotlin) = true, want false (nullable Int boxes)")
	}
	if ok, _ := yailTypeOK("kotlin.Array<String>", "kotlin", nil, empty, empty); ok {
		t.Errorf("yailTypeOK(kotlin.Array<String>, kotlin) = true, want false (arrays are not block types)")
	}
}
