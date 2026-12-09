package commands

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// `aixfy check` tests: every Designer import check, run against
// .aix fixtures built here in the test (never by hand-editing a
// shipped file) — a good .aix passes, and each corruption fails
// loudly naming the exact problem.

const checkFixturePkg = "com.example.check"

// checkFixture describes one .aix to build in the test.
type checkFixture struct {
	// descriptor holds the components.json content; empty means
	// the file is omitted entirely. "BROKEN" means invalid JSON.
	descriptor string
	// legacyDescriptor writes component.json instead.
	legacyDescriptor bool
	// buildInfos holds the files/component_build_infos.json
	// content; empty means omitted. "BROKEN" means invalid JSON.
	buildInfos string
	// legacyBuildInfos writes files/component_build_info.json.
	legacyBuildInfos bool
	// classes are the .class entries in classes.jar; nil means
	// classes.jar is omitted entirely. files/AndroidRuntime.jar
	// is written with the same classes, like a real build ships
	// it, unless androidRuntimeClasses overrides it or
	// noAndroidRuntime omits it.
	classes []string
	// classesDex, when non-nil, writes classes.jar as a dex jar
	// (classes.dex defining these classes) instead of a jar of
	// .class files — the shape real builds ship.
	classesDex []string
	// androidRuntimeClasses, when non-nil, are the .class entries
	// in files/AndroidRuntime.jar instead of classes.
	androidRuntimeClasses []string
	// noAndroidRuntime omits files/AndroidRuntime.jar entirely.
	noAndroidRuntime bool
	// extra entries (path -> content) added to the .aix.
	extra map[string]string
	// raw entries (path -> bytes) for entries needing exact bytes
	// (e.g. a truncated zip is written by its own test instead).
	raw map[string][]byte
}

func writeCheckFixture(t *testing.T, path string, fx checkFixture) {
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
	jarBytes := func(classes []string) []byte {
		var buf bytes.Buffer
		jw := zip.NewWriter(&buf)
		for _, c := range classes {
			w, err := jw.Create(c)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte{0xCA, 0xFE, 0xBA, 0xBE}); err != nil {
				t.Fatal(err)
			}
		}
		if err := jw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	descName := "components.json"
	if fx.legacyDescriptor {
		descName = "component.json"
	}
	if fx.descriptor != "" {
		content := fx.descriptor
		if content == "BROKEN" {
			content = "{not json"
		}
		add(checkFixturePkg+"/"+descName, []byte(content))
	}
	biName := "files/component_build_infos.json"
	if fx.legacyBuildInfos {
		biName = "files/component_build_info.json"
	}
	if fx.buildInfos != "" {
		content := fx.buildInfos
		if content == "BROKEN" {
			content = "[{oops"
		}
		add(checkFixturePkg+"/"+biName, []byte(content))
	}
	if fx.classes != nil {
		if fx.classesDex != nil {
			add(checkFixturePkg+"/classes.jar", buildJarBytes(t, map[string][]byte{
				"classes.dex": buildTestDex(t, fx.classesDex, nil),
			}))
		} else {
			add(checkFixturePkg+"/classes.jar", jarBytes(fx.classes))
		}
	}
	if !fx.noAndroidRuntime && fx.classes != nil {
		rtClasses := fx.classes
		if fx.androidRuntimeClasses != nil {
			rtClasses = fx.androidRuntimeClasses
		}
		add(checkFixturePkg+"/files/AndroidRuntime.jar", jarBytes(rtClasses))
	}
	for name, content := range fx.extra {
		add(checkFixturePkg+"/"+name, []byte(content))
	}
	for name, content := range fx.raw {
		add(checkFixturePkg+"/"+name, content)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func goodCheckFixture() checkFixture {
	return checkFixture{
		descriptor: `[{"name":"CheckTest","type":"com.example.check.CheckTest","version":"1","versionName":"1.0","categoryString":"EXTENSION"}]`,
		buildInfos: `[{"type":"com.example.check.CheckTest","libraries":[],"assets":[],"permissions":[]}]`,
		classes:    []string{"com/example/check/CheckTest.class"},
	}
}

func checkErrors(t *testing.T, path string) []string {
	t.Helper()
	result := checkAix(path)
	return result.errors
}

func assertCheckFails(t *testing.T, path, wantSubstr string) {
	t.Helper()
	errs := checkErrors(t, path)
	if len(errs) == 0 {
		t.Fatalf("checkAix(%s) passed, want a failure naming %q", path, wantSubstr)
	}
	for _, e := range errs {
		if strings.Contains(e, wantSubstr) {
			return
		}
	}
	t.Fatalf("checkAix(%s) errors = %v, want one naming %q", path, errs, wantSubstr)
}

func TestCheck_ValidAixPasses(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "good.aix")
	writeCheckFixture(t, aix, goodCheckFixture())
	result := checkAix(aix)
	if len(result.errors) != 0 {
		t.Fatalf("valid .aix failed: %v", result.errors)
	}
	if len(result.warnings) != 0 {
		t.Fatalf("valid .aix warned: %v", result.warnings)
	}
	if len(result.components) != 1 || result.components[0].typ != "com.example.check.CheckTest" {
		t.Fatalf("components = %+v, want the one declared CheckTest", result.components)
	}
	if got := runCheckCommand([]string{aix}, services.NewDiscardingLogger()); got != 0 {
		t.Fatalf("runCheckCommand(valid) = %d, want 0", got)
	}
}

// A real build ships classes.jar as a dex jar (classes.dex, not
// .class files) — the check must read the class out of the dex.
func TestCheck_DexClassesJarPasses(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "dex.aix")
	fx := goodCheckFixture()
	fx.classesDex = []string{"com.example.check.CheckTest"}
	writeCheckFixture(t, aix, fx)
	if errs := checkErrors(t, aix); len(errs) != 0 {
		t.Fatalf("dex classes.jar failed: %v", errs)
	}
}

