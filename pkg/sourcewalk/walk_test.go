package sourcewalk

import (
	"os"
	"path/filepath"
	"testing"
)

func writeSrc(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func collect(t *testing.T, srcDir string) []string {
	t.Helper()
	var got []string
	if err := WalkSources(srcDir, func(p string) error {
		got = append(got, p)
		return nil
	}); err != nil {
		t.Fatalf("WalkSources(%s): %v", srcDir, err)
	}
	return got
}

func basenames(paths []string) []string {
	var out []string
	for _, p := range paths {
		out = append(out, filepath.Base(p))
	}
	return out
}

// TestWalkSourcesFollowsSymlinkedDirOutsideSrc (A8R10-01): a source
// file reachable only through a symlinked directory pointing outside
// src/ must be walked — by its logical path under src/ — and exactly
// once. The analyzer's old plain WalkDir never descended into such
// a dir, so a duplicate block name in the component shipped silently
// while the compiler (listSourceFiles) compiled it fine.
func TestWalkSourcesFollowsSymlinkedDirOutsideSrc(t *testing.T) {
	dir := t.TempDir()
	// The component lives outside src/, in a shared-sources dir.
	writeSrc(t, filepath.Join(dir, "extsrc", "PropTest.java"), "package x; class PropTest {}")
	src := filepath.Join(dir, "src")
	pkg := filepath.Join(src, "com", "example", "props", "proptest")
	if err := os.MkdirAll(pkg, 0755); err != nil {
		t.Fatal(err)
	}
	// Shape 1 (A8R10-01): the component's own dir is the symlink.
	if err := os.Symlink("../../../../../extsrc", filepath.Join(pkg, "aaa")); err != nil {
		t.Fatal(err)
	}
	got := collect(t, src)
	if len(got) != 1 || filepath.Base(got[0]) != "PropTest.java" {
		t.Fatalf("shape 1: collected = %v, want exactly [PropTest.java]", got)
	}
	if got[0] != filepath.Join(pkg, "aaa", "PropTest.java") {
		t.Fatalf("shape 1: collected path = %q, want the LOGICAL path through the symlink", got[0])
	}

	// Shape 2 (E8R10-07): a symlinked src/ subdir holding the
	// component (same outside-src/ target, different link name).
	dir2 := t.TempDir()
	writeSrc(t, filepath.Join(dir2, "extsrc", "Dup.java"), "package x; class Dup {}")
	pkg2 := filepath.Join(dir2, "src", "com", "riaddeveloper", "usestest")
	if err := os.MkdirAll(pkg2, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../../extsrc", filepath.Join(pkg2, "linkdir")); err != nil {
		t.Fatal(err)
	}
	got2 := collect(t, filepath.Join(dir2, "src"))
	if len(got2) != 1 || filepath.Base(got2[0]) != "Dup.java" {
		t.Fatalf("shape 2: collected = %v, want exactly [Dup.java]", got2)
	}
	if got2[0] != filepath.Join(pkg2, "linkdir", "Dup.java") {
		t.Fatalf("shape 2: collected path = %q, want the LOGICAL path through the symlink", got2[0])
	}
}

// TestWalkSourcesPrefersRealFileOverSymlink (B8R10-01): when a
// symlinked file and its real target are both walked, the kept path
// must be the REAL file's — whichever order the walk visits them
// in. WalkDir visits in lexical order, so a link whose name sorts
// before its target's (Linked.java -> SymLink.java) used to win,
// and javac rejected it ("class SymLink is public, should be
// declared in a file named SymLink.java"; the Xtend compiler
// likewise produced no Java for the mismatched file). Shapes: link
// sorts before the target (Java, Xtend, Kotlin), real file sorts
// first (control), and two links to the same file with no real file
// under src/ (collapses to one — the first link, nothing better
// exists).
func TestWalkSourcesPrefersRealFileOverSymlink(t *testing.T) {
	linkFirst := func(t *testing.T, realName, linkName, ext string) {
		t.Helper()
		dir := t.TempDir()
		pkg := filepath.Join(dir, "src", "com", "example")
		writeSrc(t, filepath.Join(pkg, realName), "package x; class Foo {}")
		if err := os.Symlink(realName, filepath.Join(pkg, linkName)); err != nil {
			t.Fatal(err)
		}
		got := collect(t, filepath.Join(dir, "src"))
		if len(got) != 1 {
			t.Fatalf("%s + %s: collected = %v, want exactly 1 file", realName, linkName, got)
		}
		if filepath.Base(got[0]) != realName {
			t.Fatalf("%s + %s: collected = %v, want the REAL file %s, not the symlink", realName, linkName, got, realName)
		}
	}
	linkFirst(t, "SymLink.java", "Linked.java", ".java")
	linkFirst(t, "LinkX.xtend", "ALink.xtend", ".xtend")
	linkFirst(t, "LinkK.kt", "ALink.kt", ".kt")

	// Control: real file sorts first — the real path won even
	// before the fix, and must keep winning.
	dir := t.TempDir()
	pkg := filepath.Join(dir, "src", "com", "example")
	writeSrc(t, filepath.Join(pkg, "SymLink.java"), "package x; class SymLink {}")
	if err := os.Symlink("SymLink.java", filepath.Join(pkg, "ZLinked.java")); err != nil {
		t.Fatal(err)
	}
	got := collect(t, filepath.Join(dir, "src"))
	if len(got) != 1 || filepath.Base(got[0]) != "SymLink.java" {
		t.Fatalf("control: collected = %v, want exactly [SymLink.java]", got)
	}

	// Two links, no real file under src/: exactly one collection.
	dir2 := t.TempDir()
	writeSrc(t, filepath.Join(dir2, "real", "Foo.java"), "package x; class Foo {}")
	src2 := filepath.Join(dir2, "src")
	if err := os.MkdirAll(src2, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real/Foo.java", filepath.Join(src2, "a.java")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real/Foo.java", filepath.Join(src2, "b.java")); err != nil {
		t.Fatal(err)
	}
	got2 := collect(t, src2)
	if len(got2) != 1 {
		t.Fatalf("two links: collected = %v, want exactly 1 file", got2)
	}
}

// TestWalkSourcesSymlinkCycleTerminates (A8R7-01): an A<->B symlink
// cycle under src/ must terminate and yield each real file once.
func TestWalkSourcesSymlinkCycleTerminates(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	writeSrc(t, filepath.Join(src, "A", "Foo.java"), "package x; class Foo {}")
	writeSrc(t, filepath.Join(src, "B", "Bar.java"), "package x; class Bar {}")
	if err := os.Symlink("../B", filepath.Join(src, "A", "toB")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../A", filepath.Join(src, "B", "toA")); err != nil {
		t.Fatal(err)
	}
	got := collect(t, src)
	if len(got) != 2 {
		t.Fatalf("cycle: collected = %v, want exactly [Foo.java Bar.java]", basenames(got))
	}
}

// TestWalkSourcesBrokenSymlinkKept: a broken symlinked source file
// keeps its logical path, so the compiler fails loudly on it instead
// of the file being silently dropped.
func TestWalkSourcesBrokenSymlinkKept(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("Missing.java", filepath.Join(src, "Broken.java")); err != nil {
		t.Fatal(err)
	}
	got := collect(t, src)
	if len(got) != 1 || filepath.Base(got[0]) != "Broken.java" {
		t.Fatalf("broken link: collected = %v, want exactly [Broken.java]", got)
	}
}

// TestWalkSourcesDanglingDirSymlinkSkipped: a symlinked directory
// whose target cannot be resolved is skipped silently — os.Stat
// fails, so it never reaches the resolve-and-recurse branch, and a
// dir link carries no source extension to collect. That is the
// behaviour listSourceFiles always had (only a broken FILE symlink
// with a source extension is kept, so the compiler fails loudly on
// it); this test pins it so a future change does not silently turn
// the skip into an error, or vice versa.
func TestWalkSourcesDanglingDirSymlinkSkipped(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../nowhere", filepath.Join(src, "dangling")); err != nil {
		t.Fatal(err)
	}
	got := collect(t, src)
	if len(got) != 0 {
		t.Fatalf("dangling symlinked dir: collected = %v, want none", got)
	}
}
