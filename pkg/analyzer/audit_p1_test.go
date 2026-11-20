package analyzer

import (
	"strings"
	"testing"
)

// Round-3 P1-15 follow-up: the processor resolves extension-defined
// Component subclasses dynamically, but the analyzer rejected them
// ("type 'MyComp', which cannot be a block") because yailTypeOK only
// knew MIT's own component packages. The analyzer now collects
// project-source Component subclasses the same way it collects
// OptionList enums.

func p1ComponentFiles() []SourceFile {
	return []SourceFile{{
		Path: "MyComp.java",
		Lang: "java",
		Lines: strings.Split(
			"package com.example.test;\n"+
				"import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;\n"+
				"public class MyComp extends AndroidNonvisibleComponent {\n"+
				"    public MyComp() { super(null); }\n"+
				"}\n"+
				"public class SubComp extends MyComp {\n"+
				"}\n"+
				"public class Plain {\n"+
				"}\n", "\n"),
	}}
}

func TestP1_15_ProjectComponentSubclassCollected(t *testing.T) {
	found := collectProjectComponentTypes(p1ComponentFiles())
	for _, name := range []string{"MyComp", "com.example.test.MyComp", "SubComp", "com.example.test.SubComp"} {
		if !found[name] {
			t.Fatalf("project component %q not collected: %v", name, found)
		}
	}
	if found["Plain"] || found["com.example.test.Plain"] {
		t.Fatalf("plain class must not be collected as a component: %v", found)
	}
}

func TestP1_15_ProjectComponentSubclassAccepted(t *testing.T) {
	comps := collectProjectComponentTypes(p1ComponentFiles())
	empty := map[string]bool{}
	for _, typ := range []string{"MyComp", "com.example.test.MyComp", "SubComp", "List<MyComp>"} {
		if ok, _ := yailTypeOK(typ, "java", nil, empty, comps); !ok {
			t.Fatalf("extension-defined component type %q must be accepted", typ)
		}
	}
	if ok, _ := yailTypeOK("Plain", "java", nil, empty, comps); ok {
		t.Fatalf("plain class must still be rejected as a block type")
	}
}

func TestP1_15_KotlinComponentSubclassCollected(t *testing.T) {
	files := []SourceFile{{
		Path: "MyComp.kt",
		Lang: "kotlin",
		Lines: strings.Split(
			"package com.example.test\n"+
				"class MyComp : AndroidNonvisibleComponent(form)\n"+
				"class Plain\n", "\n"),
	}}
	found := collectProjectComponentTypes(files)
	if !found["MyComp"] || !found["com.example.test.MyComp"] {
		t.Fatalf("Kotlin component subclass not collected: %v", found)
	}
	if found["Plain"] {
		t.Fatalf("plain Kotlin class must not be collected as a component: %v", found)
	}
}
