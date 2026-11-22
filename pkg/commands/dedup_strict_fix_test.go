package commands

import (
	"testing"
)

// TestDeduplicateStrictClasspathJarsKeepsUniqueClasses: the strict
// dedup must drop a jar only when EVERY class in it is already on the
// classpath. The old rule dropped any jar with a single duplicate
// class, which silently lost unique classes — lib/appinventor/
// annotations.jar shares most classes with AndroidRuntime.jar but is
// the only jar carrying the short annotations Component/Designer/
// Event/Function/Property, so R8 failed every short-annotation build
// with "Missing class ...annotations.Component" (J04, 2026-11-22).
func TestDeduplicateStrictClasspathJarsKeepsUniqueClasses(t *testing.T) {
	bc := newTestBuildCommand()
	// Jar A: the "AndroidRuntime" side — long annotations + runtime.
	jarA := makeTestClassJar(t,
		"com/google/appinventor/components/annotations/SimpleFunction.class",
		"com/google/appinventor/components/annotations/SimpleProperty.class",
		"com/google/appinventor/components/runtime/AndroidNonvisibleComponent.class",
	)
	// Jar B: the "annotations.jar" side — same long annotations PLUS
	// the short ones, which exist nowhere else. Must be KEPT.
	jarB := makeTestClassJar(t,
		"com/google/appinventor/components/annotations/SimpleFunction.class",
		"com/google/appinventor/components/annotations/SimpleProperty.class",
		"com/google/appinventor/components/annotations/Component.class",
		"com/google/appinventor/components/annotations/Designer.class",
		"com/google/appinventor/components/annotations/Event.class",
		"com/google/appinventor/components/annotations/Function.class",
		"com/google/appinventor/components/annotations/Property.class",
	)
	// Jar C: fully shadowed by A — every class already seen. Dropped.
	jarC := makeTestClassJar(t,
		"com/google/appinventor/components/annotations/SimpleFunction.class",
	)

	kept := bc.deduplicateStrictClasspathJars([]string{jarA, jarB, jarC})
	if len(kept) != 2 {
		t.Fatalf("strict dedup kept %d jars, want 2 (A and B); got %v", len(kept), kept)
	}
	if kept[0] != jarA || kept[1] != jarB {
		t.Fatalf("strict dedup kept %v, want [%s %s]", kept, jarA, jarB)
	}

	// A jar with no overlap at all is always kept.
	jarD := makeTestClassJar(t, "com/example/OnlyHere.class")
	kept = bc.deduplicateStrictClasspathJars([]string{jarA, jarD})
	if len(kept) != 2 {
		t.Fatalf("strict dedup kept %d jars, want 2 (A and D); got %v", len(kept), kept)
	}
}
