package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

// TestDeduplicateClasspathJarsKeepsUniqueClasses: the dedup must
// drop a jar only when EVERY class in it is already on the
// classpath. The old rule dropped any jar with a single duplicate
// class, which silently lost unique classes — runtime/
// annotations.jar shares most classes with AndroidRuntime.jar but is
// the only jar carrying the short annotations Component/Designer/
// Event/Function/Property, so R8 failed every short-annotation build
// with "Missing class ...annotations.Component" (J04, 2026-11-22).
// (A-IMP-1: the old second pass deduplicateStrictClasspathJars did
// exactly this same check, so it was merged into this one function;
// this test now exercises the single pass.)
func TestDeduplicateClasspathJarsKeepsUniqueClasses(t *testing.T) {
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

	kept := bc.deduplicateClasspathJars([]string{jarA, jarB, jarC})
	if len(kept) != 2 {
		t.Fatalf("dedup kept %d jars, want 2 (A and B); got %v", len(kept), kept)
	}
	if kept[0] != jarA || kept[1] != jarB {
		t.Fatalf("dedup kept %v, want [%s %s]", kept, jarA, jarB)
	}

	// A jar with no overlap at all is always kept.
	jarD := makeTestClassJar(t, "com/example/OnlyHere.class")
	kept = bc.deduplicateClasspathJars([]string{jarA, jarD})
	if len(kept) != 2 {
		t.Fatalf("dedup kept %d jars, want 2 (A and D); got %v", len(kept), kept)
	}
}

// TestTrimOverlappingClasspathJars: a partially-overlapping jar is
// rewritten to its unique classes only (R8 rejects any duplicate
// class on the classpath, so keeping it whole fails the build, and
// dropping it whole loses the unique classes). A fully-shadowed jar
// is dropped; a jar with no overlap is passed through untouched.
func TestTrimOverlappingClasspathJars(t *testing.T) {
	bc := newTestBuildCommand()
	tmp := t.TempDir()
	jarA := makeTestClassJar(t,
		"com/google/appinventor/components/annotations/SimpleFunction.class",
		"com/google/appinventor/components/annotations/SimpleProperty.class",
	)
	jarB := makeTestClassJar(t,
		"com/google/appinventor/components/annotations/SimpleFunction.class",
		"com/google/appinventor/components/annotations/Component.class",
		"com/google/appinventor/components/annotations/Designer.class",
	)
	jarC := makeTestClassJar(t,
		"com/google/appinventor/components/annotations/SimpleFunction.class",
	)
	jarD := makeTestClassJar(t, "com/example/OnlyHere.class")

	// makeTestClassJar writes only class entries; add a non-class
	// entry to B by hand so the test proves non-class entries survive
	// the trim. (The helper creates a fresh jar per call, so rebuild
	// B here with the extra entry.) The class bytes match jar A's
	// ("fake-class-bytes", as makeTestClassJar writes): the shared
	// class is byte-identical here, so no differing-bytes warning
	// fires — that behaviour is covered by
	// TestTrimOverlappingClasspathJarsWarnsOnDifferingBytes.
	jarB = makeTestJarWithEntries(t, map[string]string{
		"com/google/appinventor/components/annotations/SimpleFunction.class": "fake-class-bytes",
		"com/google/appinventor/components/annotations/Component.class":      "fake-class-bytes",
		"com/google/appinventor/components/annotations/Designer.class":       "fake-class-bytes",
		"META-INF/MANIFEST.MF": "Manifest-Version: 1.0\n",
	})

	out, err := bc.trimOverlappingClasspathJars([]string{jarA, jarB, jarC, jarD}, tmp)
	if err != nil {
		t.Fatalf("trim: %v", err)
	}
	if len(out) != 3 {
		t.Fatalf("trim returned %d jars, want 3 (A, trimmed B, D); got %v", len(out), out)
	}
	if out[0] != jarA {
		t.Fatalf("first jar changed: got %s, want %s", out[0], jarA)
	}
	if out[1] == jarB {
		t.Fatalf("partially-overlapping jar was not trimmed")
	}
	if out[2] != jarD {
		t.Fatalf("no-overlap jar changed: got %s, want %s", out[2], jarD)
	}
	// The trimmed jar holds exactly the unique classes + the manifest.
	classes := jarClassNames(t, out[1])
	want := map[string]bool{
		"com/google/appinventor/components/annotations/Component.class": true,
		"com/google/appinventor/components/annotations/Designer.class":  true,
		"META-INF/MANIFEST.MF": true,
	}
	if len(classes) != len(want) {
		t.Fatalf("trimmed jar holds %v, want %v", classes, want)
	}
	for _, c := range classes {
		if !want[c] {
			t.Fatalf("trimmed jar holds unexpected entry %s (want %v)", c, want)
		}
	}
}

func makeTestJarWithEntries(t *testing.T, entries map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.jar")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create test jar: %v", err)
	}
	zw := zip.NewWriter(f)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create entry %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("write entry %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close test jar: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close test jar file: %v", err)
	}
	return path
}

func jarClassNames(t *testing.T, path string) []string {
	t.Helper()
	r, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open jar %s: %v", path, err)
	}
	defer r.Close()
	var names []string
	for _, f := range r.File {
		if !f.FileInfo().IsDir() {
			names = append(names, f.Name)
		}
	}
	return names
}
