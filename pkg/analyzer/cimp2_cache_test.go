package analyzer

import (
	"aixfy/pkg/blocks"
	"aixfy/pkg/services"
	"os"
	"path/filepath"
	"testing"
)

// C-IMP-2: the component source lookup is cached per Check call, so a
// component with several properties resolves each property to its own
// line from one walk + read of the file — and a member-less lookup
// still points at the class line.
func TestCImp2_SourceCacheResolvesEachProperty(t *testing.T) {
	dir := t.TempDir()
	src := "package com.example;\n" +
		"public class Foo extends AndroidNonvisibleComponent {\n" +
		"    public Foo() {}\n" +
		"    public String alpha() { return \"\"; }\n" +
		"    public void helper() {}\n" +
		"    public String beta() { return \"\"; }\n" +
		"}\n"
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "Foo.java"), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	fs := &services.FileService{Cwd: dir}
	comps := []blocks.ComponentMetadata{{
		Name: "Foo",
		BlockProperties: []blocks.ComponentProperty{
			{Name: "alpha"},
			{Name: "beta"},
		},
	}}
	diags := (&PropertyAlignmentRule{}).Check(fs, nil, comps, nil)
	if len(diags) != 2 {
		t.Fatalf("expected 2 lowercase-property warnings, got %+v", diags)
	}
	if diags[0].File != "src/Foo.java:4" {
		t.Fatalf("alpha must point at its method line, got %q", diags[0].File)
	}
	if diags[1].File != "src/Foo.java:6" {
		t.Fatalf("beta must point at its method line, got %q", diags[1].File)
	}
	// Member-less lookup points at the class declaration line.
	cache := newComponentSourceCache(fs)
	if got := cache.ref("Foo", ""); got != "src/Foo.java:2" {
		t.Fatalf("class ref must be src/Foo.java:2, got %q", got)
	}
	if got := cache.ref("Nope", ""); got != "" {
		t.Fatalf("unknown component must resolve to empty, got %q", got)
	}
	// The lookup is memoized: deleting the file after the first
	// resolve still returns the cached line. Without the cache the
	// re-walk would find nothing and return "".
	if got := cache.ref("Foo", "alpha"); got != "src/Foo.java:4" {
		t.Fatalf("alpha must resolve to src/Foo.java:4, got %q", got)
	}
	if err := os.Remove(filepath.Join(dir, "src", "Foo.java")); err != nil {
		t.Fatal(err)
	}
	if got := cache.ref("Foo", "alpha"); got != "src/Foo.java:4" {
		t.Fatalf("cached alpha must survive the file being deleted, got %q", got)
	}
}
