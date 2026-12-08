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

// FP2-18: a typeless Kotlin @SimpleProperty (type inferred by the
// processor, e.g. `val Count = 5`) must be recorded, not silently
// dropped — and its annotation must not leak onto the next member.
func TestFix_TypelessKotlinProperty(t *testing.T) {
	decls := scanSrc(t, "Foo.kt", "kotlin",
		"package com.x\nclass Foo {\n    @SimpleProperty(description = \"x\")\n    val Count = 5\n    @SimpleFunction(description = \"y\")\n    fun DoThing(): String = \"\"\n}\n")
	if len(decls) != 2 {
		t.Fatalf("want property + method, got %+v", decls)
	}
	if decls[0].Kind != "property" || decls[0].Name != "Count" {
		t.Fatalf("typeless property missed: %+v", decls)
	}
	if decls[1].Kind != "method" || decls[1].Name != "DoThing" {
		t.Fatalf("annotation leaked onto the next method: %+v", decls)
	}
	// A typeless property is a getter with an inferred type: the
	// duplicate rule must not ERROR it as "neither getter nor setter".
	ctx := &SourceContext{Decls: decls}
	if diags := (&DuplicateBlockRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("typeless property flagged: %+v", diags)
	}
	// ... and the return-type rule must skip the unknown type.
	if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("typeless property flagged by return-type rule: %+v", diags)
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
	found, _ := collectDepJarOptionEnums(fs, nil)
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
	if _, ok := parseClassOptionEnum([]byte("not a class file"), nil); ok {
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
	found, _ := collectOptionListEnums(files, nil)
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
	if name, ok := parseClassOptionEnum(renamed, nil); !ok || name != "com.dep.lib.O$Inner" {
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
	found, _ := collectDepJarOptionEnums(fs, nil)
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
	if found, _ := collectDepJarOptionEnums(fs, nil); found["com.dep.lib.DepEnum"] || found["DepEnum"] {
		t.Fatalf("dep-jar enum must not be found without a classpath: %v", found)
	}
	// With the resolved compile classpath passed in, it is found.
	found, _ := collectDepJarOptionEnums(fs, []string{jarPath})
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

// DepOptionEnums gate (speed round): the dependency-jar scan runs
// only when it could change a verdict. A project whose block types
// are all known-good (String, int, ...) and whose source enums
// reference no outside interface must NOT scan — even with a dep-jar
// enum on the classpath — and a second call must reuse the first
// result. A project using the dep-jar enum as a block type MUST
// scan and find it, and a source enum implementing an unknown
// (possibly dep-jar) interface MUST scan too.
func TestFix_DepOptionEnumsGate(t *testing.T) {
	t.Setenv("AIXFY_DEPENDENCY_CLASSPATH", "")
	raw, err := base64.StdEncoding.DecodeString(depenumClassB64)
	if err != nil {
		t.Fatal(err)
	}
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

	// Known-good types only: the scan must be skipped, so the dep
	// enum stays invisible even though it is on the classpath.
	plain := &SourceContext{
		FS:           fs,
		DepClasspath: []string{jarPath},
		Files:        []SourceFile{{Path: "Plain.java", Lang: "java"}},
		Decls: []blockDecl{
			{Class: "Plain", Kind: "method", Name: "Say", ReturnType: "String", Params: []string{"int"}, File: "Plain.java", Line: 1},
		},
	}
	if plain.needsDepOptionEnums() {
		t.Fatal("gate must not trigger the scan for known-good block types")
	}
	enums, ifaces := plain.DepOptionEnums()
	if len(enums) != 0 || len(ifaces) != 0 {
		t.Fatalf("gate skipped the scan but returned non-empty sets: %v %v", enums, ifaces)
	}
	enums2, ifaces2 := plain.DepOptionEnums()
	if len(enums2) != 0 || len(ifaces2) != 0 {
		t.Fatal("second DepOptionEnums call must reuse the cached empty sets")
	}

	// A block type that IS the dep-jar enum: the scan must run.
	usesDep := &SourceContext{
		FS:           fs,
		DepClasspath: []string{jarPath},
		Files:        []SourceFile{{Path: "UsesDep.java", Lang: "java"}},
		Decls: []blockDecl{
			{Class: "UsesDep", Kind: "method", Name: "Pick", ReturnType: "String", Params: []string{"DepEnum"}, File: "UsesDep.java", Line: 1},
		},
	}
	if !usesDep.needsDepOptionEnums() {
		t.Fatal("gate must trigger the scan when a block type could be a dep-jar enum")
	}
	enums, _ = usesDep.DepOptionEnums()
	if !enums["DepEnum"] || !enums["com.dep.lib.DepEnum"] {
		t.Fatalf("scan did not find the dep-jar enum: %v", enums)
	}

	// A source enum implementing an interface from nowhere (neither
	// MIT's OptionList nor a source interface): the scan must run —
	// the interface might be a dep-jar OptionList interface.
	viaDepIface := &SourceContext{
		FS:           fs,
		DepClasspath: []string{jarPath},
		Files: []SourceFile{{
			Path: "ViaDep.java",
			Lang: "java",
			Lines: strings.Split(
				"package com.test.gate;\n"+
					"public enum ViaDep implements com.dep.lib.DepOptions {\n"+
					"    ALPHA(\"alpha\");\n"+
					"    public String toUnderlyingValue() { return \"\"; }\n"+
					"}\n", "\n"),
			Imports: []string{},
		}},
	}
	if !viaDepIface.needsDepOptionEnums() {
		t.Fatal("gate must trigger the scan when a source enum implements an unknown interface")
	}
}

// D18: an enum that implements OptionList through an intermediate
// interface must be recognised — in the project's own sources (Java
// and Kotlin), in a dependency jar, and across the two (a source enum
// implementing a dep-jar intermediate interface). And an enum
// implementing a DIFFERENT package's OptionList must be rejected.
func TestFix_IntermediateInterfaceFromSources(t *testing.T) {
	files := []SourceFile{
		{
			Path: "MyOptions.java",
			Lang: "java",
			Lines: strings.Split(
				"package com.test.d18;\n"+
					"import com.google.appinventor.components.common.OptionList;\n"+
					"public interface MyOptions extends OptionList<String> {\n"+
					"}\n", "\n"),
			Imports: []string{"com.google.appinventor.components.common.OptionList"},
		},
		{
			Path: "Foo.java",
			Lang: "java",
			Lines: strings.Split(
				"package com.test.d18;\n"+
					"public enum Foo implements MyOptions {\n"+
					"    ALPHA(\"alpha\"), BETA(\"beta\");\n"+
					"    public String toUnderlyingValue() { return \"\"; }\n"+
					"}\n", "\n"),
		},
	}
	found, _ := collectOptionListEnums(files, nil)
	if !found["Foo"] || !found["com.test.d18.Foo"] {
		t.Fatalf("enum via intermediate interface not collected: %v", found)
	}
	ctx := &SourceContext{
		Files: files,
		Decls: []blockDecl{
			{Class: "D18Comp", Kind: "method", Name: "PickFoo", ReturnType: "String", Params: []string{"Foo"}, File: "Foo.java", Line: 10},
		},
	}
	if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("enum via intermediate interface flagged: %+v", diags)
	}
}

func TestFix_IntermediateInterfaceFromSourcesKotlin(t *testing.T) {
	files := []SourceFile{
		{
			Path: "MyOptions.kt",
			Lang: "kotlin",
			Lines: strings.Split(
				"package com.test.d18\n"+
					"import com.google.appinventor.components.common.OptionList\n"+
					"interface MyOptions : OptionList<String>\n", "\n"),
			Imports: []string{"com.google.appinventor.components.common.OptionList"},
		},
		{
			Path: "Foo.kt",
			Lang: "kotlin",
			Lines: strings.Split(
				"package com.test.d18\n"+
					"enum class Foo : MyOptions {\n"+
					"    ALPHA, BETA\n"+
					"}\n", "\n"),
		},
	}
	found, _ := collectOptionListEnums(files, nil)
	if !found["Foo"] || !found["com.test.d18.Foo"] {
		t.Fatalf("Kotlin enum via intermediate interface not collected: %v", found)
	}
}

// A different package's OptionList must not count — neither written
// fully-qualified nor imported.
func TestFix_ForeignOptionListRejected(t *testing.T) {
	files := []SourceFile{
		{
			Path: "Bar.java",
			Lang: "java",
			Lines: strings.Split(
				"package com.test.fp;\n"+
					"public enum Bar implements com.other.OptionList<String> {\n"+
					"    ONE(\"one\"), TWO(\"two\");\n"+
					"    public String toUnderlyingValue() { return \"\"; }\n"+
					"}\n", "\n"),
		},
		{
			Path: "Baz.java",
			Lang: "java",
			Lines: strings.Split(
				"package com.test.fp;\n"+
					"import com.other.OptionList;\n"+
					"public enum Baz implements OptionList<String> {\n"+
					"    ONE(\"one\");\n"+
					"    public String toUnderlyingValue() { return \"\"; }\n"+
					"}\n", "\n"),
			Imports: []string{"com.other.OptionList"},
		},
	}
	if found, _ := collectOptionListEnums(files, nil); found["Bar"] || found["Baz"] {
		t.Fatalf("enum implementing a foreign OptionList must not be collected: %v", found)
	}
	ctx := &SourceContext{
		Files: files,
		Decls: []blockDecl{
			{Class: "FpComp", Kind: "method", Name: "PickBar", ReturnType: "String", Params: []string{"Bar"}, File: "Bar.java", Line: 10},
			{Class: "FpComp", Kind: "method", Name: "PickBaz", ReturnType: "String", Params: []string{"Baz"}, File: "Baz.java", Line: 10},
		},
	}
	diags := (&BlockReturnTypeRule{}).Check(ctx)
	if len(diags) != 2 {
		t.Fatalf("both foreign-OptionList enums must be flagged, got %+v", diags)
	}
}

// Class fixtures for the dep-jar walk, compiled with javac against
// AndroidRuntime.jar: com.dep3.lib.MyOpts (an interface extending MIT's
// OptionList) and com.dep3.lib.IndirectEnum (an enum implementing
// MyOpts); com.other.OptionList (a different package's OptionList) and
// com.fp.Bar (an enum implementing it).
const indirectMyOptsClassB64 = "yv66vgAAAD0ACwcAAgEAE2NvbS9kZXAzL2xpYi9NeU9wdHMHAAQBABBqYXZhL2xhbmcvT2JqZWN0BwAGAQAzY29tL2dvb2dsZS9hcHBpbnZlbnRvci9jb21wb25lbnRzL2NvbW1vbi9PcHRpb25MaXN0AQAJU2lnbmF0dXJlAQBbTGphdmEvbGFuZy9PYmplY3Q7TGNvbS9nb29nbGUvYXBwaW52ZW50b3IvY29tcG9uZW50cy9jb21tb24vT3B0aW9uTGlzdDxMamF2YS9sYW5nL1N0cmluZzs+OwEAClNvdXJjZUZpbGUBAAtNeU9wdHMuamF2YQYBAAEAAwABAAUAAAAAAAIABwAAAAIACAAJAAAAAgAK"

const indirectEnumClassB64 = "yv66vgAAAD0APwcAAgEAGWNvbS9kZXAzL2xpYi9JbmRpcmVjdEVudW0JAAEABAwABQAGAQAFQUxQSEEBABtMY29tL2RlcDMvbGliL0luZGlyZWN0RW51bTsJAAEACAwACQAGAQAEQkVUQQkAAQALDAAMAA0BAAckVkFMVUVTAQAcW0xjb20vZGVwMy9saWIvSW5kaXJlY3RFbnVtOwoADwAQBwANDAARABIBAAVjbG9uZQEAFCgpTGphdmEvbGFuZy9PYmplY3Q7CgAUABUHABYMABcAGAEADmphdmEvbGFuZy9FbnVtAQAHdmFsdWVPZgEANShMamF2YS9sYW5nL0NsYXNzO0xqYXZhL2xhbmcvU3RyaW5nOylMamF2YS9sYW5nL0VudW07CgAUABoMABsAHAEABjxpbml0PgEAFihMamF2YS9sYW5nL1N0cmluZztJKVYJAAEAHgwAHwAgAQAFdmFsdWUBABJMamF2YS9sYW5nL1N0cmluZzsKAAEAIgwAIwAkAQARdG9VbmRlcmx5aW5nVmFsdWUBABQoKUxqYXZhL2xhbmcvU3RyaW5nOwgABQgAJwEABWFscGhhCgABACkMABsAKgEAKChMamF2YS9sYW5nL1N0cmluZztJTGphdmEvbGFuZy9TdHJpbmc7KVYIAAkIAC0BAARiZXRhCgABAC8MADAAMQEAByR2YWx1ZXMBAB4oKVtMY29tL2RlcDMvbGliL0luZGlyZWN0RW51bTsHADMBABNjb20vZGVwMy9saWIvTXlPcHRzAQAGdmFsdWVzAQAEQ29kZQEAD0xpbmVOdW1iZXJUYWJsZQEALyhMamF2YS9sYW5nL1N0cmluZzspTGNvbS9kZXAzL2xpYi9JbmRpcmVjdEVudW07AQAJU2lnbmF0dXJlAQAVKExqYXZhL2xhbmcvU3RyaW5nOylWAQAIPGNsaW5pdD4BAAMoKVYBAEJMamF2YS9sYW5nL0VudW08TGNvbS9kZXAzL2xpYi9JbmRpcmVjdEVudW07PjtMY29tL2RlcDMvbGliL015T3B0czsBAApTb3VyY2VGaWxlAQARSW5kaXJlY3RFbnVtLmphdmFAMQABABQAAQAyAARAGQAFAAYAAEAZAAkABgAAABIAHwAgAAAQGgAMAA0AAAAHAAkANAAxAAEANQAAACIAAQAAAAAACrIACrYADsAAD7AAAAABADYAAAAGAAEAAAADAAkAFwA3AAEANQAAACIAAgABAAAAChIBKrgAE8AAAbAAAAABADYAAAAGAAEAAAADAAIAGwAqAAIANQAAACwAAwAEAAAADCorHLcAGSottQAdsQAAAAEANgAAAA4AAwAAAAkABgAKAAsACwA4AAAAAgA5AAEAIwAkAAEANQAAAB0AAQABAAAABSq0AB2wAAAAAQA2AAAABgABAAAADhBBACMAEgABADUAAAAdAAEAAQAAAAUqtgAhsAAAAAEANgAAAAYAAQAAAAMQCgAwADEAAQA1AAAAKQAEAAAAAAARBb0AAVkDsgADU1kEsgAHU7AAAAABADYAAAAGAAEAAAADAAgAOgA7AAEANQAAAEUABQAAAAAAJbsAAVkSJQMSJrcAKLMAA7sAAVkSKwQSLLcAKLMAB7gALrMACrEAAAABADYAAAAOAAMAAAAEAA8ABQAeAAMAAgA4AAAAAgA8AD0AAAACAD4="

const foreignOptionListClassB64 = "yv66vgAAAD0ADAcAAgEAFGNvbS9vdGhlci9PcHRpb25MaXN0BwAEAQAQamF2YS9sYW5nL09iamVjdAEAEXRvVW5kZXJseWluZ1ZhbHVlAQAUKClMamF2YS9sYW5nL09iamVjdDsBAAlTaWduYXR1cmUBAAUoKVRUOwEAKDxUOkxqYXZhL2xhbmcvT2JqZWN0Oz5MamF2YS9sYW5nL09iamVjdDsBAApTb3VyY2VGaWxlAQAPT3B0aW9uTGlzdC5qYXZhBgEAAQADAAAAAAABBAEABQAGAAEABwAAAAIACAACAAcAAAACAAkACgAAAAIACw=="

const foreignBarClassB64 = "yv66vgAAAD0APwcAAgEACmNvbS9mcC9CYXIJAAEABAwABQAGAQADT05FAQAMTGNvbS9mcC9CYXI7CQABAAgMAAkABgEAA1RXTwkAAQALDAAMAA0BAAckVkFMVUVTAQANW0xjb20vZnAvQmFyOwoADwAQBwANDAARABIBAAVjbG9uZQEAFCgpTGphdmEvbGFuZy9PYmplY3Q7CgAUABUHABYMABcAGAEADmphdmEvbGFuZy9FbnVtAQAHdmFsdWVPZgEANShMamF2YS9sYW5nL0NsYXNzO0xqYXZhL2xhbmcvU3RyaW5nOylMamF2YS9sYW5nL0VudW07CgAUABoMABsAHAEABjxpbml0PgEAFihMamF2YS9sYW5nL1N0cmluZztJKVYJAAEAHgwAHwAgAQAFdmFsdWUBABJMamF2YS9sYW5nL1N0cmluZzsKAAEAIgwAIwAkAQARdG9VbmRlcmx5aW5nVmFsdWUBABQoKUxqYXZhL2xhbmcvU3RyaW5nOwgABQgAJwEAA29uZQoAAQApDAAbACoBACgoTGphdmEvbGFuZy9TdHJpbmc7SUxqYXZhL2xhbmcvU3RyaW5nOylWCAAJCAAtAQADdHdvCgABAC8MADAAMQEAByR2YWx1ZXMBAA8oKVtMY29tL2ZwL0JhcjsHADMBABRjb20vb3RoZXIvT3B0aW9uTGlzdAEABnZhbHVlcwEABENvZGUBAA9MaW5lTnVtYmVyVGFibGUBACAoTGphdmEvbGFuZy9TdHJpbmc7KUxjb20vZnAvQmFyOwEACVNpZ25hdHVyZQEAFShMamF2YS9sYW5nL1N0cmluZzspVgEACDxjbGluaXQ+AQADKClWAQBITGphdmEvbGFuZy9FbnVtPExjb20vZnAvQmFyOz47TGNvbS9vdGhlci9PcHRpb25MaXN0PExqYXZhL2xhbmcvU3RyaW5nOz47AQAKU291cmNlRmlsZQEACEJhci5qYXZhQDEAAQAUAAEAMgAEQBkABQAGAABAGQAJAAYAAAASAB8AIAAAEBoADAANAAAABwAJADQAMQABADUAAAAiAAEAAAAAAAqyAAq2AA7AAA+wAAAAAQA2AAAABgABAAAAAwAJABcANwABADUAAAAiAAIAAQAAAAoSASq4ABPAAAGwAAAAAQA2AAAABgABAAAAAwACABsAKgACADUAAAAsAAMABAAAAAwqKxy3ABkqLbUAHbEAAAABADYAAAAOAAMAAAAJAAYACgALAAsAOAAAAAIAOQABACMAJAABADUAAAAdAAEAAQAAAAUqtAAdsAAAAAEANgAAAAYAAQAAAA4QQQAjABIAAQA1AAAAHQABAAEAAAAFKrYAIbAAAAABADYAAAAGAAEAAAADEAoAMAAxAAEANQAAACkABAAAAAAAEQW9AAFZA7IAA1NZBLIAB1OwAAAAAQA2AAAABgABAAAAAwAIADoAOwABADUAAABFAAUAAAAAACW7AAFZEiUDEia3ACizAAO7AAFZEisEEiy3ACizAAe4AC6zAAqxAAAAAQA2AAAADgADAAAABAAPAAUAHgADAAIAOAAAAAIAPAA9AAAAAgA+"

func writeJarClasses(t *testing.T, jarPath string, entries map[string]string) {
	t.Helper()
	zw, err := os.Create(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(zw)
	for name, b64 := range entries {
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			t.Fatal(err)
		}
		fw, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	zw.Close()
}

func TestFix_IndirectEnumFromDepJar(t *testing.T) {
	t.Setenv("AIXFY_DEPENDENCY_CLASSPATH", "")
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "dep3.jar")
	writeJarClasses(t, jarPath, map[string]string{
		"com/dep3/lib/MyOpts.class":       indirectMyOptsClassB64,
		"com/dep3/lib/IndirectEnum.class": indirectEnumClassB64,
		"com/other/OptionList.class":      foreignOptionListClassB64,
		"com/fp/Bar.class":                foreignBarClassB64,
	})

	fs := &services.FileService{Cwd: t.TempDir()}
	enums, ifaces := collectDepJarOptionEnums(fs, []string{jarPath})
	if !enums["com.dep3.lib.IndirectEnum"] || !enums["IndirectEnum"] {
		t.Fatalf("indirect dep-jar enum not found: %v", enums)
	}
	if !ifaces["com.dep3.lib.MyOpts"] || !ifaces["MyOpts"] {
		t.Fatalf("intermediate dep-jar interface not found: %v", ifaces)
	}
	if enums["com.fp.Bar"] || enums["Bar"] {
		t.Fatalf("enum implementing a foreign OptionList must not be found: %v", enums)
	}
	if ifaces["com.other.OptionList"] || ifaces["OptionList"] {
		t.Fatalf("a foreign OptionList interface must not be found: %v", ifaces)
	}

	// The same walk, one class at a time: the indirect enum parses
	// through its intermediate interface, the foreign one does not.
	raw, err := base64.StdEncoding.DecodeString(indirectEnumClassB64)
	if err != nil {
		t.Fatal(err)
	}
	set := scanDepJars([]string{jarPath})
	resolve := func(name string) (classInfo, bool) {
		ci, ok := set.byName[name]
		return ci, ok
	}
	if name, ok := parseClassOptionEnum(raw, resolve); !ok || name != "com.dep3.lib.IndirectEnum" {
		t.Fatalf("indirect enum class did not parse: name=%q ok=%v", name, ok)
	}
	barRaw, err := base64.StdEncoding.DecodeString(foreignBarClassB64)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := parseClassOptionEnum(barRaw, resolve); ok {
		t.Fatalf("enum implementing a foreign OptionList must not parse as an OptionList enum")
	}
	// Without a resolver only direct interfaces are checked, so the
	// indirect enum is missed — the pre-fix behaviour.
	if _, ok := parseClassOptionEnum(raw, nil); ok {
		t.Fatalf("indirect enum must not parse without a resolver (direct-only check)")
	}

	// Mixed case: a source enum implementing the dep-jar intermediate
	// interface is recognised through the dep interface set.
	files := []SourceFile{{
		Path: "Mix.java",
		Lang: "java",
		Lines: strings.Split(
			"package com.test.mix;\n"+
				"public enum Mix implements MyOpts {\n"+
				"    ONE(\"one\");\n"+
				"    public String toUnderlyingValue() { return \"\"; }\n"+
				"}\n", "\n"),
	}}
	if found, _ := collectOptionListEnums(files, ifaces); !found["Mix"] {
		t.Fatalf("source enum implementing a dep-jar intermediate interface not collected: %v", found)
	}
	ctx := &SourceContext{
		FS:           fs,
		DepClasspath: []string{jarPath},
		Files:        files,
		Decls: []blockDecl{
			{Class: "MixComp", Kind: "method", Name: "PickMix", ReturnType: "String", Params: []string{"Mix"}, File: "Mix.java", Line: 10},
			{Class: "MixComp", Kind: "method", Name: "PickIndirect", ReturnType: "String", Params: []string{"IndirectEnum"}, File: "Mix.java", Line: 11},
			{Class: "MixComp", Kind: "method", Name: "PickBar", ReturnType: "String", Params: []string{"Bar"}, File: "Mix.java", Line: 12},
		},
	}
	diags := (&BlockReturnTypeRule{}).Check(ctx)
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "Bar") {
		t.Fatalf("only the foreign-OptionList enum must be flagged, got %+v", diags)
	}
}

// desugar_jdk_libs does NOT make java.time / java.util.stream /
// java.util.function / java.util.Optional work below their API
// level (Batch B2, verified live 2026-11-22): D8 rewrites the
// references to j$.* but bundles no j$ implementations, and the
// j$ classes cannot be bundled into AndroidRuntime.jar, so the
// Min-SDK rule must flag them even when the flag is on — same as
// the APIs the desugar config does not cover (Base64,
// CompletableFuture, java.nio.file, java.lang.invoke). The
// suggestion for the covered ones must say the flag cannot help.
func TestFix_MinSdkDesugarJdkLibs(t *testing.T) {
	cfg := &config.Config{MinSDK: 21, DesugarJdkLibs: true}
	ctx := &SourceContext{Cfg: cfg, Files: []SourceFile{
		{Path: "A.java", Lang: "java", Lines: []string{"package x;", "public class A { java.time.LocalDate d; java.util.stream.Stream<String> s; }"}},
		{Path: "B.java", Lang: "java", Lines: []string{"package x;", "import java.util.Base64;", "public class B { Base64.Encoder e; }"}, Imports: []string{"java.util.Base64"}},
		{Path: "C.java", Lang: "java", Lines: []string{"package x;", "import java.util.concurrent.CompletableFuture;", "public class C { CompletableFuture<String> f; }"}, Imports: []string{"java.util.concurrent.CompletableFuture"}},
	}}
	diags := (&MinSdkApiRule{}).Check(ctx)
	var gotTime, gotStream, got26, got24 bool
	for _, d := range diags {
		if strings.Contains(d.Message, "java.time") {
			gotTime = true
			if !strings.Contains(d.Suggestion, "desugar_jdk_libs") || !strings.Contains(d.Suggestion, "cannot help") {
				t.Fatalf("java.time suggestion must say desugar_jdk_libs cannot help, got %q", d.Suggestion)
			}
		}
		if strings.Contains(d.Message, "java.util.stream") {
			gotStream = true
		}
		if strings.Contains(d.Message, "java.util.Base64") {
			got26 = true
		}
		if strings.Contains(d.Message, "CompletableFuture") {
			got24 = true
		}
	}
	if !gotTime || !gotStream || !got26 || !got24 {
		t.Fatalf("all four APIs must flag below their level even with desugar_jdk_libs on, got %+v", diags)
	}
}