// A dex jar whose dex does not define the declared class fails,
// naming classes.jar.
func TestCheck_DexClassesJarMissingClassFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "dexmissing.aix")
	fx := goodCheckFixture()
	fx.classesDex = []string{"com.example.check.Other"}
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, `but classes.jar holds no such class`)
}

func TestCheck_LegacySingularFilesPass(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "legacy.aix")
	fx := goodCheckFixture()
	fx.legacyDescriptor = true
	fx.descriptor = `{"name":"CheckTest","type":"com.example.check.CheckTest","version":"1","categoryString":"EXTENSION"}`
	fx.legacyBuildInfos = true
	fx.buildInfos = `{"type":"com.example.check.CheckTest","libraries":[],"assets":[]}`
	writeCheckFixture(t, aix, fx)
	if errs := checkErrors(t, aix); len(errs) != 0 {
		t.Fatalf("legacy singular files failed: %v", errs)
	}
}

func TestCheck_TruncatedZipFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "truncated.aix")
	writeCheckFixture(t, aix, goodCheckFixture())
	data, err := os.ReadFile(aix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(aix, data[:len(data)/2], 0644); err != nil {
		t.Fatal(err)
	}
	assertCheckFails(t, aix, "not a readable .aix zip")
}

// A truncated real .aix stores classes.jar uncompressed, and the
// inner jar's own end-of-directory record fools Go's zip reader
// into opening the outer file with garbage entries — so the check
// must verify every entry reads, not just that the file opens.
func TestCheck_TruncatedStoredJarFailsAsCorrupt(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "truncated-stored.aix")
	f, err := os.Create(aix)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	add := func(name string, content []byte, method uint16) {
		t.Helper()
		h := &zip.FileHeader{Name: name, Method: method}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	fx := goodCheckFixture()
	add(checkFixturePkg+"/components.json", []byte(fx.descriptor), zip.Deflate)
	add(checkFixturePkg+"/files/component_build_infos.json", []byte(fx.buildInfos), zip.Deflate)
	// A real jar: a zip of one class, stored uncompressed in the .aix.
	var jarBuf bytes.Buffer
	jw := zip.NewWriter(&jarBuf)
	cw, err := jw.Create("com/example/check/CheckTest.class")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cw.Write([]byte{0xCA, 0xFE, 0xBA, 0xBE}); err != nil {
		t.Fatal(err)
	}
	if err := jw.Close(); err != nil {
		t.Fatal(err)
	}
	add(checkFixturePkg+"/classes.jar", jarBuf.Bytes(), zip.Store)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(aix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(aix, data[:len(data)/2], 0644); err != nil {
		t.Fatal(err)
	}
	assertCheckFails(t, aix, "not a readable .aix zip")
}

func TestCheck_NotAZipFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "notzip.aix")
	if err := os.WriteFile(aix, []byte("this is not a zip file at all"), 0644); err != nil {
		t.Fatal(err)
	}
	assertCheckFails(t, aix, "not a readable .aix zip")
}

