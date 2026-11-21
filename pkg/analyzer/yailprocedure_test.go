package analyzer

import (
	"strings"
	"testing"
)

// YailProcedure is a blocks procedure passed into an extension method
// as a callback: the processor maps it to the "procedure" YAIL type
// (MIT's ComponentProcessor has the same branch, returning
// "procedure", but compares the TypeMirror with a String, so it is
// dead code there). The analyzer must accept it — simple name and
// fully-qualified, Java and Kotlin — or a method taking a procedure
// would be flagged before it ever reached the processor.
func TestYailProcedure_ParamAccepted(t *testing.T) {
	for _, typ := range []string{
		"YailProcedure",
		"com.google.appinventor.components.runtime.util.YailProcedure",
	} {
		for _, lang := range []string{"java", "kotlin"} {
			if ok, reason := yailTypeOK(typ, lang, nil, map[string]bool{}, nil); !ok {
				t.Fatalf("yailTypeOK(%q, %q) rejected: %s", typ, lang, reason)
			}
		}
	}
	// Spelled fully-qualified through an import, and as a return type:
	// the processor maps the type the same way in both positions, and
	// MIT's javaTypeToYailType does not restrict it to parameters.
	imports := []string{"com.google.appinventor.components.runtime.util.YailProcedure"}
	if ok, reason := yailTypeOK("YailProcedure", "java", imports, map[string]bool{}, nil); !ok {
		t.Fatalf("imported YailProcedure rejected: %s", reason)
	}
	if ok, reason := yailTypeOK("YailProcedure", "java", nil, map[string]bool{}, nil); !ok {
		t.Fatalf("YailProcedure return rejected: %s", reason)
	}
}

// End to end through the scanned declarations: a method taking a
// YailProcedure parameter (plus a normal one) must produce no
// block-type diagnostic, while a genuinely bad type next to it still
// does — the new case must not open a hole for other types.
func TestYailProcedure_MethodPassesBlockTypeRule(t *testing.T) {
	decls := scanSrc(t, "YailProc.java", "java",
		"package com.x;\nimport com.google.appinventor.components.runtime.util.YailProcedure;\n"+
			"public class YailProc extends AndroidNonvisibleComponent {\n"+
			"    @SimpleFunction(description = \"x\")\n"+
			"    public void RunTwice(YailProcedure callback, int times) {}\n"+
			"}\n")
	if len(decls) != 1 || len(decls[0].Params) != 2 || decls[0].Params[0] != "YailProcedure" {
		t.Fatalf("expected 1 decl with a YailProcedure param, got %+v", decls)
	}
	ctx := &SourceContext{
		Files: []SourceFile{{Path: "YailProc.java", Lang: "java",
			Lines: strings.Split("package com.x;\n", "\n")}},
		Decls: decls,
	}
	if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("YailProcedure parameter flagged: %+v", diags)
	}

	// Same method, but with a HashMap parameter instead: still rejected.
	bad := scanSrc(t, "Bad.java", "java",
		"package com.x;\npublic class Bad extends AndroidNonvisibleComponent {\n"+
			"    @SimpleFunction(description = \"x\")\n"+
			"    public void RunTwice(java.util.HashMap<String,String> m, int times) {}\n"+
			"}\n")
	ctxBad := &SourceContext{
		Files: []SourceFile{{Path: "Bad.java", Lang: "java"}},
		Decls: bad,
	}
	if diags := (&BlockReturnTypeRule{}).Check(ctxBad); len(diags) == 0 {
		t.Fatalf("HashMap parameter must still be rejected next to a YailProcedure change")
	}
}

// A @SimpleProperty of type YailProcedure — a getter returning it and
// a setter taking it — must pass the block-type rule too: the
// property path in the processor (Property.kt) maps the type through
// the same yailTypeOf as method parameters, and the analyzer checks
// property getters/setters through the same yailTypeOK.
func TestYailProcedure_PropertyPassesBlockTypeRule(t *testing.T) {
	decls := scanSrc(t, "YailProp.java", "java",
		"package com.x;\nimport com.google.appinventor.components.runtime.util.YailProcedure;\n"+
			"public class YailProp extends AndroidNonvisibleComponent {\n"+
			"    @SimpleProperty(description = \"x\")\n"+
			"    public YailProcedure OnDone() { return null; }\n"+
			"    @SimpleProperty(description = \"x\")\n"+
			"    public void OnDone(YailProcedure callback) {}\n"+
			"}\n")
	if len(decls) != 2 {
		t.Fatalf("expected 2 property decls (getter + setter), got %+v", decls)
	}
	for _, d := range decls {
		if d.Kind != "property" {
			t.Fatalf("expected property decls, got kind %q: %+v", d.Kind, d)
		}
	}
	ctx := &SourceContext{
		Files: []SourceFile{{Path: "YailProp.java", Lang: "java",
			Imports: []string{"com.google.appinventor.components.runtime.util.YailProcedure"},
			Lines:   strings.Split("package com.x;\n", "\n")}},
		Decls: decls,
	}
	if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("YailProcedure property flagged: %+v", diags)
	}

	// Same property, but with a HashMap type instead: still rejected.
	bad := scanSrc(t, "BadProp.java", "java",
		"package com.x;\npublic class BadProp extends AndroidNonvisibleComponent {\n"+
			"    @SimpleProperty(description = \"x\")\n"+
			"    public java.util.HashMap<String,String> Data() { return null; }\n"+
			"}\n")
	ctxBad := &SourceContext{
		Files: []SourceFile{{Path: "BadProp.java", Lang: "java"}},
		Decls: bad,
	}
	if diags := (&BlockReturnTypeRule{}).Check(ctxBad); len(diags) == 0 {
		t.Fatalf("HashMap property must still be rejected next to a YailProcedure change")
	}
}
