package commands

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// `aixfy diff` tests: fixture .aix pairs built here in the test —
// an added block, a removed block, a changed signature, a version
// bump, classes added/removed in each jar, size-delta signs, and
// identical files reporting no differences.

// writeDiffFixture writes a minimal .aix with the given
// components.json document, a classes.jar dex defining dexClasses
// and a files/AndroidRuntime.jar holding runtimeClasses (either jar
// omitted when its list is nil), plus any extra entries (path ->
// content, under the package dir).
func writeDiffFixture(t *testing.T, path, componentsJSON string, dexClasses, runtimeClasses []string, extra map[string][]byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	add := func(name string, content []byte) {
		t.Helper()
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	add(checkFixturePkg+"/components.json", []byte(componentsJSON))
	if dexClasses != nil {
		add(checkFixturePkg+"/classes.jar", buildJarBytes(t, map[string][]byte{
			"classes.dex": buildTestDex(t, dexClasses, nil),
		}))
	}
	if runtimeClasses != nil {
		entries := make(map[string][]byte, len(runtimeClasses))
		for _, c := range runtimeClasses {
			entries[strings.ReplaceAll(c, ".", "/")+".class"] = []byte{0xCA, 0xFE}
		}
		add(checkFixturePkg+"/files/AndroidRuntime.jar", buildJarBytes(t, entries))
	}
	for name, content := range extra {
		add(checkFixturePkg+"/"+name, content)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

const diffOldComponents = `[{"name":"DiffTest","type":"com.example.check.DiffTest","version":"1",
"methods":[
{"name":"Old","params":[],"returnType":"void","description":"d"},
{"name":"Changed","params":[{"name":"a","type":"number"}],"returnType":"void","description":"d"}],
"events":[{"name":"Fired","params":[],"description":"d"}],
"blockProperties":[{"name":"Title","type":"text","rw":"read-write","description":"d"}]}]`

const diffNewComponents = `[{"name":"DiffTest","type":"com.example.check.DiffTest","version":"2",
"methods":[
{"name":"New","params":[],"returnType":"void","description":"d"},
{"name":"Changed","params":[{"name":"a","type":"number"},{"name":"b","type":"text"}],"returnType":"void","description":"d"}],
"events":[{"name":"Fired","params":[],"description":"d"},{"name":"Started","params":[],"description":"d"}],
"blockProperties":[{"name":"Title","type":"text","rw":"read-write","description":"d"}]}]`

func diffFixturePair(t *testing.T) (oldAix, newAix string) {
	t.Helper()
	dir := t.TempDir()
	oldAix = filepath.Join(dir, "old.aix")
	newAix = filepath.Join(dir, "new.aix")
	dexOld := []string{"com.example.check.DiffTest", "com.example.check.Gone"}
	dexNew := []string{"com.example.check.DiffTest", "com.example.check.Added"}
	rtOld := []string{"com.example.check.DiffTest", "com.example.check.Helper"}
	rtNew := []string{"com.example.check.DiffTest", "com.example.check.Helper", "com.example.check.Extra"}
	writeDiffFixture(t, oldAix, diffOldComponents, dexOld, rtOld, nil)
	writeDiffFixture(t, newAix, diffNewComponents, dexNew, rtNew, map[string][]byte{
		"assets/big.bin": bytes.Repeat([]byte{0x61}, 5000),
	})
	return oldAix, newAix
}

func diffBlock(t *testing.T, r *diffResult, component, kind, name, change string) diffBlockChange {
	t.Helper()
	for _, b := range r.blocks {
		if b.Component == component && b.Kind == kind && b.Name == name {
			if b.Change != change {
				t.Fatalf("block %s %s %s: change = %q, want %q (blocks: %+v)", component, kind, name, b.Change, change, r.blocks)
			}
			return b
		}
	}
	t.Fatalf("no %s block %q of %s in %+v", change, name, component, r.blocks)
	return diffBlockChange{}
}

func diffClass(t *testing.T, r *diffResult, jar, name, change string) {
	t.Helper()
	for _, c := range r.classes {
		if c.Jar == jar && c.Name == name && c.Change == change {
			return
		}
	}
	t.Fatalf("no %s class %q in %s in %+v", change, name, jar, r.classes)
}

func TestDiff_BlocksAddedRemovedChanged(t *testing.T) {
	oldAix, newAix := diffFixturePair(t)
	r, err := diffAix(oldAix, newAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	// Added: method New, event Started.
	diffBlock(t, r, "DiffTest", "method", "New", "added")
	diffBlock(t, r, "DiffTest", "event", "Started", "added")
	// Removed: method Old.
	diffBlock(t, r, "DiffTest", "method", "Old", "removed")
	// Changed: method Changed gained a parameter.
	changed := diffBlock(t, r, "DiffTest", "method", "Changed", "changed")
	if changed.Old != "Changed(a: number): void" {
		t.Fatalf("Changed old signature = %q, want %q", changed.Old, "Changed(a: number): void")
	}
	if changed.New != "Changed(a: number, b: text): void" {
		t.Fatalf("Changed new signature = %q, want %q", changed.New, "Changed(a: number, b: text): void")
	}
	// Unchanged: event Fired and property Title must not appear.
	for _, b := range r.blocks {
		if b.Name == "Fired" || b.Name == "Title" {
			t.Fatalf("unchanged block %q reported as a change: %+v", b.Name, b)
		}
	}
	// Exactly four block changes, no more, no fewer.
	if len(r.blocks) != 4 {
		t.Fatalf("blocks = %+v, want exactly the 4 changes", r.blocks)
	}
}

func TestDiff_CategoryChangeListed(t *testing.T) {
	dir := t.TempDir()
	oldAix := filepath.Join(dir, "old.aix")
	newAix := filepath.Join(dir, "new.aix")
	dex := []string{"com.example.check.DiffTest"}
	writeDiffFixture(t, oldAix, `[{"name":"DiffTest","type":"com.example.check.DiffTest","version":"1","categoryString":"EXTENSION"}]`, dex, dex, nil)
	writeDiffFixture(t, newAix, `[{"name":"DiffTest","type":"com.example.check.DiffTest","version":"1","categoryString":"LAYOUT"}]`, dex, dex, nil)
	r, err := diffAix(oldAix, newAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	if len(r.components) != 1 {
		t.Fatalf("components = %+v, want the one DiffTest diff", r.components)
	}
	d := r.components[0]
	if d.OldCategory != "EXTENSION" || d.NewCategory != "LAYOUT" {
		t.Fatalf("categories = %q -> %q, want EXTENSION -> LAYOUT", d.OldCategory, d.NewCategory)
	}
	if len(r.blocks) != 0 {
		t.Fatalf("blocks = %+v, want none — only the category changed", r.blocks)
	}
	var buf bytes.Buffer
	printDiffResult(&buf, r)
	if !strings.Contains(buf.String(), "category EXTENSION -> LAYOUT") {
		t.Fatalf("printed summary does not name the category change:\n%s", buf.String())
	}
}

func TestDiff_VersionBumpListed(t *testing.T) {
	oldAix, newAix := diffFixturePair(t)
	r, err := diffAix(oldAix, newAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	if len(r.components) != 1 {
		t.Fatalf("components = %+v, want the one DiffTest diff", r.components)
	}
	d := r.components[0]
	if d.OldVersion != "1" || d.NewVersion != "2" {
		t.Fatalf("versions = %q -> %q, want 1 -> 2", d.OldVersion, d.NewVersion)
	}
	if !d.Bumped {
		t.Fatalf("Bumped = false, want true for 1 -> 2")
	}
	var buf bytes.Buffer
	printDiffResult(&buf, r)
	if !strings.Contains(buf.String(), "version 1 -> 2") {
		t.Fatalf("printed summary does not name the version change:\n%s", buf.String())
	}
}

func TestDiff_ClassesAddedRemoved(t *testing.T) {
	oldAix, newAix := diffFixturePair(t)
	r, err := diffAix(oldAix, newAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	if len(r.warnings) != 0 {
		t.Fatalf("warnings = %v, want none — both jars are readable", r.warnings)
	}
	// Dex jar: Gone removed, Added added; DiffTest untouched.
	diffClass(t, r, "classes.jar", "com.example.check.Gone", "removed")
	diffClass(t, r, "classes.jar", "com.example.check.Added", "added")
	// Runtime jar: Extra added, nothing removed.
	diffClass(t, r, "files/AndroidRuntime.jar", "com.example.check.Extra", "added")
	for _, c := range r.classes {
		if c.Jar == "files/AndroidRuntime.jar" && c.Change == "removed" {
			t.Fatalf("unexpected runtime removal: %+v", c)
		}
		if c.Name == "com.example.check.DiffTest" || c.Name == "com.example.check.Helper" {
			t.Fatalf("unchanged class %q reported as a change: %+v", c.Name, c)
		}
	}
	if len(r.classes) != 3 {
		t.Fatalf("classes = %+v, want exactly the 3 changes", r.classes)
	}
}

func TestDiff_SizeDeltaSign(t *testing.T) {
	oldAix, newAix := diffFixturePair(t)
	r, err := diffAix(oldAix, newAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	if r.newSize <= r.oldSize {
		t.Fatalf("new size %d <= old size %d, want the new .aix bigger (it carries the 5000 B asset)", r.newSize, r.oldSize)
	}
	delta := formatSignedDiff(r.newSize - r.oldSize)
	if !strings.HasPrefix(delta, "+") {
		t.Fatalf("size delta = %q, want a leading +", delta)
	}
	// The added asset lands in the assets/ group.
	found := false
	for _, g := range r.groups {
		if g.Name == "assets/" {
			found = true
			if g.Old != 0 || g.New != 5000 {
				t.Fatalf("assets/ group = %d -> %d, want 0 -> 5000", g.Old, g.New)
			}
		}
	}
	if !found {
		t.Fatalf("no assets/ group delta in %+v", r.groups)
	}
	// The other way round: shrinking must show a negative delta.
	dir := t.TempDir()
	big := filepath.Join(dir, "big.aix")
	small := filepath.Join(dir, "small.aix")
	writeDiffFixture(t, big, diffOldComponents, nil, nil, map[string][]byte{
		"assets/big.bin": bytes.Repeat([]byte{0x61}, 5000),
	})
	writeDiffFixture(t, small, diffOldComponents, nil, nil, nil)
	r2, err := diffAix(big, small)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	if r2.newSize >= r2.oldSize {
		t.Fatalf("new size %d >= old size %d, want the new .aix smaller", r2.newSize, r2.oldSize)
	}
	if !strings.HasPrefix(formatSignedDiff(r2.newSize-r2.oldSize), "-") {
		t.Fatalf("shrink delta = %q, want a leading -", formatSignedDiff(r2.newSize-r2.oldSize))
	}
	if got := formatSignedDiff(0); got != "0 B" {
		t.Fatalf("formatSignedDiff(0) = %q, want %q", got, "0 B")
	}
}

func TestDiff_SizeOnlyDifferenceNotIdentical(t *testing.T) {
	// R-27: two .aix files with identical entries (same names,
	// same uncompressed sizes, same blocks/classes/components)
	// but different file sizes — the bytes compress differently
	// — must not print "No differences" after a size delta.
	dir := t.TempDir()
	oldAix := filepath.Join(dir, "old.aix")
	newAix := filepath.Join(dir, "new.aix")
	pad := make([]byte, 5000)
	for i := range pad {
		pad[i] = byte(i % 251)
	}
	writeDiffFixture(t, oldAix, diffOldComponents, nil, nil, map[string][]byte{
		"assets/pad.bin": bytes.Repeat([]byte{0x61}, 5000),
	})
	writeDiffFixture(t, newAix, diffOldComponents, nil, nil, map[string][]byte{
		"assets/pad.bin": pad,
	})
	r, err := diffAix(oldAix, newAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	if r.newSize == r.oldSize {
		t.Fatalf("fixture sanity: file sizes are equal (%d), want them to differ", r.oldSize)
	}
	if len(r.groups) != 0 {
		t.Fatalf("groups = %+v, want none — the entries are the same size uncompressed", r.groups)
	}
	if r.diffIdentical() {
		t.Fatalf("diff is reported identical despite a %d B -> %d B size change: %+v", r.oldSize, r.newSize, r)
	}
	var buf bytes.Buffer
	printDiffResult(&buf, r)
	if strings.Contains(buf.String(), "No differences") {
		t.Fatalf("size-only diff prints \"No differences\":\n%s", buf.String())
	}
}

func TestDiff_Identical(t *testing.T) {
	oldAix, _ := diffFixturePair(t)
	r, err := diffAix(oldAix, oldAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	if !r.diffIdentical() {
		t.Fatalf("diff of a file against itself is not identical: %+v", r)
	}
	var buf bytes.Buffer
	printDiffResult(&buf, r)
	if !strings.Contains(buf.String(), "No differences") {
		t.Fatalf("identical diff does not print \"No differences\":\n%s", buf.String())
	}
	if code := runDiffCommand([]string{oldAix, oldAix}); code != 0 {
		t.Fatalf("runDiffCommand on identical files = %d, want 0", code)
	}
}

func TestDiff_DescriptionOnlyNoBlockChange(t *testing.T) {
	dir := t.TempDir()
	oldAix := filepath.Join(dir, "old.aix")
	newAix := filepath.Join(dir, "new.aix")
	changed := strings.Replace(diffOldComponents, `"description":"d"`, `"description":"a better description"`, 1)
	writeDiffFixture(t, oldAix, diffOldComponents, nil, nil, nil)
	writeDiffFixture(t, newAix, changed, nil, nil, nil)
	r, err := diffAix(oldAix, newAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	// A description-only edit is not a block change: no blocks, no
	// version change, no component added/removed. (The
	// components.json group does grow — the longer description is
	// really more bytes — so the diff is not "identical", only
	// block-silent.)
	if len(r.blocks) != 0 {
		t.Fatalf("description-only edit reported block changes: %+v", r.blocks)
	}
	for _, d := range r.components {
		if d.Added || d.Removed || d.Renamed || compareGuardVersions(d.NewVersion, d.OldVersion) != 0 {
			t.Fatalf("description-only edit reported a component change: %+v", d)
		}
	}
	var buf bytes.Buffer
	printDiffResult(&buf, r)
	if strings.Contains(buf.String(), "Blocks:") {
		t.Fatalf("printed summary lists a Blocks section for a description-only edit:\n%s", buf.String())
	}
}

func TestDiff_ComponentAddedAndRemoved(t *testing.T) {
	dir := t.TempDir()
	oldAix := filepath.Join(dir, "old.aix")
	newAix := filepath.Join(dir, "new.aix")
	two := `[{"name":"DiffTest","type":"com.example.check.DiffTest","version":"1","methods":[]},
{"name":"Second","type":"com.example.check.Second","version":"1","methods":[{"name":"Go","params":[],"returnType":"void","description":"d"}]}]`
	one := `[{"name":"DiffTest","type":"com.example.check.DiffTest","version":"1","methods":[]}]`
	writeDiffFixture(t, oldAix, two, nil, nil, nil)
	writeDiffFixture(t, newAix, one, nil, nil, nil)
	r, err := diffAix(oldAix, newAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	removed := false
	for _, d := range r.components {
		if d.Type == "com.example.check.Second" && d.Removed {
			removed = true
		}
	}
	if !removed {
		t.Fatalf("Second not reported removed: %+v", r.components)
	}
	// The removed component's block is listed too.
	diffBlock(t, r, "Second", "method", "Go", "removed")
	var buf bytes.Buffer
	printDiffResult(&buf, r)
	if !strings.Contains(buf.String(), "Second") || !strings.Contains(buf.String(), "removed") {
		t.Fatalf("printed summary does not name the removed component:\n%s", buf.String())
	}

	// The other way round: a brand-new component.
	writeDiffFixture(t, oldAix, one, nil, nil, nil)
	writeDiffFixture(t, newAix, two, nil, nil, nil)
	r, err = diffAix(oldAix, newAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	added := false
	for _, d := range r.components {
		if d.Type == "com.example.check.Second" && d.Added {
			added = true
		}
	}
	if !added {
		t.Fatalf("Second not reported added: %+v", r.components)
	}
	diffBlock(t, r, "Second", "method", "Go", "added")
}

func TestDiff_ArgsAndUnreadableFiles(t *testing.T) {
	if code := runDiffCommand(nil); code != 1 {
		t.Fatalf("runDiffCommand() = %d, want 1", code)
	}
	if code := runDiffCommand([]string{"only.aix"}); code != 1 {
		t.Fatalf("runDiffCommand(one arg) = %d, want 1", code)
	}
	if code := runDiffCommand([]string{"a.aix", "b.aix", "c.aix"}); code != 1 {
		t.Fatalf("runDiffCommand(three args) = %d, want 1", code)
	}
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.aix")
	oldAix, _ := diffFixturePair(t)
	if code := runDiffCommand([]string{missing, oldAix}); code != 1 {
		t.Fatalf("runDiffCommand(missing file) = %d, want 1", code)
	}
	notAix := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notAix, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := runDiffCommand([]string{notAix, oldAix}); code != 1 {
		t.Fatalf("runDiffCommand(non-.aix) = %d, want 1", code)
	}
	if _, err := diffAix(oldAix, notAix); err == nil {
		t.Fatalf("diffAix(non-.aix) = nil error, want an error")
	}
}

func TestDiff_LongListsAreCapped(t *testing.T) {
	dir := t.TempDir()
	oldAix := filepath.Join(dir, "old.aix")
	newAix := filepath.Join(dir, "new.aix")
	// 25 distinct method names: M0..M24.
	var methods strings.Builder
	for i := 0; i < 25; i++ {
		if i > 0 {
			methods.WriteString(",")
		}
		methods.WriteString(`{"name":"M` + strconv.Itoa(i) + `","params":[],"returnType":"void","description":"d"}`)
	}
	one := `[{"name":"DiffTest","type":"com.example.check.DiffTest","version":"1","methods":[]}]`
	many := `[{"name":"DiffTest","type":"com.example.check.DiffTest","version":"1","methods":[` + methods.String() + `]}]`
	writeDiffFixture(t, oldAix, one, nil, nil, nil)
	writeDiffFixture(t, newAix, many, nil, nil, nil)
	r, err := diffAix(oldAix, newAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	if len(r.blocks) != 25 {
		t.Fatalf("blocks = %d, want all 25 in the result", len(r.blocks))
	}
	var buf bytes.Buffer
	printDiffResult(&buf, r)
	if !strings.Contains(buf.String(), "... and 5 more") {
		t.Fatalf("printed summary does not cap the block list at 20:\n%s", buf.String())
	}
}
