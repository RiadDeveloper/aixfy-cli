package commands

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// Cycle-3 area-D review fixes (D3-L1..L15, except D3-L16 which
// belongs to the B batch): one test per finding, each written
// from the reviewer's probe so it fails before the fix and
// passes after.

// writeOrderedZip writes a zip with entries in the given order
// (a map would scramble it) and the given method.
func writeOrderedZip(t *testing.T, path string, method uint16, entries []zipEntry) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: method}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

type zipEntry struct {
	name    string
	content []byte
}

// D3-L1: a stray top-level classes.jar listed before the real
// <package>/classes.jar must not be the jar diff compares —
// the reviewer's live probe diffed the stray jar's classes
// (spurious "+ com.example.T", "- com.stray.Foo").
func TestDiff_StrayTopLevelClassesJarIgnored(t *testing.T) {
	dir := t.TempDir()
	desc := `[{"name":"DiffTest","type":"com.example.check.DiffTest","version":"1"}]`
	stray := buildJarBytes(t, map[string][]byte{"com/stray/Foo.class": {0xCA, 0xFE}})
	realOld := buildJarBytes(t, map[string][]byte{
		"classes.dex": buildTestDex(t, []string{"com.example.T"}, nil),
	})
	realNew := buildJarBytes(t, map[string][]byte{
		"classes.dex": buildTestDex(t, []string{"com.example.T", "com.example.New"}, nil),
	})
	rt := buildJarBytes(t, map[string][]byte{"com/example/T.class": {0xCA, 0xFE}})
	oldAix := filepath.Join(dir, "old.aix")
	writeOrderedZip(t, oldAix, zip.Deflate, []zipEntry{
		{"classes.jar", stray},
		{checkFixturePkg + "/components.json", []byte(desc)},
		{checkFixturePkg + "/classes.jar", realOld},
		{checkFixturePkg + "/files/AndroidRuntime.jar", rt},
	})
	newAix := filepath.Join(dir, "new.aix")
	writeOrderedZip(t, newAix, zip.Deflate, []zipEntry{
		{checkFixturePkg + "/components.json", []byte(desc)},
		{checkFixturePkg + "/classes.jar", realNew},
		{checkFixturePkg + "/files/AndroidRuntime.jar", rt},
	})
	r, err := diffAix(oldAix, newAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	diffClass(t, r, "classes.jar", "com.example.New", "added")
	for _, c := range r.classes {
		if c.Name == "com.example.T" || c.Name == "com.stray.Foo" {
			t.Fatalf("stray-jar class %q reported as a change: %+v", c.Name, r.classes)
		}
	}
}

// D3-L2: a category-only change with equal file sizes must not
// print "No differences" — the reviewer's probe (981 B vs
// 981 B, EXTENSION -> LAYOUT) was invisible. The fixtures are
// stored uncompressed so equal-length descriptors mean exactly
// equal file sizes.
func TestDiff_CategoryOnlyChangeSameSizeNotIdentical(t *testing.T) {
	dir := t.TempDir()
	dex := buildJarBytes(t, map[string][]byte{
		"classes.dex": buildTestDex(t, []string{"com.example.check.DiffTest"}, nil),
	})
	rt := buildJarBytes(t, map[string][]byte{"com/example/check/DiffTest.class": {0xCA, 0xFE}})
	oldDesc := `[{"name":"DiffTest","type":"com.example.check.DiffTest","version":"1","categoryString":"EXTENSION"}]`
	// "LAYOUT" is 3 chars shorter than "EXTENSION": pad with
	// 3 JSON-whitespace spaces so the descriptors — and hence
	// the stored files — are exactly the same length.
	newDesc := `[{"name":"DiffTest","type":"com.example.check.DiffTest","version":"1",   "categoryString":"LAYOUT"}]`
	if len(oldDesc) != len(newDesc) {
		t.Fatalf("fixture descriptors differ in length (%d vs %d) — the equal-size premise is broken", len(oldDesc), len(newDesc))
	}
	oldAix := filepath.Join(dir, "old.aix")
	writeOrderedZip(t, oldAix, zip.Store, []zipEntry{
		{checkFixturePkg + "/components.json", []byte(oldDesc)},
		{checkFixturePkg + "/classes.jar", dex},
		{checkFixturePkg + "/files/AndroidRuntime.jar", rt},
	})
	newAix := filepath.Join(dir, "new.aix")
	writeOrderedZip(t, newAix, zip.Store, []zipEntry{
		{checkFixturePkg + "/components.json", []byte(newDesc)},
		{checkFixturePkg + "/classes.jar", dex},
		{checkFixturePkg + "/files/AndroidRuntime.jar", rt},
	})
	oldFi, err := os.Stat(oldAix)
	if err != nil {
		t.Fatal(err)
	}
	newFi, err := os.Stat(newAix)
	if err != nil {
		t.Fatal(err)
	}
	if oldFi.Size() != newFi.Size() {
		t.Fatalf("fixture files differ in size (%d vs %d) — the equal-size premise is broken", oldFi.Size(), newFi.Size())
	}
	r, err := diffAix(oldAix, newAix)
	if err != nil {
		t.Fatalf("diffAix: %v", err)
	}
	if r.diffIdentical() {
		t.Fatal("category-only change with equal sizes reported as identical")
	}
	var buf bytes.Buffer
	printDiffResult(&buf, r)
	if strings.Contains(buf.String(), "No differences") {
		t.Fatalf("printed summary says No differences for a category change:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "category EXTENSION -> LAYOUT") {
		t.Fatalf("printed summary does not name the category change:\n%s", buf.String())
	}
}

// D3-L4: a .jar shipped as an asset (plain text, not a zip)
// must not fail the whole `aixfy classes` listing — the
// reviewer's probe got `cannot read "badjar.aix": zip: not a
// valid zip file`, exit 1, with the real jars unread.
func TestAixClassNames_SkipsUnreadableJarEntry(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "badjar.aix")
	writeDiffFixture(t, aix, `[{"name":"DiffTest","type":"com.example.check.DiffTest","version":"1"}]`,
		[]string{"com.example.check.DiffTest"}, []string{"com.example.check.DiffTest"},
		map[string][]byte{"assets/foo.jar": []byte("this is not a jar, just data")})
	var classes map[string]bool
	var err error
	stderr := captureStderr(t, func() {
		classes, err = aixClassNames(aix)
	})
	if err != nil {
		t.Fatalf("aixClassNames must skip the unreadable asset jar, got error: %v", err)
	}
	if !classes["com.example.check.DiffTest"] {
		t.Fatalf("classes = %v, want com.example.check.DiffTest from the real jars", classes)
	}
	if !strings.Contains(stderr, "assets/foo.jar") {
		t.Fatalf("skip warning must name the offending entry, got stderr: %q", stderr)
	}
}

// captureStderr runs fn with os.Stderr redirected to a pipe
// and returns what it wrote.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	fn()
	w.Close()
	os.Stderr = old
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(r); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// D3-L5: a 0-entry .aix must fail `aixfy size` loudly, the way
// `aixfy check` fails it — the reviewer's probe got a `Total
// (uncompressed) 0 B` breakdown and exit 0.
func TestSize_EmptyZipFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "empty.aix")
	f, err := os.Create(aix)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := sizeAix(aix); err == nil {
		t.Fatal("sizeAix on a 0-entry .aix must fail, got a breakdown")
	} else if !strings.Contains(err.Error(), "empty zip") {
		t.Fatalf("sizeAix error = %v, want it to name the empty zip like check does", err)
	}
}

