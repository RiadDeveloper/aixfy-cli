package analyzer

// P2 fix-F repro tests (2026-11-21, T5 8b):
// scanBlocks dropped any method whose return type equalled the class
// name ("constructor, not a block"). But javaMethodRe already requires
// a return type AND a method name, so a real constructor
// ("public Widget(...)") can never match it — the check only ever
// fired for real methods returning the own type, e.g. a factory
// method ("public static Widget create(...)"). Those vanished from
// the analyzer's view entirely (no duplicate-name check, no parameter
// type check), while the processor still emits their blocks.

import (
	"strings"
	"testing"
)

func TestFixF_FactoryMethodReturningOwnTypeScanned(t *testing.T) {
	src := "package com.example.test;\n" +
		"public class Widget extends AndroidNonvisibleComponent {\n" +
		"    @SimpleFunction\n" +
		"    public static Widget create(String name) { return null; }\n" +
		"    @SimpleFunction\n" +
		"    public Widget cloneIt() { return null; }\n" +
		"}\n"
	decls := scanBlocks(SourceFile{Path: "Widget.java", Lang: "java", Lines: strings.Split(src, "\n")})
	names := map[string]string{}
	for _, d := range decls {
		names[d.Name] = d.ReturnType
	}
	if names["create"] != "Widget" {
		t.Fatalf("factory method create() returning the own type must be scanned, got decls %v", decls)
	}
	if names["cloneIt"] != "Widget" {
		t.Fatalf("method cloneIt() returning the own type must be scanned, got decls %v", decls)
	}
}

func TestFixF_ConstructorStillNotABlock(t *testing.T) {
	src := "package com.example.test;\n" +
		"public class Widget extends AndroidNonvisibleComponent {\n" +
		"    public Widget() { super(null); }\n" +
		"    @SimpleFunction\n" +
		"    public String greet() { return \"hi\"; }\n" +
		"}\n"
	decls := scanBlocks(SourceFile{Path: "Widget.java", Lang: "java", Lines: strings.Split(src, "\n")})
	if len(decls) != 1 || decls[0].Name != "greet" {
		t.Fatalf("a constructor must never be scanned as a block; only greet() expected, got %v", decls)
	}
}
