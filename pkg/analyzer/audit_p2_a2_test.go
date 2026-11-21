package analyzer

import (
	"strings"
	"testing"
)

// P2 fix A2-1 (T5 8a): the Kotlin class regex could not parse past a
// primary constructor, so `class Foo(container: ...) :
// AndroidNonvisibleComponent(...)` yielded super == "" and the
// component type was never collected — the analyzer then rejected a
// method returning the component's own type ("type 'ShortAnnotKt',
// which cannot be a block"). The scaffolded Kotlin template itself
// (create.go getExtensionTempKt) uses a primary constructor, so every
// Kotlin component was affected.

func TestP2_A2_KotlinPrimaryConstructorComponentCollected(t *testing.T) {
	files := []SourceFile{{
		Path: "ShortAnnotKt.kt",
		Lang: "kotlin",
		Lines: strings.Split(
			"package com.example.shortannotkt\n"+
				"class ShortAnnotKt(\n"+
				"    private val container: ComponentContainer\n"+
				") : AndroidNonvisibleComponent(container.`$form`()) {\n"+
				"    fun Self(): ShortAnnotKt { return this }\n"+
				"}\n"+
				"class PlainWithCtor(val x: Int)\n", "\n"),
	}}
	found := collectProjectComponentTypes(files)
	if !found["ShortAnnotKt"] || !found["com.example.shortannotkt.ShortAnnotKt"] {
		t.Fatalf("Kotlin primary-constructor component not collected: %v", found)
	}
	if found["PlainWithCtor"] {
		t.Fatalf("plain Kotlin class with a constructor must not be collected as a component: %v", found)
	}
	// The collected type must be accepted as a block return type.
	comps := found
	empty := map[string]bool{}
	if ok, _ := yailTypeOK("ShortAnnotKt", "kotlin", nil, empty, comps); !ok {
		t.Fatalf("extension-defined Kotlin component type must be accepted as a block type")
	}
}

func TestP2_A2_KotlinClassHeaderVariants(t *testing.T) {
	files := []SourceFile{{
		Path: "Variants.kt",
		Lang: "kotlin",
		Lines: strings.Split(
			"package com.example.test\n"+
				// Generic type parameters + primary constructor.
				"class Gen<T>(val x: T) : AndroidNonvisibleComponent(form)\n"+
				// Annotation + explicit constructor keyword.
				"class Injected @Inject constructor(val c: ComponentContainer) : AndroidNonvisibleComponent(c.`$form`())\n"+
				// Default value containing nested parens in the constructor.
				"class Defaults(x: Int = f(1)) : AndroidNonvisibleComponent(form)\n"+
				// No constructor at all (pre-existing shape, must keep working).
				"class NoCtor : AndroidNonvisibleComponent(form)\n"+
				// Plain class with a constructor: not a component.
				"class Plain(val x: Int)\n", "\n"),
	}}
	found := collectProjectComponentTypes(files)
	for _, name := range []string{"Gen", "Injected", "Defaults", "NoCtor"} {
		if !found[name] {
			t.Fatalf("Kotlin component %q not collected: %v", name, found)
		}
	}
	if found["Plain"] {
		t.Fatalf("plain Kotlin class must not be collected as a component: %v", found)
	}
}