func TestCheck_EmptyZipFails(t *testing.T) {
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
	assertCheckFails(t, aix, "empty zip")
}

func TestCheck_MissingDescriptorFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "nodesc.aix")
	fx := goodCheckFixture()
	fx.descriptor = ""
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, "no components.json")
}

func TestCheck_BrokenDescriptorFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "brokendesc.aix")
	fx := goodCheckFixture()
	fx.descriptor = "BROKEN"
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, "components.json does not parse as JSON")
}

func TestCheck_EmptyDescriptorArrayFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "emptydesc.aix")
	fx := goodCheckFixture()
	fx.descriptor = `[]`
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, "no component descriptors")
}

func TestCheck_DescriptorMissingTypeFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "notype.aix")
	fx := goodCheckFixture()
	fx.descriptor = `[{"name":"CheckTest","version":"1"}]`
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, `has no "type"`)
}

func TestCheck_DescriptorMissingNameFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "noname.aix")
	fx := goodCheckFixture()
	fx.descriptor = `[{"type":"com.example.check.CheckTest","version":"1"}]`
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, `has no "name"`)
}

func TestCheck_DuplicateTypeFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "dup.aix")
	fx := goodCheckFixture()
	fx.descriptor = `[{"name":"One","type":"com.example.check.CheckTest","version":"1","categoryString":"EXTENSION"},{"name":"Two","type":"com.example.check.CheckTest","version":"1","categoryString":"EXTENSION"}]`
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, "duplicate component type")
}

func TestCheck_DescriptorMissingCategoryFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "nocat.aix")
	fx := goodCheckFixture()
	fx.descriptor = `[{"name":"CheckTest","type":"com.example.check.CheckTest","version":"1"}]`
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, `has no "categoryString"`)
}

func TestCheck_DescriptorLayoutCategoryFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "layout.aix")
	fx := goodCheckFixture()
	fx.descriptor = `[{"name":"CheckTest","type":"com.example.check.CheckTest","version":"1","categoryString":"LAYOUT"}]`
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, `"LAYOUT", not "EXTENSION"`)
}

func TestCheck_DescriptorUninitializedCategoryFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "uninit.aix")
	fx := goodCheckFixture()
	fx.descriptor = `[{"name":"CheckTest","type":"com.example.check.CheckTest","version":"1","categoryString":"UNINITIALIZED"}]`
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, "hides UNINITIALIZED components outright")
}

func TestCheck_DescriptorUnknownCategoryFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "badcat.aix")
	fx := goodCheckFixture()
	fx.descriptor = `[{"name":"CheckTest","type":"com.example.check.CheckTest","version":"1","categoryString":"WIDGETS"}]`
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, `ComponentCategory.valueOf("WIDGETS") throws`)
}

func TestCheck_MissingBuildInfosFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "nobi.aix")
	fx := goodCheckFixture()
	fx.buildInfos = ""
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, "no files/component_build_infos.json")
}

func TestCheck_BrokenBuildInfosFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "brokenbi.aix")
	fx := goodCheckFixture()
	fx.buildInfos = "BROKEN"
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, "component_build_infos.json does not parse as JSON")
}

func TestCheck_BuildInfoMissingTypeFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "binotype.aix")
	fx := goodCheckFixture()
	fx.buildInfos = `[{"libraries":[]}]`
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, `has no "type"`)
}

func TestCheck_DescriptorWithoutBuildInfoFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "nomatch.aix")
	fx := goodCheckFixture()
	fx.buildInfos = `[{"type":"com.example.check.Other","libraries":[],"assets":[]}]`
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, "has no entry in component_build_infos.json")
}

func TestCheck_MissingClassesJarFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "noclasses.aix")
	fx := goodCheckFixture()
	fx.classes = nil
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, "no classes.jar")
}

func TestCheck_MissingAndroidRuntimeJarFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "nort.aix")
	fx := goodCheckFixture()
	fx.noAndroidRuntime = true
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, "no files/AndroidRuntime.jar")
}

func TestCheck_DeclaredClassMissingFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "missingclass.aix")
	fx := goodCheckFixture()
	fx.classes = []string{"com/example/check/Other.class"}
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, `declares type "com.example.check.CheckTest" but classes.jar holds no such class`)
	assertCheckFails(t, aix, `declares type "com.example.check.CheckTest" but files/AndroidRuntime.jar holds no such class`)
}

