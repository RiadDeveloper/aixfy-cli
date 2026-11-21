package analyzer

import (
	"aixfy/pkg/blocks"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"archive/zip"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Folded repros for the audit round-3 fixes (the auditor's overlay
// tests asserted the buggy behaviour, so they are re-expressed here
// with the fixed behaviour asserted).

func scanSrc(t *testing.T, path, lang, src string) []blockDecl {
	t.Helper()
	return scanBlocks(SourceFile{Path: path, Lang: lang, Lines: strings.Split(src, "\n")})
}

func TestFix_MultilineJavaSignature(t *testing.T) {
	decls := scanSrc(t, "Foo.java", "java",
		"package com.x;\npublic class Foo extends AndroidNonvisibleComponent {\n    @SimpleFunction(description = \"x\")\n    public String DoThing(\n        String a, int b) {\n        return a;\n    }\n}\n")
	if len(decls) != 1 || decls[0].Name != "DoThing" || decls[0].ReturnType != "String" {
		t.Fatalf("expected 1 String DoThing decl, got %+v", decls)
	}
	if len(decls[0].Params) != 2 || decls[0].Params[0] != "String" || decls[0].Params[1] != "int" {
		t.Fatalf("params wrong: %+v", decls[0].Params)
	}
}

func TestFix_PrivateHelperDoesNotConsumeAnnotation(t *testing.T) {
	decls := scanSrc(t, "Foo.java", "java",
		"package com.x;\npublic class Foo extends AndroidNonvisibleComponent {\n    @SimpleFunction(description = \"x\")\n    private void helper() {}\n    public HashMap<String,String> RealMethod() { return null; }\n}\n")
	if len(decls) != 0 {
		t.Fatalf("annotation on a private helper must not attach to the next method, got %+v", decls)
	}
}

func TestFix_CommentAnnotationIgnored(t *testing.T) {
	decls := scanSrc(t, "Foo.java", "java",
		"package com.x;\npublic class Foo {\n    // @SimpleFunction just a note\n    public String NotABlock() { return \"\"; }\n    /* @SimpleFunction\n       also a note */\n    public String AlsoNotABlock() { return \"\"; }\n}\n")
	if len(decls) != 0 {
		t.Fatalf("annotations in comments must be ignored, got %+v", decls)
	}
}

func TestFix_JavaModifierOrders(t *testing.T) {
	for _, sig := range []string{
		"    public final static String Foo() {",
		"    public synchronized String Foo() {",
		"    public static final String Foo() {",
	} {
		decls := scanSrc(t, "Foo.java", "java",
			"package com.x;\npublic class Foo {\n    @SimpleFunction(description = \"x\")\n"+sig+"\n}\n")
		if len(decls) != 1 || decls[0].ReturnType != "String" {
			t.Fatalf("%q -> %+v, want one decl with return type String", sig, decls)
		}
	}
}

func TestFix_KotlinVarValAndModifiers(t *testing.T) {
	decls := scanSrc(t, "Foo.kt", "kotlin",
		"package com.x\nclass Foo {\n    @SimpleProperty(description = \"x\")\n    var Text: String = \"\"\n}\n")
	if len(decls) != 1 || decls[0].Name != "Text" || decls[0].ReturnType != "String" || decls[0].Kind != "property" {
		t.Fatalf("kotlin var property missed: %+v", decls)
	}
	for _, sig := range []string{
		"    inline fun Foo(): String",
		"    operator fun Foo(): String",
		"    public actual fun Foo(): String",
		"    tailrec fun Foo(): String",
	} {
		decls := scanSrc(t, "Foo.kt", "kotlin",
			"package com.x\nclass Foo {\n    @SimpleFunction(description = \"x\")\n"+sig+"\n}\n")
		if len(decls) != 1 || decls[0].ReturnType != "String" {
			t.Fatalf("kt %q -> %+v, want one String decl", sig, decls)
		}
	}
	// A function-type return is captured, not defaulted to Unit.
	decls = scanSrc(t, "Foo.kt", "kotlin",
		"package com.x\nclass Foo {\n    @SimpleFunction(description = \"x\")\n    fun Foo(): (Int) -> String\n}\n")
	if len(decls) != 1 || decls[0].ReturnType != "(Int) -> String" {
		t.Fatalf("function-type return not captured: %+v", decls)
	}
}

func TestFix_BareEnumSuffixRejectedAndNestedGenerics(t *testing.T) {
	if ok, _ := yailTypeOK("FooEnum", "java", nil, map[string]bool{}, nil); ok {
		t.Fatalf("a plain type ending in Enum must be rejected (it does not implement OptionList)")
	}
	if ok, _ := yailTypeOK("List<HashMap<String,String>>", "java", nil, map[string]bool{}, nil); ok {
		t.Fatalf("a nested HashMap inside a generic must be rejected")
	}
	if ok, _ := yailTypeOK("List<String>", "java", nil, map[string]bool{}, nil); !ok {
		t.Fatalf("List<String> must be accepted")
	}
	if ok, _ := yailTypeOK("List<String[]>", "java", nil, map[string]bool{}, nil); ok {
		t.Fatalf("an array component type inside a generic must be rejected")
	}
}

// depenumClass is the real com.dep.lib.DepEnum class file from
// HelperTest3's deps/deplib.jar (an enum implementing OptionList whose
// name does not end in "Enum").
const depenumClassB64 = "yv66vgAAAD0AXgcAAgEAE2NvbS9kZXAvbGliL0RlcEVudW0JAAEABAwABQAGAQADUmVkAQAVTGNvbS9kZXAvbGliL0RlcEVudW07CQABAAgMAAkABgEABUdyZWVuCQABAAsMAAwABgEABEJsdWUJAAEADgwADwAQAQAHJFZBTFVFUwEAFltMY29tL2RlcC9saWIvRGVwRW51bTsKABIAEwcAEAwAFAAVAQAFY2xvbmUBABQoKUxqYXZhL2xhbmcvT2JqZWN0OwoAFwAYBwAZDAAaABsBAA5qYXZhL2xhbmcvRW51bQEAB3ZhbHVlT2YBADUoTGphdmEvbGFuZy9DbGFzcztMamF2YS9sYW5nL1N0cmluZzspTGphdmEvbGFuZy9FbnVtOwoAFwAdDAAeAB8BAAY8aW5pdD4BABYoTGphdmEvbGFuZy9TdHJpbmc7SSlWCQABACEMACIAIwEABXZhbHVlAQASTGphdmEvbGFuZy9TdHJpbmc7CQABACUMACYAJwEABmxvb2t1cAEAD0xqYXZhL3V0aWwvTWFwOwsAKQAqBwArDAAsAC0BAA1qYXZhL3V0aWwvTWFwAQADZ2V0AQAmKExqYXZhL2xhbmcvT2JqZWN0OylMamF2YS9sYW5nL09iamVjdDsKAAEALwwAMAAxAQARdG9VbmRlcmx5aW5nVmFsdWUBABQoKUxqYXZhL2xhbmcvU3RyaW5nOwgABQgANAEAA3JlZAoAAQA2DAAeADcBACgoTGphdmEvbGFuZy9TdHJpbmc7SUxqYXZhL2xhbmcvU3RyaW5nOylWCAAJCAA6AQAFZ3JlZW4IAAwIAD0BAARibHVlCgABAD8MAEAAQQEAByR2YWx1ZXMBABgoKVtMY29tL2RlcC9saWIvRGVwRW51bTsHAEMBABFqYXZhL3V0aWwvSGFzaE1hcAoAQgBFDAAeAEYBAAMoKVYKAAEASAwASQBBAQAGdmFsdWVzCwApAEsMAEwATQEAA3B1dAEAOChMamF2YS9sYW5nL09iamVjdDtMamF2YS9sYW5nL09iamVjdDspTGphdmEvbGFuZy9PYmplY3Q7BwBPAQAzY29tL2dvb2dsZS9hcHBpbnZlbnRvci9jb21wb25lbnRzL2NvbW1vbi9PcHRpb25MaXN0AQAZUnVudGltZVZpc2libGVBbm5vdGF0aW9ucwEAMkxjb20vZ29vZ2xlL2FwcGludmVudG9yL2NvbXBvbmVudHMvY29tbW9uL0RlZmF1bHQ7AQAJU2lnbmF0dXJlAQA4TGphdmEvdXRpbC9NYXA8TGphdmEvbGFuZy9TdHJpbmc7TGNvbS9kZXAvbGliL0RlcEVudW07PjsBAARDb2RlAQAPTGluZU51bWJlclRhYmxlAQApKExqYXZhL2xhbmcvU3RyaW5nOylMY29tL2RlcC9saWIvRGVwRW51bTsBABUoTGphdmEvbGFuZy9TdHJpbmc7KVYBABNmcm9tVW5kZXJseWluZ1ZhbHVlAQAIPGNsaW5pdD4BAA1TdGFja01hcFRhYmxlAQBwTGphdmEvbGFuZy9FbnVtPExjb20vZGVwL2xpYi9EZXBFbnVtOz47TGNvbS9nb29nbGUvYXBwaW52ZW50b3IvY29tcG9uZW50cy9jb21tb24vT3B0aW9uTGlzdDxMamF2YS9sYW5nL1N0cmluZzs+OwEAClNvdXJjZUZpbGUBAAxEZXBFbnVtLmphdmFAMQABABcAAQBOAAZAGQAFAAYAAEAZAAkABgABAFAAAAAGAAEAUQAAQBkADAAGAAAAAgAiACMAAAAaACYAJwABAFIAAAACAFMQGgAPABAAAAAIAAkASQBBAAEAVAAAACIAAQAAAAAACrIADbYAEcAAErAAAAABAFUAAAAGAAEAAAAIAAkAGgBWAAEAVAAAACIAAgABAAAAChIBKrgAFsAAAbAAAAABAFUAAAAGAAEAAAAIAAIAHgA3AAIAVAAAACwAAwAEAAAADCorHLcAHCottQAgsQAAAAEAVQAAAA4AAwAAAA8ABgAQAAsAEQBSAAAAAgBXAAEAMAAxAAEAVAAAAB0AAQABAAAABSq0ACCwAAAAAQBVAAAABgABAAAAFAAJAFgAVgABAFQAAAAlAAIAAQAAAA2yACQquQAoAgDAAAGwAAAAAQBVAAAABgABAAAAHxBBADAAFQABAFQAAAAdAAEAAQAAAAUqtgAusAAAAAEAVQAAAAYAAQAAAAgQCgBAAEEAAQBUAAAALwAEAAAAAAAXBr0AAVkDsgADU1kEsgAHU1kFsgAKU7AAAAABAFUAAAAGAAEAAAAIAAgAWQBGAAEAVAAAAK8ABQAEAAAAZLsAAVkSMgMSM7cANbMAA7sAAVkSOAQSObcANbMAB7sAAVkSOwUSPLcANbMACrgAPrMADbsAQlm3AESzACS4AEdLKr48Az0cG6IAGyocMk6yACQttgAuLbkASgMAV4QCAaf/5rEAAAACAFUAAAAmAAkAAAAJAA8ACgAeAAsALQAIADMAFwA9ABkATwAaAF0AGQBjABwAWgAAAA0AAv4ARgcAEgEB+AAcAAIAUgAAAAIAWwBcAAAAAgBd"

func TestFix_DepJarEnumAccepted(t *testing.T) {
	dir := t.TempDir()
	depsDir := filepath.Join(dir, "deps")
	if err := os.MkdirAll(depsDir, 0755); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(depenumClassB64)
	if err != nil {
		t.Fatal(err)
	}
	jarPath := filepath.Join(depsDir, "deplib.jar")
	zw, err := os.Create(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(zw)
	fw, err := w.Create("com/dep/lib/DepEnum.class")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	zw.Close()

	fs := &services.FileService{Cwd: dir}
	found := collectDepJarOptionEnums(fs, nil)
	if !found["com.dep.lib.DepEnum"] || !found["DepEnum"] {
		t.Fatalf("dep-jar enum not found: %v", found)
	}
	// And the rule accepts it as a block type.
	ctx := &SourceContext{
		FS:    fs,
		Files: []SourceFile{{Path: "BrokenComp.java", Lang: "java"}},
		Decls: []blockDecl{
			{Class: "BrokenComp", Kind: "method", Name: "PickDep", ReturnType: "String", Params: []string{"DepEnum"}, File: "BrokenComp.java", Line: 26},
		},
	}
	if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("dep-jar OptionList enum flagged: %+v", diags)
	}
	// A class in the same jar that is not an enum is not accepted.
	if _, ok := parseClassOptionEnum([]byte("not a class file")); ok {
		t.Fatalf("garbage must not parse as an OptionList enum")
	}
}

// A nested OptionList enum declared in the project's own sources
// (Shapes.Shape) is collected under its simple name, and a block type
// written Outer.Inner is accepted through the simple-name fallback —
// the processor loads such enums by binary name (Outer$Inner).
func TestFix_NestedEnumFromSourcesAccepted(t *testing.T) {
	files := []SourceFile{{
		Path: "Shapes.java",
		Lang: "java",
		Lines: strings.Split(
			"package com.test.nested;\n"+
				"public class Shapes {\n"+
				"    public enum Shape implements OptionList<String> {\n"+
				"        Circle(\"circle\"), Square(\"square\");\n"+
				"        public String toUnderlyingValue() { return \"\"; }\n"+
				"    }\n"+
				"}\n", "\n"),
	}}
	found := collectOptionListEnums(files)
	if !found["Shape"] {
		t.Fatalf("nested enum not collected under its simple name: %v", found)
	}
	if ok, _ := yailTypeOK("Shapes.Shape", "java", nil, found, nil); !ok {
		t.Fatalf("a nested enum type written Outer.Inner must be accepted")
	}
	if ok, _ := yailTypeOK("com.test.nested.Shapes.Shape", "java", nil, found, nil); !ok {
		t.Fatalf("a fully-qualified nested enum type must be accepted")
	}
}

// A nested OptionList enum from a dependency jar (binary name
// com.dep.lib.O$Inner) is collected under the inner simple name, so a
// block type written O.Inner is accepted. The class bytes are the
// DepEnum fixture with every "DepEnum" (7 bytes) replaced by "O$Inner"
// (also 7 bytes), which keeps every length-prefixed constant-pool
// entry valid while renaming the class to a nested one.
func TestFix_NestedEnumFromDepJarAccepted(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(depenumClassB64)
	if err != nil {
		t.Fatal(err)
	}
	renamed := []byte(strings.ReplaceAll(string(raw), "DepEnum", "O$Inner"))
	if name, ok := parseClassOptionEnum(renamed); !ok || name != "com.dep.lib.O$Inner" {
		t.Fatalf("renamed nested enum class did not parse: name=%q ok=%v", name, ok)
	}

	dir := t.TempDir()
	depsDir := filepath.Join(dir, "deps")
	if err := os.MkdirAll(depsDir, 0755); err != nil {
		t.Fatal(err)
	}
	jarPath := filepath.Join(depsDir, "deplib.jar")
	zw, err := os.Create(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(zw)
	fw, err := w.Create("com/dep/lib/O$Inner.class")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(renamed); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	zw.Close()

	fs := &services.FileService{Cwd: dir}
	found := collectDepJarOptionEnums(fs, nil)
	if !found["com.dep.lib.O$Inner"] || !found["Inner"] {
		t.Fatalf("dep-jar nested enum not found under binary and inner names: %v", found)
	}
	ctx := &SourceContext{
		FS:    fs,
		Files: []SourceFile{{Path: "BrokenComp.java", Lang: "java"}},
		Decls: []blockDecl{
			{Class: "BrokenComp", Kind: "method", Name: "PickNested", ReturnType: "String", Params: []string{"O.Inner"}, File: "BrokenComp.java", Line: 26},
		},
	}
	if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("dep-jar nested OptionList enum flagged: %+v", diags)
	}
}

func TestFix_EventReturnTypeChecked(t *testing.T) {
	ctx := &SourceContext{Decls: []blockDecl{{Class: "M", Kind: "event", Name: "Ev", ReturnType: "String", File: "M.java", Line: 1}}}
	diags := (&BlockReturnTypeRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" {
		t.Fatalf("an event returning String must be one ERROR, got %+v", diags)
	}
	ctx.Decls[0].ReturnType = "void"
	if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("a void event must pass, got %+v", diags)
	}
}

func TestFix_GetterPlusNonVoidSetterIsInvalid(t *testing.T) {
	ctx := &SourceContext{Decls: []blockDecl{
		{Class: "M", Kind: "property", Name: "Text", ReturnType: "String", Params: nil, File: "M.java", Line: 10},
		{Class: "M", Kind: "property", Name: "Text", ReturnType: "String", Params: []string{"String"}, File: "M.java", Line: 15},
	}}
	diags := (&DuplicateBlockRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" {
		t.Fatalf("getter + non-void setter must be one ERROR, got %+v", diags)
	}
	// The normal getter + void setter pair still passes.
	ctx.Decls[1].ReturnType = "void"
	if diags := (&DuplicateBlockRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("getter + void setter must pass, got %+v", diags)
	}
}

func TestFix_MinSdkLevelsAndUsage(t *testing.T) {
	cfg := &config.Config{MinSDK: 7}
	// java.time is API 26; java.util.stream is API 24.
	ctx := &SourceContext{Cfg: cfg, Files: []SourceFile{
		{Path: "A.java", Lang: "java", Lines: []string{"package x;", "public class A { java.time.LocalDate d; }"}},
		{Path: "B.java", Lang: "java", Lines: []string{"package x;", "import java.util.stream.Collectors;", "public class B { Collectors c; }"}, Imports: []string{"java.util.stream.Collectors"}},
		{Path: "C.java", Lang: "java", Lines: []string{"package x;", "import java.time.LocalDate;", "public class C {}"}, Imports: []string{"java.time.LocalDate"}},
	}}
	diags := (&MinSdkApiRule{}).Check(ctx)
	var got26, got24 bool
	for _, d := range diags {
		if strings.Contains(d.Message, "API 26+") {
			got26 = true
		}
		if strings.Contains(d.Message, "API 24+") {
			got24 = true
		}
	}
	if !got26 || !got24 {
		t.Fatalf("expected API-26 (java.time) and API-24 (stream) diagnostics, got %+v", diags)
	}
	if len(diags) != 2 {
		t.Fatalf("the unused import in C.java must not flag (want exactly 2 diags), got %+v", diags)
	}
	// At min_sdk 24, only the API-26 entries flag.
	cfg24 := &config.Config{MinSDK: 24}
	ctx24 := &SourceContext{Cfg: cfg24, Files: ctx.Files}
	if diags := (&MinSdkApiRule{}).Check(ctx24); len(diags) != 1 {
		t.Fatalf("at min_sdk 24 only java.time should flag, got %+v", diags)
	}
}

func TestFix_NamespaceConflictExactVsCase(t *testing.T) {
	fs := &services.FileService{Cwd: t.TempDir()}
	// Foo vs foo: MIT allows it (exact-match keys), so no ERROR.
	diags := (&NamespaceConflictRule{}).Check(fs, nil,
		[]blocks.ComponentMetadata{{Name: "Foo", Type: "com.x.Foo"}, {Name: "foo", Type: "com.x.foo"}}, nil)
	for _, d := range diags {
		if d.Level == "ERROR" {
			t.Fatalf("case-only difference must not be an ERROR, got %+v", diags)
		}
	}
	// An exact duplicate is still an ERROR.
	diags = (&NamespaceConflictRule{}).Check(fs, nil,
		[]blocks.ComponentMetadata{{Name: "Foo", Type: "com.x.Foo"}, {Name: "Foo", Type: "com.y.Foo"}}, nil)
	if len(diags) != 1 || diags[0].Level != "ERROR" {
		t.Fatalf("exact duplicate must be one ERROR, got %+v", diags)
	}
}

func TestFix_MissingIconIsWarningNotError(t *testing.T) {
	fs := &services.FileService{Cwd: t.TempDir()}
	diags := (&AssetIntegrityRule{}).Check(fs, nil,
		[]blocks.ComponentMetadata{{Name: "Comp", IconName: "missing.png"}}, nil)
	if len(diags) != 1 || diags[0].Level != "WARNING" {
		t.Fatalf("a missing icon must be a WARNING, got %+v", diags)
	}
}

func TestFix_TypeCompatibilityRuleRemoved(t *testing.T) {
	for _, r := range Rules {
		if r.Name() == "Type Compatibility Check" {
			t.Fatalf("TypeCompatibilityRule must be removed (dead rule on YAIL-converted types)")
		}
	}
}

func TestFix_PropertyAlignmentMultibyteRune(t *testing.T) {
	fs := &services.FileService{Cwd: t.TempDir()}
	// A name starting with a multi-byte uppercase letter (É) must not
	// flag: the old code tested the first byte.
	diags := (&PropertyAlignmentRule{}).Check(fs, nil,
		[]blocks.ComponentMetadata{{Name: "Comp", BlockProperties: []blocks.ComponentProperty{{Name: "Élan"}}}}, nil)
	if len(diags) != 0 {
		t.Fatalf("Élan must pass, got %+v", diags)
	}
	diags = (&PropertyAlignmentRule{}).Check(fs, nil,
		[]blocks.ComponentMetadata{{Name: "Comp", BlockProperties: []blocks.ComponentProperty{{Name: "text"}}}}, nil)
	if len(diags) != 1 {
		t.Fatalf("lowercase 'text' must warn, got %+v", diags)
	}
}

// D4: the analyzer must see OptionList enums from jars on the resolved
// compile classpath, not only from deps/ and the environment. Before the
// fix, build.go set AIXFY_DEPENDENCY_CLASSPATH only as the javac
// child-process env, so at analyzer time (before compilation, in the
// build's own process) the variable was empty unless the user had
// exported it — a dep-jar enum from a resolved Maven dependency was
// rejected as "cannot be a block" even though the build would have
// compiled it fine. The build now passes the classpath in directly.
func TestFix_DepClasspathJarEnumAccepted(t *testing.T) {
	t.Setenv("AIXFY_DEPENDENCY_CLASSPATH", "")
	raw, err := base64.StdEncoding.DecodeString(depenumClassB64)
	if err != nil {
		t.Fatal(err)
	}
	// The jar lives outside the project (like a resolved Maven
	// dependency in the resolver cache), not in deps/.
	jarDir := t.TempDir()
	jarPath := filepath.Join(jarDir, "depenum-1.0.jar")
	zw, err := os.Create(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(zw)
	fw, err := w.Create("com/dep/lib/DepEnum.class")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	zw.Close()

	fs := &services.FileService{Cwd: t.TempDir()}
	// Without the passed classpath (and no env, no deps/) the enum is
	// invisible — the pre-fix behaviour.
	if found := collectDepJarOptionEnums(fs, nil); found["com.dep.lib.DepEnum"] || found["DepEnum"] {
		t.Fatalf("dep-jar enum must not be found without a classpath: %v", found)
	}
	// With the resolved compile classpath passed in, it is found.
	found := collectDepJarOptionEnums(fs, []string{jarPath})
	if !found["com.dep.lib.DepEnum"] || !found["DepEnum"] {
		t.Fatalf("dep-jar enum on the passed classpath not found: %v", found)
	}
	// And the rule accepts it as a block type through ctx.DepClasspath.
	ctx := &SourceContext{
		FS:           fs,
		DepClasspath: []string{jarPath},
		Files:        []SourceFile{{Path: "BrokenComp.java", Lang: "java"}},
		Decls: []blockDecl{
			{Class: "BrokenComp", Kind: "method", Name: "PickDep", ReturnType: "String", Params: []string{"DepEnum"}, File: "BrokenComp.java", Line: 26},
		},
	}
	if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("dep-jar OptionList enum on the passed classpath flagged: %+v", diags)
	}
}
