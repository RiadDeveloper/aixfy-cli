package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// Review loop 2026-12-03, cycle 2, area D — one targeted test per
// finding (D2-M1, D2-L1…D2-L4).

// writeCycle2Aix writes a .aix holding exactly the given entries,
// keyed by their full zip path — so a test can place a file at a
// wrong path (another package, the zip root, under files/) instead
// of the layout the fixture builder assumes.
func writeCycle2Aix(t *testing.T, path string, entries map[string][]byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(entries[name]); err != nil {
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

func cycle2GoodEntries(t *testing.T) map[string][]byte {
	t.Helper()
	jar := buildJarBytes(t, map[string][]byte{
		"com/example/check/CheckTest.class": {0xCA, 0xFE, 0xBA, 0xBE},
	})
	return map[string][]byte{
		"com.example.check/components.json":                  []byte(`[{"name":"CheckTest","type":"com.example.check.CheckTest","version":"1","versionName":"1.0","categoryString":"EXTENSION"}]`),
		"com.example.check/files/component_build_infos.json": []byte(`[{"type":"com.example.check.CheckTest","libraries":[],"assets":[],"permissions":[]}]`),
		"com.example.check/classes.jar":                      jar,
		"com.example.check/files/AndroidRuntime.jar":         jar,
	}
}

// D2-M1: `aixfy apk` never took the build lock. With the lock held
// by another (live) process, the run must fail loudly instead of
// wiping and rebuilding the per-slug work dir.
func TestCycle2D_ApkTakesBuildLock(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "good.aix")
	writeCheckFixture(t, aix, goodCheckFixture())
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	// Another live build holds the lock.
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquireBuildLock: %v", err)
	}
	defer unlock()

	var code int
	_, errOut := captureStdoutStderr(t, func() {
		code = runApkCommand(fs, services.NewLogger(), nil, []string{aix}, apkOptions{})
	})
	if code != 1 {
		t.Fatalf("aixfy apk with the build lock held: exit %d, want 1", code)
	}
	if !strings.Contains(errOut, "already running") {
		t.Errorf("aixfy apk with the build lock held: %q, want it to say another build is already running", errOut)
	}
}

// D2-M1: `aixfy jetify` never took the build lock either. With
// the lock held, the run must fail loudly instead of rewriting
// deps/ and the shared cache jars in place. B7-L4: the project
// needs something to jetify for the lock to matter — an empty
// project is a lock-free no-op now, so the fixture keeps a jar in
// deps/ (the gather finds it before any lock is taken).
func TestCycle2D_JetifyTakesBuildLock(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("java_home: /nonexistent-jdk\n"), 0644); err != nil {
		t.Fatal(err)
	}
	depsDir := filepath.Join(dir, "deps")
	if err := os.MkdirAll(depsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depsDir, "x.jar"), []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	// Another live build holds the lock.
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquireBuildLock: %v", err)
	}
	defer unlock()

	jc := NewJetifyCommand(fs, services.NewLogger(), nil)
	var code int
	out, errOut := captureStdoutStderr(t, func() {
		code = jc.Run(false, false)
	})
	if code != 1 {
		t.Fatalf("aixfy jetify with the build lock held: exit %d, want 1", code)
	}
	if !strings.Contains(out+errOut, "already running") {
		t.Errorf("aixfy jetify with the build lock held: stdout %q stderr %q, want it to say another build is already running", out, errOut)
	}
}