// A class in files/AndroidRuntime.jar but missing from classes.jar
// must still fail: the APK build would work, but the Companion
// loads the component from classes.jar, so live testing breaks.
// (This is the case the union-of-all-jars check missed.)
func TestCheck_ClassMissingFromClassesJarOnlyFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "missinginclasses.aix")
	fx := goodCheckFixture()
	fx.classes = []string{"com/example/check/Other.class"}
	fx.androidRuntimeClasses = []string{"com/example/check/CheckTest.class"}
	writeCheckFixture(t, aix, fx)
	errs := checkErrors(t, aix)
	if len(errs) != 1 {
		t.Fatalf("errors = %v, want exactly the classes.jar failure", errs)
	}
	if !strings.Contains(errs[0], "classes.jar holds no such class") {
		t.Fatalf("errors = %v, want the failure to name classes.jar", errs)
	}
}

// Mirror case: in classes.jar but missing from
// files/AndroidRuntime.jar — the Companion would work, but the APK
// build compiles against files/AndroidRuntime.jar.
func TestCheck_ClassMissingFromAndroidRuntimeOnlyFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "missinginrt.aix")
	fx := goodCheckFixture()
	fx.androidRuntimeClasses = []string{"com/example/check/Other.class"}
	writeCheckFixture(t, aix, fx)
	errs := checkErrors(t, aix)
	if len(errs) != 1 {
		t.Fatalf("errors = %v, want exactly the files/AndroidRuntime.jar failure", errs)
	}
	if !strings.Contains(errs[0], "files/AndroidRuntime.jar holds no such class") {
		t.Fatalf("errors = %v, want the failure to name files/AndroidRuntime.jar", errs)
	}
}

func TestCheck_DeclaredClassMissingSuggestsCloseName(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "typo.aix")
	fx := goodCheckFixture()
	fx.descriptor = `[{"name":"CheckTest","type":"com.example.check.CheckTes","version":"1","categoryString":"EXTENSION"}]`
	fx.buildInfos = `[{"type":"com.example.check.CheckTes","libraries":[],"assets":[]}]`
	fx.classes = []string{"com/example/check/CheckTest.class"}
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, "did you mean")
}

func TestCheck_LibraryNotShippedFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "nolib.aix")
	fx := goodCheckFixture()
	fx.buildInfos = `[{"type":"com.example.check.CheckTest","libraries":["gone-1.0.aar"],"assets":[]}]`
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, `lists library "gone-1.0.aar"`)
}

func TestCheck_LibraryShippedPasses(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "withlib.aix")
	fx := goodCheckFixture()
	fx.buildInfos = `[{"type":"com.example.check.CheckTest","libraries":["some-1.0.aar"],"assets":[]}]`
	// The shipped AAR must be a real AAR (a zip holding a
	// classes.jar): aixClassNames reads every .aar in the .aix,
	// so fake bytes would fail the class listing, not the
	// library check.
	var aarBuf bytes.Buffer
	aw := zip.NewWriter(&aarBuf)
	w, err := aw.Create("classes.jar")
	if err != nil {
		t.Fatal(err)
	}
	var jarBuf bytes.Buffer
	jw := zip.NewWriter(&jarBuf)
	cw, err := jw.Create("com/lib/Helper.class")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cw.Write([]byte{0xCA, 0xFE, 0xBA, 0xBE}); err != nil {
		t.Fatal(err)
	}
	if err := jw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(jarBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := aw.Close(); err != nil {
		t.Fatal(err)
	}
	fx.raw = map[string][]byte{"aars/some-1.0.aar": aarBuf.Bytes()}
	writeCheckFixture(t, aix, fx)
	if errs := checkErrors(t, aix); len(errs) != 0 {
		t.Fatalf("shipped library failed: %v", errs)
	}
}

func TestCheck_AssetNotShippedFails(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "noasset.aix")
	fx := goodCheckFixture()
	fx.buildInfos = `[{"type":"com.example.check.CheckTest","libraries":[],"assets":["missing.png"]}]`
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, `lists asset "missing.png"`)
}

