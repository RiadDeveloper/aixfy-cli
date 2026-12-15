package commands

// Tests for the ProGuard/R8 rule rewriting through the relocation
// map (audit item (c), 2026-11-23): a local keep naming an original
// class must still work after relocation renamed the class, while
// -repackageclasses, -keepattributes and comments are never touched,
// and rules matching no class at all are warned about. Member specs
// are rewritten through the map too (FIMP-5): a member signature
// naming a relocated class moves with it.

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

func testRelocationInfo() *relocationInfo {
	return &relocationInfo{
		prefix: "com.riaddeveloper.relocate.repacked.",
		classes: map[string]string{
			"com.google.gson.JsonParser":        "com.riaddeveloper.relocate.repacked.com.google.gson.JsonParser",
			"com.google.gson.JsonObject":        "com.riaddeveloper.relocate.repacked.com.google.gson.JsonObject",
			"com.google.gson.Gson":              "com.riaddeveloper.relocate.repacked.com.google.gson.Gson",
			"com.google.gson.stream.JsonReader": "com.riaddeveloper.relocate.repacked.com.google.gson.stream.JsonReader",
			"com.google.gson.internal.Streams":  "com.riaddeveloper.relocate.repacked.com.google.gson.internal.Streams",
			"com.google.gson.internal.Outer":    "com.riaddeveloper.relocate.repacked.com.google.gson.internal.Outer",
			"com.google.gson.internal.Outer$In": "com.riaddeveloper.relocate.repacked.com.google.gson.internal.Outer$In",
			"com.example.lib.Foo":               "com.riaddeveloper.relocate.repacked.com.example.lib.Foo",
			"com.example.lib.Foo$Bar":           "com.riaddeveloper.relocate.repacked.com.example.lib.Foo$Bar",
			// Inner class in the map with NO outer entry: the
			// B-P2-18 case — only the longest $-prefix finds it.
			"com.example.lib.Baz$Qux": "com.riaddeveloper.relocate.repacked.com.example.lib.Baz$Qux",
		},
		packages: map[string]bool{
			"com.google.gson":          true,
			"com.google.gson.stream":   true,
			"com.google.gson.internal": true,
			"com.example.lib":          true,
		},
		preClasses: map[string]bool{
			"com.google.gson.JsonParser":        true,
			"com.google.gson.JsonObject":        true,
			"com.google.gson.Gson":              true,
			"com.google.gson.stream.JsonReader": true,
			"com.google.gson.internal.Streams":  true,
			"com.google.gson.internal.Outer":    true,
			"com.google.gson.internal.Outer$In": true,
			"com.example.lib.Foo":               true,
			"com.example.lib.Foo$Bar":           true,
			"com.example.lib.Baz$Qux":           true,
			"com.other.Kept":                    true,
		},
	}
}

func TestRewriteProguardPatternExactAndInner(t *testing.T) {
	info := testRelocationInfo()
	cases := []struct{ in, want string }{
		{"com.google.gson.JsonParser", "com.riaddeveloper.relocate.repacked.com.google.gson.JsonParser"},
		// Inner class: exact map key.
		{"com.google.gson.internal.Outer$In", "com.riaddeveloper.relocate.repacked.com.google.gson.internal.Outer$In"},
		// Inner class of a relocated class that is not itself listed.
		{"com.example.lib.Foo$Missing", "com.riaddeveloper.relocate.repacked.com.example.lib.Foo$Missing"},
		// A class that was not relocated stays put.
		{"com.other.Kept", "com.other.Kept"},
		// A typo'd name stays put (the warning path flags it).
		{"com.google.gson.JsonParserr", "com.google.gson.JsonParserr"},
		// A bare `*` is not a class.
		{"*", "*"},
	}
	for _, tc := range cases {
		if got, changed := rewriteProguardPattern(tc.in, info); got != tc.want {
			t.Errorf("rewriteProguardPattern(%q) = %q (changed=%v), want %q", tc.in, got, changed, tc.want)
		}
	}
}