// D2-L1: `aixfy classes <dex-jar>` listed zero classes —
// listJarClasses used the plain .class-only listing while the
// .aix/.aar paths went dex-aware. A jar holding classes.dex
// must list its classes, alongside any plain .class entries.
func TestCycle2D_ListJarClassesDexJar(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "classes.jar")
	data := buildJarBytes(t, map[string][]byte{
		"classes.dex":             buildTestDex(t, []string{"com.example.DexOne", "com.example.DexTwo"}, nil),
		"com/example/Plain.class": {0xCA, 0xFE, 0xBA, 0xBE},
	})
	if err := os.WriteFile(jar, data, 0644); err != nil {
		t.Fatal(err)
	}
	got, err := listJarClasses(jar)
	if err != nil {
		t.Fatalf("listJarClasses: %v", err)
	}
	for _, want := range []string{"com.example.DexOne", "com.example.DexTwo", "com.example.Plain"} {
		if !got[want] {
			t.Errorf("listJarClasses missing %q (got %v)", want, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("listJarClasses = %v, want exactly the 3 classes", got)
	}
}

// D2-L2: `aixfy check` false-passed misplaced files — the entries
// map was keyed by basename, so a stray copy at any path
// satisfied a check MIT reads only at a package path.
func TestCycle2D_CheckMisplacedFilesFail(t *testing.T) {
	// Build infos at the top level of the package dir instead of
	// under files/.
	t.Run("BuildInfosTopLevel", func(t *testing.T) {
		dir := t.TempDir()
		aix := filepath.Join(dir, "bad.aix")
		entries := cycle2GoodEntries(t)
		entries["com.example.check/component_build_infos.json"] = entries["com.example.check/files/component_build_infos.json"]
		delete(entries, "com.example.check/files/component_build_infos.json")
		writeCycle2Aix(t, aix, entries)
		assertCheckFails(t, aix, "no files/component_build_infos.json")
	})
	// AndroidRuntime.jar at the top level of the package dir
	// instead of under files/.
	t.Run("AndroidRuntimeTopLevel", func(t *testing.T) {
		dir := t.TempDir()
		aix := filepath.Join(dir, "bad.aix")
		entries := cycle2GoodEntries(t)
		entries["com.example.check/AndroidRuntime.jar"] = entries["com.example.check/files/AndroidRuntime.jar"]
		delete(entries, "com.example.check/files/AndroidRuntime.jar")
		writeCycle2Aix(t, aix, entries)
		assertCheckFails(t, aix, "no files/AndroidRuntime.jar")
	})
	// The descriptor from another package than the build infos
	// and jars.
	t.Run("DescriptorOtherPackage", func(t *testing.T) {
		dir := t.TempDir()
		aix := filepath.Join(dir, "bad.aix")
		entries := cycle2GoodEntries(t)
		entries["com.other/components.json"] = entries["com.example.check/components.json"]
		delete(entries, "com.example.check/components.json")
		writeCycle2Aix(t, aix, entries)
		assertCheckFails(t, aix, "one package directory")
	})
	// Stray top-level copies at the zip root, real files missing.
	t.Run("RootCopies", func(t *testing.T) {
		dir := t.TempDir()
		aix := filepath.Join(dir, "bad.aix")
		entries := cycle2GoodEntries(t)
		writeCycle2Aix(t, aix, map[string][]byte{
			"components.json":                  entries["com.example.check/components.json"],
			"files/component_build_infos.json": entries["com.example.check/files/component_build_infos.json"],
			"classes.jar":                      entries["com.example.check/classes.jar"],
			"files/AndroidRuntime.jar":         entries["com.example.check/files/AndroidRuntime.jar"],
		})
		assertCheckFails(t, aix, "no files/component_build_infos.json")
	})
	// An asset filed under files/assets/ instead of assets/.
	t.Run("AssetUnderFiles", func(t *testing.T) {
		dir := t.TempDir()
		aix := filepath.Join(dir, "bad.aix")
		entries := cycle2GoodEntries(t)
		entries["com.example.check/files/component_build_infos.json"] = []byte(`[{"type":"com.example.check.CheckTest","libraries":[],"assets":["foo.png"],"permissions":[]}]`)
		entries["com.example.check/files/assets/foo.png"] = []byte("PNG")
		writeCycle2Aix(t, aix, entries)
		assertCheckFails(t, aix, `lists asset "foo.png"`)
	})
	// An asset filed under an `assets` segment deep in an AAR
	// path instead of assets/.
	t.Run("AssetUnderAarPath", func(t *testing.T) {
		dir := t.TempDir()
		aix := filepath.Join(dir, "bad.aix")
		entries := cycle2GoodEntries(t)
		entries["com.example.check/files/component_build_infos.json"] = []byte(`[{"type":"com.example.check.CheckTest","libraries":[],"assets":["foo.png"],"permissions":[]}]`)
		entries["com.example.check/files/aars/x/assets/foo.png"] = []byte("PNG")
		writeCycle2Aix(t, aix, entries)
		assertCheckFails(t, aix, `lists asset "foo.png"`)
	})
}

// D2-L2 (positive control): an asset at <package>/assets/<name>
// still satisfies the asset check.
func TestCycle2D_CheckAssetAtPackageAssetsPasses(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "good.aix")
	entries := cycle2GoodEntries(t)
	entries["com.example.check/files/component_build_infos.json"] = []byte(`[{"type":"com.example.check.CheckTest","libraries":[],"assets":["foo.png"],"permissions":[]}]`)
	entries["com.example.check/assets/foo.png"] = []byte("PNG")
	writeCycle2Aix(t, aix, entries)
	if errs := checkErrors(t, aix); len(errs) != 0 {
		t.Fatalf("asset at <package>/assets/ failed: %v", errs)
	}
}