func TestCheck_OversizeWarnsButPasses(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "big.aix")
	fx := goodCheckFixture()
	// 4.5 MB of deterministic pseudo-random bytes: zeros would
	// deflate to almost nothing, but the Designer measures the
	// .aix file itself, so the fixture must really be that big.
	padding := make([]byte, 4*1024*1024+512*1024)
	seed := uint32(12345)
	for i := range padding {
		seed = seed*1664525 + 1013904223
		padding[i] = byte(seed >> 24)
	}
	fx.raw = map[string][]byte{"files/padding.bin": padding}
	writeCheckFixture(t, aix, fx)
	result := checkAix(aix)
	if len(result.errors) != 0 {
		t.Fatalf("oversize .aix failed: %v", result.errors)
	}
	if len(result.components) != 1 {
		t.Fatalf("oversize .aix components = %+v, want the one declared CheckTest", result.components)
	}
	if len(result.warnings) == 0 {
		t.Fatalf("oversize .aix produced no warning")
	}
	if !strings.Contains(result.warnings[0], "OVER the 4 MB Designer limit") {
		t.Fatalf("warning = %q, want it to name the 4 MB limit", result.warnings[0])
	}
	if got := runCheckCommand([]string{aix}, services.NewDiscardingLogger()); got != 0 {
		t.Fatalf("runCheckCommand(oversize) = %d, want 0 (warning, not failure)", got)
	}
}

func TestResolveCheckTarget_ExplicitPath(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "good.aix")
	writeCheckFixture(t, aix, goodCheckFixture())
	got, err := resolveCheckTarget([]string{aix})
	if err != nil {
		t.Fatalf("resolveCheckTarget: %v", err)
	}
	if got != aix {
		t.Fatalf("resolveCheckTarget = %q, want %q", got, aix)
	}
}

func TestResolveCheckTarget_ExplicitNonAixFails(t *testing.T) {
	if _, err := resolveCheckTarget([]string{"notes.txt"}); err == nil {
		t.Fatal("resolveCheckTarget accepted a non-.aix path")
	}
}

func TestResolveCheckTarget_ExplicitMissingFails(t *testing.T) {
	if _, err := resolveCheckTarget([]string{filepath.Join(t.TempDir(), "gone.aix")}); err == nil {
		t.Fatal("resolveCheckTarget accepted a missing .aix path")
	}
}

func TestResolveCheckTarget_OutDir(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if _, err := resolveCheckTarget(nil); err == nil || !strings.Contains(err.Error(), "no .aix in out/") {
		t.Fatalf("resolveCheckTarget with no out/ .aix = %v, want the no-.aix error", err)
	}
	outDir := filepath.Join(dir, "out")
	if err := os.Mkdir(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	aix := filepath.Join(outDir, "com.example.check.aix")
	writeCheckFixture(t, aix, goodCheckFixture())
	got, err := resolveCheckTarget(nil)
	if err != nil {
		t.Fatalf("resolveCheckTarget: %v", err)
	}
	if got != aix {
		t.Fatalf("resolveCheckTarget = %q, want %q", got, aix)
	}
	// A second .aix in out/ must force an explicit path.
	second := filepath.Join(outDir, "com.example.other.aix")
	writeCheckFixture(t, second, goodCheckFixture())
	if _, err := resolveCheckTarget(nil); err == nil || !strings.Contains(err.Error(), "pass the one to check explicitly") {
		t.Fatalf("resolveCheckTarget with two .aix files = %v, want the ambiguous error", err)
	}
}

// With --dir, the no-argument lookup reads out/ under that
// directory instead of the shell's working directory (FR-2:
// resolveAixTarget used os.Getwd() and ignored the flag, so
// `aixfy --dir <project> check` from anywhere else reported no
// .aix in out/).
func TestResolveCheckTarget_HonoursDirFlag(t *testing.T) {
	project := t.TempDir()
	outDir := filepath.Join(project, "out")
	if err := os.Mkdir(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	aix := filepath.Join(outDir, "com.example.check.aix")
	writeCheckFixture(t, aix, goodCheckFixture())
	// Run from a directory with no out/ at all, so only --dir
	// can find the .aix.
	t.Chdir(t.TempDir())
	old := dirFlag
	dirFlag = project
	t.Cleanup(func() { dirFlag = old })
	got, err := resolveCheckTarget(nil)
	if err != nil {
		t.Fatalf("resolveCheckTarget with --dir: %v", err)
	}
	if got != aix {
		t.Fatalf("resolveCheckTarget = %q, want %q", got, aix)
	}
}