// B-P2-18: a doubly-nested inner class (Outer$Inner$Deep) must
// rewrite too. The old code only checked the part before the
// FIRST $, so it missed the case where the map holds Outer$Inner
// but not Outer itself.
func TestRewriteProguardPatternNestedInnerClasses(t *testing.T) {
	info := testRelocationInfo()
	cases := []struct{ in, want string }{
		// Map holds Outer$In, not Outer: the longest $-prefix wins.
		{"com.google.gson.internal.Outer$In$Deep", "com.riaddeveloper.relocate.repacked.com.google.gson.internal.Outer$In$Deep"},
		// Map holds both Foo and Foo$Bar: the deepest wins.
		{"com.example.lib.Foo$Bar$Deep", "com.riaddeveloper.relocate.repacked.com.example.lib.Foo$Bar$Deep"},
		// Three levels deep, still through the mapped inner class.
		{"com.example.lib.Foo$Bar$Deep$Deeper", "com.riaddeveloper.relocate.repacked.com.example.lib.Foo$Bar$Deep$Deeper"},
		// The real B-P2-18 repro: the map holds Baz$Qux but NOT
		// Baz, so the old first-$-only check missed this entirely.
		{"com.example.lib.Baz$Qux$Deep", "com.riaddeveloper.relocate.repacked.com.example.lib.Baz$Qux$Deep"},
		// Wildcard over a doubly-nested inner class.
		{"com.google.gson.internal.Outer$In$*", "com.riaddeveloper.relocate.repacked.com.google.gson.internal.Outer$In$*"},
		// Wildcard over the Baz$Qux case: same first-$-only miss.
		{"com.example.lib.Baz$Qux$*", "com.riaddeveloper.relocate.repacked.com.example.lib.Baz$Qux$*"},
		// Nothing mapped here: stays put.
		{"com.other.Outer$In$Deep", "com.other.Outer$In$Deep"},
	}
	for _, tc := range cases {
		if got, _ := rewriteProguardPattern(tc.in, info); got != tc.want {
			t.Errorf("rewriteProguardPattern(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRewriteProguardPatternWildcards(t *testing.T) {
	info := testRelocationInfo()
	cases := []struct{ in, want string }{
		{"com.google.gson.**", "com.riaddeveloper.relocate.repacked.com.google.gson.**"},
		{"com.google.gson.*", "com.riaddeveloper.relocate.repacked.com.google.gson.*"},
		{"com.google.gson.stream.**", "com.riaddeveloper.relocate.repacked.com.google.gson.stream.**"},
		{"com.google.gson.Json*", "com.riaddeveloper.relocate.repacked.com.google.gson.Json*"},
		{"com.google.gson.internal.Outer$*", "com.riaddeveloper.relocate.repacked.com.google.gson.internal.Outer$*"},
		// A wildcard over a package that only partly relocated is
		// left alone: rewriting it would also move the classes
		// that stayed put.
		{"com.google.**", "com.google.**"},
		{"com.**", "com.**"},
		{"**.R", "**.R"},
		{"kotlin**", "kotlin**"},
		{"com.other.**", "com.other.**"},
	}
	for _, tc := range cases {
		if got, _ := rewriteProguardPattern(tc.in, info); got != tc.want {
			t.Errorf("rewriteProguardPattern(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRewriteProguardRulesDirectives(t *testing.T) {
	info := testRelocationInfo()
	rules := []string{
		"-keep class com.google.gson.JsonParser { *; }",
		"-keep class com.google.gson.JsonObject extends com.google.gson.Gson { *; }",
		"-keepclassmembers class com.google.gson.Gson { com.google.gson.JsonParser parseString(java.lang.String); }",
		"-keepnames class * implements com.google.appinventor.components.common.OptionList {",
		"    public static **[] values();",
		"}",
		"-dontwarn com.google.gson.**",
		"-dontwarn com.google.errorprone.**",
		"-dontnote android.net.**,com.google.**,kotlin**,org.apache.**",
		"-keeppackagenames com.google.gson, com.other",
		"-keep class com.google.gson.internal.Outer$In { *; }",
		// Negatives: never touched.
		"-repackageclasses com.example.myext.repacked",
		"-keepattributes Signature, *Annotation*",
		"# -keep class com.google.gson.JsonParser { *; }",
		"-keep class com.other.Kept { *; }",
		"-keep class com.google.gson.JsonParserr { *; }",
		"-keep class com.google.gson.stream.JsonReader {",
		"    public <init>(java.io.Reader);",
		"    public com.google.gson.JsonParser parse();",
		"}",
	}
	got, changed := rewriteProguardRules(rules, info)
	joined := strings.Join(got, "\n")
	for _, want := range []string{
		"-keep class com.riaddeveloper.relocate.repacked.com.google.gson.JsonParser { *; }",
		"-keep class com.riaddeveloper.relocate.repacked.com.google.gson.JsonObject extends com.riaddeveloper.relocate.repacked.com.google.gson.Gson { *; }",
		// FIMP-5: member specs ARE rewritten now — the return type
		// moves with the class, while java.lang.String (never
		// relocated) stays put.
		"-keepclassmembers class com.riaddeveloper.relocate.repacked.com.google.gson.Gson { com.riaddeveloper.relocate.repacked.com.google.gson.JsonParser parseString(java.lang.String); }",
		"-dontwarn com.riaddeveloper.relocate.repacked.com.google.gson.**",
		"-keeppackagenames com.riaddeveloper.relocate.repacked.com.google.gson, com.other",
		"-keep class com.riaddeveloper.relocate.repacked.com.google.gson.internal.Outer$In { *; }",
		"-keep class com.riaddeveloper.relocate.repacked.com.google.gson.stream.JsonReader {",
		// The member line naming JsonParser moves with it.
		"    public com.riaddeveloper.relocate.repacked.com.google.gson.JsonParser parse();",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("rewritten rules missing %q;\n got:\n%s", want, joined)
		}
	}
	for _, want := range []string{
		"-repackageclasses com.example.myext.repacked",
		"-keepattributes Signature, *Annotation*",
		"# -keep class com.google.gson.JsonParser { *; }",
		"-keep class com.other.Kept { *; }",
		"-keep class com.google.gson.JsonParserr { *; }",
		"-dontwarn com.google.errorprone.**",
		"-dontnote android.net.**,com.google.**,kotlin**,org.apache.**",
		"    public <init>(java.io.Reader);",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("rewritten rules changed a line that must stay put %q;\n got:\n%s", want, joined)
		}
	}
	// The -keepnames OptionList rule keeps its `*` class pattern and
	// its unrelocated implements target.
	if !strings.Contains(joined, "-keepnames class * implements com.google.appinventor.components.common.OptionList {") {
		t.Errorf("OptionList keepnames rule changed;\n got:\n%s", joined)
	}
	if len(changed) == 0 {
		t.Error("no changed lines reported, want at least the JsonParser keep")
	}
	// A changed line may carry a rewritten member spec now (FIMP-5):
	// at least one must show the JsonParser member move.
	memberMoved := false
	for _, ch := range changed {
		if strings.Contains(ch[1], "repacked.com.google.gson.JsonParser parseString") ||
			strings.Contains(ch[1], "repacked.com.google.gson.JsonParser parse()") {
			memberMoved = true
		}
	}
	if !memberMoved {
		t.Error("no changed line shows a rewritten member spec, want the JsonParser member move")
	}
}

// FIMP-5: member specs name relocated classes in return types,
// parameter types (plain, array, varargs), field types, inner-class
// types and annotations — all must move with the class, while
// primitives, method/field names, <init>, wildcards and unrelocated
// classes stay put, and comments survive verbatim.
func TestRewriteProguardRulesMemberSpecs(t *testing.T) {
	info := testRelocationInfo()
	rules := []string{
		"-keep class com.example.lib.Foo {",
		"    void m(com.google.gson.Gson);",
		"    com.google.gson.Gson gson;",
		"    void arr(com.google.gson.Gson[]);",
		"    void var(com.google.gson.Gson...);",
		"    com.example.lib.Foo$Bar field;",
		"    @com.example.lib.Foo public void annotated();",
		"    public static **[] values();",
		"    void prim(int, java.lang.String);",
		"    public <init>(com.google.gson.Gson);",
		"    com.other.Kept other;",
		"    void m(com.google.gson.Gson); # keep gson",
		"}",
		"-keep class com.google.gson.Gson { void m(com.google.gson.JsonParser); }",
	}
	got, _ := rewriteProguardRules(rules, info)
	joined := strings.Join(got, "\n")
	pfx := "com.riaddeveloper.relocate.repacked."
	for _, want := range []string{
		"    void m(" + pfx + "com.google.gson.Gson);",
		"    " + pfx + "com.google.gson.Gson gson;",
		"    void arr(" + pfx + "com.google.gson.Gson[]);",
		"    void var(" + pfx + "com.google.gson.Gson...);",
		"    " + pfx + "com.example.lib.Foo$Bar field;",
		"    @" + pfx + "com.example.lib.Foo public void annotated();",
		"    public <init>(" + pfx + "com.google.gson.Gson);",
		"    void m(" + pfx + "com.google.gson.Gson); # keep gson",
		"-keep class " + pfx + "com.google.gson.Gson { void m(" + pfx + "com.google.gson.JsonParser); }",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("rewritten rules missing %q;\n got:\n%s", want, joined)
		}
	}
	for _, want := range []string{
		"    public static **[] values();",
		"    void prim(int, java.lang.String);",
		"    com.other.Kept other;",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("rewritten rules changed a line that must stay put %q;\n got:\n%s", want, joined)
		}
	}
	// No original (unrelocated) member type may survive. Each
	// needle carries its leading boundary, or the relocated form
	// (which contains the original after "repacked.") would match.
	for _, stale := range []string{
		" void m(com.google.gson.Gson);",
		" com.google.gson.Gson gson;",
		" com.example.lib.Foo$Bar field;",
	} {
		if strings.Contains(joined, stale) {
			t.Errorf("rewritten rules still contain unrelocated member %q;\n got:\n%s", stale, joined)
		}
	}
}

// A local rules file is one string holding many lines, with comments
// and multi-line keeps: only class-name positions move.
func TestRewriteProguardRulesLocalFileText(t *testing.T) {
	info := testRelocationInfo()
	text := "# keep the parser\n-keep class com.google.gson.JsonParser { *; }\n-keep class com.google.gson.JsonObject {\n    public *;\n}\n"
	got, _ := rewriteProguardRules([]string{text}, info)
	if len(got) != 1 {
		t.Fatalf("want 1 rule string, got %d", len(got))
	}
	want := "# keep the parser\n-keep class com.riaddeveloper.relocate.repacked.com.google.gson.JsonParser { *; }\n-keep class com.riaddeveloper.relocate.repacked.com.google.gson.JsonObject {\n    public *;\n}\n"
	if got[0] != want {
		t.Errorf("local file rewrite = %q, want %q", got[0], want)
	}
}

func TestProguardPatternMatches(t *testing.T) {
	classes := map[string]bool{
		"com.google.gson.JsonParser": true,
		"com.google.gson.Gson":       true,
		"com.other.Kept":             true,
	}
	for _, tc := range []struct {
		pattern string
		want    bool
	}{
		{"com.google.gson.JsonParser", true},
		{"com.google.gson.Missing", false},
		{"com.google.gson.**", true},
		{"com.google.gson.*", true},
		{"com.google.gson.Json*", true},
		{"com.google.gson.X*", false},
		{"com.missing.**", false},
		{"*", true},
		{"**", true},
		{"com.other.Kept", true},
	} {
		if got := proguardPatternMatches(tc.pattern, classes); got != tc.want {
			t.Errorf("proguardPatternMatches(%q) = %v, want %v", tc.pattern, got, tc.want)
		}
	}
}

// B-IMP-2: the compiled regexp for a pattern must be reused, not
// recompiled on every call — the cache holds it after the first
// match, and a second call with the same pattern returns the same
// result from the cached regexp.
func TestProguardPatternMatchesCachesCompiledRegexp(t *testing.T) {
	classes := map[string]bool{"com.google.gson.Gson": true}
	pattern := "com.google.gson.G*"
	if got := proguardPatternMatches(pattern, classes); !got {
		t.Fatalf("proguardPatternMatches(%q) = false, want true", pattern)
	}
	cached, ok := proguardPatternCache.Load(pattern)
	if !ok {
		t.Fatalf("pattern %q was not cached after matching", pattern)
	}
	if cached == nil {
		t.Fatalf("cached entry for %q is nil", pattern)
	}
	if got := proguardPatternMatches(pattern, classes); !got {
		t.Fatalf("second proguardPatternMatches(%q) = false, want true (cached)", pattern)
	}
	if cached2, ok := proguardPatternCache.Load(pattern); !ok || cached2 != cached {
		t.Fatalf("cache entry for %q changed between calls", pattern)
	}
}

func TestParseRelocationSpec(t *testing.T) {
	spec := "# Aixfy relocation spec — generated by `aixfy build`.\n" +
		"prefix com/riaddeveloper/relocate/repacked/\n" +
		"class com/google/gson/JsonParser\n" +
		"class com/google/gson/JsonObject\n"
	info := parseRelocationSpec([]byte(spec))
	if info == nil {
		t.Fatal("parseRelocationSpec returned nil")
	}
	if info.prefix != "com.riaddeveloper.relocate.repacked." {
		t.Errorf("prefix = %q", info.prefix)
	}
	if got := info.classes["com.google.gson.JsonParser"]; got != "com.riaddeveloper.relocate.repacked.com.google.gson.JsonParser" {
		t.Errorf("classes[JsonParser] = %q", got)
	}
	if !info.packages["com.google.gson"] {
		t.Error("packages missing com.google.gson")
	}
	if info.preClasses != nil {
		t.Error("spec-parsed info must have nil preClasses (the spec lists only moved classes)")
	}
	if got := parseRelocationSpec([]byte("prefix com/x/\n")); got != nil {
		t.Errorf("spec with no classes = %+v, want nil", got)
	}
}

// gatherProguardRules with a synthetic relocation map: a local keep
// naming an original class is rewritten to the relocated name, the
// default rules that name unrelocated classes are untouched, and a
// local rule matching no class at all is warned about.
func TestGatherProguardRulesRewritesLocalRules(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	if err := os.MkdirAll(fs.SrcDir(), 0755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	local := "-keep class com.google.gson.JsonParser { *; }\n" +
		"-keep class com.google.gson.Typo { *; }\n" +
		"-repackageclasses com.example.myext.repacked\n"
	if err := os.WriteFile(filepath.Join(fs.SrcDir(), "proguard-rules.pro"), []byte(local), 0644); err != nil {
		t.Fatalf("write local rules: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), relocation: testRelocationInfo()}

	// Capture the logger's stdout (Info for the rewrite, Warn for
	// the rule matching nothing).
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	rules, gatherErr := bc.gatherProguardRules(&config.Config{CollectRules: false}, "", nil)
	w.Close()
	os.Stdout = oldStdout
	if gatherErr != nil {
		t.Fatalf("gatherProguardRules: %v", gatherErr)
	}
	logged, _ := io.ReadAll(r)

	joined := strings.Join(rules, "\n")
	if !strings.Contains(joined, "-keep class com.riaddeveloper.relocate.repacked.com.google.gson.JsonParser { *; }") {
		t.Errorf("local keep was not rewritten to the relocated name;\n got:\n%s", joined)
	}
	if strings.Contains(joined, "-keep class com.google.gson.JsonParser { *; }") {
		t.Errorf("original-name keep still present;\n got:\n%s", joined)
	}
	if !strings.Contains(joined, "-repackageclasses com.example.myext.repacked") {
		t.Errorf("-repackageclasses line changed;\n got:\n%s", joined)
	}
	if !strings.Contains(string(logged), "rewritten for relocation") || !strings.Contains(string(logged), "JsonParser") {
		t.Errorf("no rewrite log line for JsonParser; logged:\n%s", logged)
	}
	if !strings.Contains(string(logged), "matches no class") || !strings.Contains(string(logged), "Typo") {
		t.Errorf("no matches-nothing warning for the Typo rule; logged:\n%s", logged)
	}
}

// A3-L2: without relocation, a typo'd local keep rule used to be
// silently ignored — the matches-nothing warning only ran inside
// the relocation branch. gatherProguardRules now checks the local
// (and collected) rules against the merged jar's class set on the
// non-relocation path too; the rule stays in the list verbatim, the
// warning is the only signal.
func TestGatherProguardRulesWarnsTypoWithoutRelocation(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	if err := os.MkdirAll(fs.SrcDir(), 0755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	// The merged jar carries exactly one class.
	artJar := filepath.Join(dir, "AndroidRuntime.jar")
	writeZipWithEntry(t, artJar, "com/example/real/Real.class", []byte{0xCA, 0xFE, 0xBA, 0xBE})
	local := "-keep class com.example.real.Real { *; }\n" +
		"-keep class com.example.real.Typo { *; }\n"
	if err := os.WriteFile(filepath.Join(fs.SrcDir(), "proguard-rules.pro"), []byte(local), 0644); err != nil {
		t.Fatalf("write local rules: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	var rules []string
	out := captureStdout(t, func() {
		var err error
		rules, err = bc.gatherProguardRules(&config.Config{CollectRules: false}, artJar, nil)
		if err != nil {
			t.Fatalf("gatherProguardRules: %v", err)
		}
	})
	joined := strings.Join(rules, "\n")
	if !strings.Contains(joined, "-keep class com.example.real.Typo { *; }") {
		t.Errorf("typo'd keep rule was dropped or rewritten;\n got:\n%s", joined)
	}
	if !strings.Contains(out, "matches no class") || !strings.Contains(out, "Typo") {
		t.Errorf("no matches-nothing warning for the typo'd rule; logged:\n%s", out)
	}
	if strings.Contains(out, "com.example.real.Real") {
		t.Errorf("the keep naming a real class must not warn; logged:\n%s", out)
	}
}

// With no relocation the rules pass through byte-identical: the
// local file lands in the list verbatim.
func TestGatherProguardRulesNoRelocationPassthrough(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	if err := os.MkdirAll(fs.SrcDir(), 0755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	local := "-keep class com.google.gson.JsonParser { *; }\n"
	if err := os.WriteFile(filepath.Join(fs.SrcDir(), "proguard-rules.pro"), []byte(local), 0644); err != nil {
		t.Fatalf("write local rules: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	rules, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, "", nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	joined := strings.Join(rules, "\n")
	if !strings.Contains(joined, "-keep class com.google.gson.JsonParser { *; }") {
		t.Errorf("local keep changed without any relocation;\n got:\n%s", joined)
	}
}