// D3-L10: `test --init` must scaffold for the
// @DesignerComponent class, not the first class in the file —
// the reviewer's probe got "Helper" (Java) / "Kind" (Kotlin)
// and a test that does not compile.
func TestFindComponents_PicksAnnotatedClass(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src", "com", "example")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	javaSrc := `package com.example;
class Helper {
}
@DesignerComponent(version = 1, description = "x", iconName = "icon.png")
public class Foo extends AndroidNonvisibleComponent {
  public Foo(ComponentContainer container) { super(container.$form()); }
  @SimpleFunction(description = "d")
  public String Bar() { return "x"; }
}
`
	if err := os.WriteFile(filepath.Join(src, "Foo.java"), []byte(javaSrc), 0644); err != nil {
		t.Fatal(err)
	}
	ktSrc := `package com.example
enum class Kind { A, B }
@DesignerComponent(version = 1, description = "x", iconName = "icon.png")
class MyExt : AndroidNonvisibleComponent() {
  @SimpleFunction(description = "d")
  fun Bar(): String { return "x" }
}
`
	if err := os.WriteFile(filepath.Join(src, "MyExt.kt"), []byte(ktSrc), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	tc := NewTestCommand(fs, services.NewLogger(), nil)
	comps, err := tc.findComponents()
	if err != nil {
		t.Fatal(err)
	}
	if len(comps) != 2 {
		t.Fatalf("found %d components, want 2: %+v", len(comps), comps)
	}
	for _, c := range comps {
		switch c.lang {
		case "java":
			if c.class != "Foo" {
				t.Errorf("java component class = %q, want Foo (the @DesignerComponent class, not the Helper above it)", c.class)
			}
		case "kotlin":
			if c.class != "MyExt" {
				t.Errorf("kotlin component class = %q, want MyExt (the @DesignerComponent class, not the Kind enum above it)", c.class)
			}
		}
	}
}

// D3-L11: `test --init` must not skip methods whose return
// type carries an annotation after another modifier — the
// reviewer's probe showed `public static @NonNull String`
// and `public final @Options(X.class) String` never match.
func TestScanJavaMethods_AnnotatedReturnAfterModifier(t *testing.T) {
	src := `@SimpleFunction(description = "d")
public static @NonNull String GetName() {
    return "x";
}
@SimpleFunction(description = "d2")
public final @Options(Choice.class) String Pick() {
    return "x";
}
@SimpleFunction(description = "d3")
public String Plain() {
    return "x";
}
@SimpleFunction(description = "d4")
public @NonNull static String BeforeModifier() {
    return "x";
}
`
	methods := scanJavaMethods(src)
	want := map[string]bool{"GetName": true, "Pick": true, "Plain": true, "BeforeModifier": true}
	if len(methods) != len(want) {
		t.Fatalf("got %d methods %+v, want %v", len(methods), methods, want)
	}
	for _, m := range methods {
		if !want[m.name] {
			t.Errorf("unexpected method %q in %+v", m.name, methods)
		}
	}
}

// D3-L3: `diff` must not decide a jar was "not compared" by
// substring-matching warning text — an .aix filename
// containing "classes.jar" plus a genuine warning about the
// OTHER jar used to hide this jar's real class changes.
func TestDiff_SkippedJarNotDerivedFromWarningText(t *testing.T) {
	r := &diffResult{
		oldPath: "my-classes.jar-v1.aix", newPath: "my-classes.jar-v2.aix",
		oldSize: 100, newSize: 100,
		warnings: []string{"my-classes.jar-v1.aix holds no files/AndroidRuntime.jar — that jar's classes are not compared"},
		classes:  []diffClassChange{{Jar: "classes.jar", Name: "com.example.Added", Change: "added"}},
		// The dex jar WAS compared on both sides; only the
		// runtime jar was skipped.
		dexCompared: true, runtimeCompared: false,
	}
	var buf bytes.Buffer
	printDiffClasses(&buf, r)
	out := buf.String()
	if !strings.Contains(out, "com.example.Added") {
		t.Fatalf("compared jar's class change hidden by a warning about the other jar:\n%s", out)
	}
	if strings.Contains(out, "Classes (classes.jar):\n  (not compared") {
		t.Fatalf("classes.jar falsely marked not compared:\n%s", out)
	}
	if !strings.Contains(out, "Classes (files/AndroidRuntime.jar):\n  (not compared") {
		t.Fatalf("runtime jar must still be marked not compared:\n%s", out)
	}
}

// D3-L6: a dex whose code_off exceeds 2^32 must fail with the
// real offset, not wrap to a wrong-but-in-bounds value and
// report a wrong class size. The fixture patches a valid dex's
// single code_off (a 2-byte uleb) into the 5-byte uleb for
// 0x100000001.
func TestDexClassCodeSizes_HugeCodeOffFails(t *testing.T) {
	dex := buildTestDexWithCode(t, map[string]uint32{"com.example.Huge": 1})
	// class_data_off of the single class def: classDefsOff is
	// at header 0x64, the def is 32 bytes, class_data_off at
	// def+24. The code_off uleb is the last item of the
	// class_data (4 count ulebs + method_idx_diff +
	// access_flags = 6 bytes in).
	classDefsOff := binary.LittleEndian.Uint32(dex[0x64:])
	classDataOff := binary.LittleEndian.Uint32(dex[classDefsOff+24:])
	pos := int(classDataOff) + 6
	huge := []byte{0x81, 0x80, 0x80, 0x80, 0x10} // uleb128(0x100000001)
	patched := make([]byte, 0, len(dex)+3)
	patched = append(patched, dex[:pos]...)
	patched = append(patched, huge...)
	patched = append(patched, dex[pos+2:]...)
	_, err := dexClassCodeSizes(patched)
	if err == nil {
		t.Fatal("dex with code_off 0x100000001 must fail, got sizes")
	}
	if !strings.Contains(err.Error(), "4294967297") {
		t.Fatalf("error must name the real 64-bit offset 4294967297, got: %v", err)
	}
}

// D3-L7: `apk` must derive the package dir from the descriptor,
// not from the first zip entry — the reviewer's case is a
// foreign .aix leading with META-INF/MANIFEST.MF, which used
// to misdirect the .so scan (silently dropping the real libs)
// and fail resource prep with a misleading components.json
// error.
func TestReadApkExt_PackageDirFromDescriptor(t *testing.T) {
	dir := t.TempDir()
	aixPath := filepath.Join(dir, "foreign.aix")
	writeOrderedZip(t, aixPath, zip.Deflate, []zipEntry{
		{"META-INF/MANIFEST.MF", []byte("Manifest-Version: 1.0\n")},
		{"com.example.foo/components.json", []byte(`[{"type":"com.example.foo.Foo","name":"Foo","version":1}]`)},
		{"com.example.foo/files/component_build_infos.json", []byte(`[{"type":"com.example.foo.Foo"}]`)},
		{"com.example.foo/files/arm64-v8a/libnative.so", []byte("fake .so")},
	})
	ext, err := readApkExt(aixPath)
	if err != nil {
		t.Fatalf("readApkExt: %v", err)
	}
	if ext.pkgDir != "com.example.foo" {
		t.Fatalf("pkgDir = %q, want com.example.foo (from the descriptor, not the leading META-INF entry)", ext.pkgDir)
	}
	if len(ext.nativeLibs) != 1 || ext.nativeLibs[0].abi != "arm64-v8a" || ext.nativeLibs[0].name != "libnative.so" {
		t.Fatalf("nativeLibs = %+v, want the one arm64-v8a libnative.so", ext.nativeLibs)
	}
}

// D3-L8: two AARs whose basenames differ only by case must get
// distinct work dirs (and filtered jars / resource tags) — on
// a case-insensitive filesystem the second used to silently
// overwrite the first.
func TestFinishApkAar_CaseDifferingNamesGetDistinctDirs(t *testing.T) {
	if tag1, tag2 := apkAarWorkTag("/somewhere/Foo.aar"), apkAarWorkTag("/elsewhere/foo.aar"); tag1 == tag2 {
		t.Fatalf("work tags collide for Foo.aar vs foo.aar: %q", tag1)
	}
	dir := t.TempDir()
	workDir := filepath.Join(dir, "work")
	mkAar := func(name, pkg string) string {
		t.Helper()
		sub := filepath.Join(dir, name)
		if err := os.MkdirAll(sub, 0755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(sub, name+".aar")
		writeOrderedZip(t, p, zip.Deflate, []zipEntry{
			{"AndroidManifest.xml", []byte(`<?xml version="1.0" encoding="utf-8"?><manifest xmlns:android="http://schemas.android.com/apk/res/android" package="` + pkg + `" />`)},
		})
		return p
	}
	p1 := mkAar("Foo", "com.example.foo")
	p2 := mkAar("foo", "com.example.bar")
	aar1 := apkAar{name: "Foo.aar", pkg: "com.example.foo"}
	if _, err := finishApkAar(p1, &aar1, map[string]bool{}, workDir); err != nil {
		t.Fatalf("finishApkAar(Foo.aar): %v", err)
	}
	aar2 := apkAar{name: "foo.aar", pkg: "com.example.bar"}
	if _, err := finishApkAar(p2, &aar2, map[string]bool{}, workDir); err != nil {
		t.Fatalf("finishApkAar(foo.aar): %v", err)
	}
	if aar1.dir == aar2.dir {
		t.Fatalf("exploded dirs collide: %q", aar1.dir)
	}
	if strings.ToLower(filepath.Base(aar1.dir)) == strings.ToLower(filepath.Base(aar2.dir)) {
		t.Fatalf("exploded dir basenames collide case-insensitively: %q vs %q", aar1.dir, aar2.dir)
	}
	for _, d := range []string{aar1.dir, aar2.dir} {
		if _, err := os.Stat(filepath.Join(d, "AndroidManifest.xml")); err != nil {
			t.Fatalf("exploded dir %s holds no manifest: %v", d, err)
		}
	}
}

// D3-L9: the extension's own assets/xmls must warn and keep
// the first on a name collision, like the AAR assets already
// do — the test APK used to silently ship the last one.
func TestPrepareApkResources_ExtCollisionsKeepFirst(t *testing.T) {
	dir := t.TempDir()
	extDir := filepath.Join(dir, "ext")
	pkgDir := "com.example.foo"
	for _, sub := range []string{"assets/sub", "assets/other"} {
		if err := os.MkdirAll(filepath.Join(extDir, pkgDir, sub), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(extDir, pkgDir, "components.json"), []byte(`[]`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, pkgDir, "assets", "sub", "one.txt"), []byte("first"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, pkgDir, "assets", "other", "one.txt"), []byte("second"), 0644); err != nil {
		t.Fatal(err)
	}
	ext := &apkExt{
		pkgDir: pkgDir, label: "Foo test",
		assets: []string{"sub/one.txt", "other/one.txt"},
		xmls:   []string{"layout/foo.xml:<a>first</a>", "layout/foo.xml:<a>second</a>"},
	}
	resDir := filepath.Join(dir, "res")
	workDir := filepath.Join(dir, "work")
	var err error
	out := captureStdout(t, func() {
		_, _, err = prepareApkResources(ext, &apkTools{}, extDir, nil, resDir, workDir, nil)
	})
	// Staging runs before the aapt2 compile, which fails here
	// (no aapt2 in &apkTools{}): the error must be that
	// compile step, not a staging failure.
	if err == nil || !strings.Contains(err.Error(), "aapt2") {
		t.Fatalf("prepareApkResources err = %v, want the aapt2 compile failure after successful staging", err)
	}
	staged, err := os.ReadFile(filepath.Join(workDir, "assets", pkgDir, "one.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(staged) != "first" {
		t.Fatalf("staged asset = %q, want the first asset's content", staged)
	}
	stagedXml, err := os.ReadFile(filepath.Join(resDir, "app", "layout", "foo.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(stagedXml) != "<a>first</a>" {
		t.Fatalf("staged xml = %q, want the first entry's content", stagedXml)
	}
	if !strings.Contains(out, "keeping the first") {
		t.Fatalf("collisions must warn with keep-first, stdout was:\n%s", out)
	}
	if !strings.Contains(out, "other/one.txt") || !strings.Contains(out, "sub/one.txt") {
		t.Fatalf("asset collision warning must name both sources, stdout was:\n%s", out)
	}
}

// D3-L12: the strip-tool candidates must exclude plain `strip`
// on macOS (B2-M1): Apple's strip is Mach-O-only and can never
// strip an ELF .so, so doctor must not report it as a working
// strip tool the way the build's findStripTool does not.
func TestStripPathCandidatesFor(t *testing.T) {
	for _, name := range stripPathCandidatesFor("darwin") {
		if name == "strip" {
			t.Fatalf("darwin candidates %v must not include plain strip", stripPathCandidatesFor("darwin"))
		}
	}
	if got := stripPathCandidatesFor("linux"); len(got) != 2 || got[0] != "llvm-strip" || got[1] != "strip" {
		t.Fatalf("linux candidates = %v, want [llvm-strip strip]", got)
	}
	if got := stripPathCandidatesFor("windows"); len(got) != 2 || got[0] != "llvm-strip.exe" || got[1] != "strip.exe" {
		t.Fatalf("windows candidates = %v, want [llvm-strip.exe strip.exe]", got)
	}
}

// A failed fake-exe build must not poison later builds: a test
// may empty PATH before the first fake-exe build (TestCheckTermux
// used to), and the old sync.Once shape cached that failure, so
// every later writeFakeExe call in the run failed spuriously.
// With PATH emptied the build fails; with PATH restored the very
// next build succeeds.
func TestBuildFakeExeOnceRetriesAfterFailure(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir())
	if _, err := buildFakeExeOnce(); err == nil {
		t.Fatalf("build with no `go` on PATH succeeded, want a build failure")
	}
	t.Setenv("PATH", origPath)
	if _, err := buildFakeExeOnce(); err != nil {
		t.Fatalf("build after restoring PATH failed: %v", err)
	}
}

// D3-L13: doctor's Termux check must match checkJava — an
// unparseable `javac -version` warns instead of reading as ok,
// and a JDK older than the project's java_version fails.
func TestCheckTermux_UnparseableVersionWarns(t *testing.T) {
	d := testDoctorCommand(t, t.TempDir())
	binDir := t.TempDir()
	writeFakeExe(t, binDir, "javac", fakeExeBehavior{Stderr: "garbage, no version here"})
	t.Setenv("PATH", binDir)
	check := d.checkTermux()
	if check.status != "warn" {
		t.Fatalf("unparseable javac version gave %+v, want warn", check)
	}
	if !strings.Contains(check.detail, "could not parse version") {
		t.Fatalf("warn detail must say the version could not be parsed, got: %q", check.detail)
	}
}

func TestCheckTermux_JavaVersionMismatchFails(t *testing.T) {
	proj := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj, "aixfy.yml"), []byte("java_version: 21\n"), 0644); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	writeFakeExe(t, binDir, "javac", fakeExeBehavior{Stderr: "javac 17.0.9"})
	t.Setenv("PATH", binDir)
	check := testDoctorCommand(t, proj).checkTermux()
	if check.status != "fail" {
		t.Fatalf("javac 17 with java_version: 21 gave %+v, want fail", check)
	}
	if !strings.Contains(check.detail, "java_version: 21") {
		t.Fatalf("fail detail must name java_version: 21, got: %q", check.detail)
	}
	if !strings.Contains(check.fix, "pkg install openjdk-21") {
		t.Fatalf("fail fix must give the Termux install command, got: %q", check.fix)
	}
}

// D3-L14: `check`'s AAR native-lib inspection must find a
// pathed library entry — a build-info "libraries" entry of
// "sub/x.aar" used to miss the basename-keyed map and skip
// inspection silently, so a bad .so inside it passed check.
func TestCheck_PathedAarNativeLibsInspected(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "pathed.aix")
	fx := goodCheckFixture()
	fx.buildInfos = `[{"type":"com.example.check.CheckTest","libraries":["sub/x.aar"],"assets":[],"permissions":[]}]`
	fx.raw = map[string][]byte{
		"aars/sub/x.aar": testFakeAar(t, "armeabi-v7a", "libfake.so", []byte("not an elf at all")),
	}
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, "sub/x.aar")
}

// D3-L15: `jetify` must check for a usable Java runtime up
// front, before any hashing or backup — the first failure used
// to be a misdirected spawn error blaming the file.
func TestCheckJetifyJavaRuntime(t *testing.T) {
	for _, bad := range []string{"", "  ", filepath.Join(t.TempDir(), "java")} {
		if err := checkJetifyJavaRuntime(bad); err == nil || !strings.Contains(err.Error(), "no Java runtime found") {
			t.Errorf("checkJetifyJavaRuntime(%q) = %v, want an error naming the missing Java runtime", bad, err)
		}
	}
	if err := checkJetifyJavaRuntime(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no Java runtime found") {
		t.Errorf("checkJetifyJavaRuntime(dir) = %v, want an error naming the missing Java runtime", err)
	}
	if err := checkJetifyJavaRuntime("definitely-not-a-java-binary-xyz"); err == nil || !strings.Contains(err.Error(), "no Java runtime found") {
		t.Errorf("checkJetifyJavaRuntime(unresolvable bare name) = %v, want an error naming the missing Java runtime", err)
	}
	java, err := exec.LookPath("java")
	if err != nil {
		t.Skip("no `java` on PATH, cannot prove the usable-runtime path")
	}
	if err := checkJetifyJavaRuntime(java); err != nil {
		t.Errorf("checkJetifyJavaRuntime(%q) = %v, want nil for a real java", java, err)
	}
	if err := checkJetifyJavaRuntime("java"); err != nil {
		t.Errorf("checkJetifyJavaRuntime(bare `java` on PATH) = %v, want nil", err)
	}
}