// D2-L3: `aixfy test --init` silently scaffolded no test for
// @SimpleFunction methods with a return-type annotation — the
// repo's own documented @Options shape (public @Options(X.class)
// String foo()). They must be recognised, with their parameters
// parsed as usual.
func TestCycle2D_ScanJavaMethodsReturnAnnotations(t *testing.T) {
	src := `@SimpleFunction(description = "opt")
public @Options(Foo.class) String OptRet() {
    return "x";
}
@SimpleFunction(description = "nn")
public @NonNull String AnnotatedRet(String name) {
    return name;
}
@SimpleFunction(description = "multi")
public @Options(Foo.class) @NonNull String Multi(String a, int b) {
    return a;
}
@SimpleFunction(description = "plain")
public String Plain() {
    return "x";
}
`
	methods := scanJavaMethods(src)
	if len(methods) != 4 {
		t.Fatalf("got %d methods, want 4: %+v", len(methods), methods)
	}
	if methods[0].name != "OptRet" || len(methods[0].params) != 0 {
		t.Fatalf("OptRet parsed wrong: %+v", methods[0])
	}
	if methods[1].name != "AnnotatedRet" || len(methods[1].params) != 1 || methods[1].params[0].typeName != "String" {
		t.Fatalf("AnnotatedRet parsed wrong: %+v", methods[1])
	}
	if methods[2].name != "Multi" || len(methods[2].params) != 2 {
		t.Fatalf("Multi parsed wrong: %+v", methods[2])
	}
	if methods[3].name != "Plain" {
		t.Fatalf("Plain not recognised: %+v", methods)
	}
}

// D2-L3: a generic Kotlin declaration (fun <T> foo()) was never
// recognised either. Once recognised, a method whose parameter
// type has no scaffold literal must be named by the
// skipped-method warning instead of vanishing silently.
func TestCycle2D_ScanKotlinMethodsGeneric(t *testing.T) {
	src := `@SimpleFunction(description = "gen")
fun <T> GenericFoo(x: T): T {
    return x
}
@SimpleFunction(description = "two")
fun <T, R> TwoParams(x: T, y: R): R {
    return y
}
@SimpleFunction(description = "plain")
fun Plain(n: Int): Int {
    return n
}
`
	methods := scanKotlinMethods(src)
	if len(methods) != 3 {
		t.Fatalf("got %d methods, want 3: %+v", len(methods), methods)
	}
	if methods[0].name != "GenericFoo" || len(methods[0].params) != 1 || methods[0].params[0].typeName != "T" {
		t.Fatalf("GenericFoo parsed wrong: %+v", methods[0])
	}
	if methods[1].name != "TwoParams" || len(methods[1].params) != 2 {
		t.Fatalf("TwoParams parsed wrong: %+v", methods[1])
	}
	if methods[2].name != "Plain" || len(methods[2].params) != 1 || methods[2].params[0].typeName != "Int" {
		t.Fatalf("Plain parsed wrong: %+v", methods[2])
	}
	comp := &componentInfo{pkg: "com.example", class: "Foo", lang: "kotlin", methods: methods}
	skipped := skippedScaffoldMethods(comp)
	if len(skipped) != 2 || skipped[0] != "GenericFoo" || skipped[1] != "TwoParams" {
		t.Fatalf("skippedScaffoldMethods = %v, want [GenericFoo TwoParams]", skipped)
	}
}

// D2-L4: no-argument .aix discovery missed an uppercase .AIX in
// out/ (filepath.Glob("*.aix") is case-sensitive) while an
// explicit .AIX path was accepted.
func TestCycle2D_ResolveAixTargetUppercaseAix(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	outDir := filepath.Join(dir, "out")
	if err := os.Mkdir(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	aix := filepath.Join(outDir, "FOO.AIX")
	if err := os.WriteFile(aix, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err := resolveCheckTarget(nil)
	if err != nil {
		t.Fatalf("resolveCheckTarget with out/FOO.AIX: %v", err)
	}
	if got != aix {
		t.Fatalf("resolveCheckTarget = %q, want %q", got, aix)
	}
	// Mixed case in out/ is still ambiguous.
	second := filepath.Join(outDir, "bar.aix")
	if err := os.WriteFile(second, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveCheckTarget(nil); err == nil || !strings.Contains(err.Error(), "2 .aix files") {
		t.Fatalf("resolveCheckTarget with FOO.AIX + bar.aix = %v, want the ambiguous error", err)
	}
}

// D2-L4 (apk side): resolveApkTarget has the same discovery.
func TestCycle2D_ResolveApkTargetUppercaseAix(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	if err := os.Mkdir(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	aix := filepath.Join(outDir, "FOO.AIX")
	if err := os.WriteFile(aix, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	got, err := resolveApkTarget(fs, services.NewLogger(), nil, apkOptions{})
	if err != nil {
		t.Fatalf("resolveApkTarget with out/FOO.AIX: %v", err)
	}
	if got != aix {
		t.Fatalf("resolveApkTarget = %q, want %q", got, aix)
	}
}
