package commands

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// Review loop 2026-12-03, cycle 1, area D — one targeted test per
// finding (D-M1, D-M2, D-L1…D-L8).

// D-M1: `aixfy classes foo.aix` silently omitted every class in a
// dex classes.jar. A built .aix ships classes.jar as a dex jar,
// plus AARs whose classes.jar is dex too.
func TestCycle1D_AixClassNamesDexClassesJar(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "dex.aix")

	dexJar := buildJarBytes(t, map[string][]byte{
		"classes.dex": buildTestDex(t, []string{"com.example.Foo", "com.example.Bar"}, nil),
	})
	plainJar := buildJarBytes(t, map[string][]byte{
		"com/example/Runtime.class": {0xCA, 0xFE, 0xBA, 0xBE},
	})
	aarDexJar := buildJarBytes(t, map[string][]byte{
		"classes.dex": buildTestDex(t, []string{"com.aar.Lib"}, nil),
	})
	var aarBuf bytes.Buffer
	aw := zip.NewWriter(&aarBuf)
	w, err := aw.Create("classes.jar")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(aarDexJar); err != nil {
		t.Fatal(err)
	}
	if err := aw.Close(); err != nil {
		t.Fatal(err)
	}

	f, err := os.Create(aix)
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
	add("com.example/classes.jar", dexJar)
	add("com.example/files/AndroidRuntime.jar", plainJar)
	add("com.example/aars/lib.aar", aarBuf.Bytes())
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := aixClassNames(aix)
	if err != nil {
		t.Fatalf("aixClassNames: %v", err)
	}
	for _, want := range []string{"com.example.Foo", "com.example.Bar", "com.example.Runtime", "com.aar.Lib"} {
		if !got[want] {
			t.Errorf("aixClassNames missing %q (got %v)", want, got)
		}
	}
}

// D-M2: `aixfy test` never took the build lock. With the lock held
// by another (live) process, the run must fail loudly instead of
// compiling into the shared build dirs.
func TestCycle1D_TestTakesBuildLock(t *testing.T) {
	jdk := filepath.Join(os.Getenv("HOME"), "workspace", "tools", "jdk-17")
	if _, err := os.Stat(filepath.Join(jdk, "bin", "java")); err != nil {
		t.Skip("sandbox JDK 17 not present")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("java_home: "+jdk+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	testDir := filepath.Join(dir, "test")
	if err := os.MkdirAll(testDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(testDir, "FooTest.java"), []byte("public class FooTest {}\n"), 0644); err != nil {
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

	tc := NewTestCommand(fs, services.NewLogger(), nil)
	_, errOut := captureStdoutStderr(t, func() {
		if code := tc.Run("", false, false, false, false); code != 1 {
			t.Errorf("aixfy test with the build lock held: exit %d, want 1", code)
		}
	})
	if !strings.Contains(errOut, "already running") {
		t.Errorf("aixfy test with the build lock held: %q, want it to say another build is already running", errOut)
	}
}

// D-L1: apksigner.bat cannot be exec'd directly on Windows — it
// must go through cmd /C call. The goos-parameterised helper is
// tested directly (the runtime-GOOS wrapper is a one-liner).
func TestCycle1D_ApksignerScriptCmdWindows(t *testing.T) {
	exe, args := apksignerScriptCmdFor("windows", `C:\sdk\build-tools\33.0.0\apksigner.bat`, []string{"sign", "--ks", "k", "in.apk"})
	if exe != "cmd.exe" {
		t.Fatalf("windows apksigner command = %q, want cmd.exe", exe)
	}
	want := []string{"/C", "call", `C:\sdk\build-tools\33.0.0\apksigner.bat`, "sign", "--ks", "k", "in.apk"}
	if len(args) != len(want) {
		t.Fatalf("windows apksigner args = %v, want %v", args, want)
	}
	for i, w := range want {
		if args[i] != w {
			t.Fatalf("windows apksigner args = %v, want %v", args, want)
		}
	}
	exe, args = apksignerScriptCmdFor("linux", "/opt/sdk/build-tools/33.0.0/apksigner", []string{"verify", "a.apk"})
	if exe != "/opt/sdk/build-tools/33.0.0/apksigner" {
		t.Fatalf("non-Windows apksigner command = %q, want the script itself", exe)
	}
	if len(args) != 2 || args[0] != "verify" || args[1] != "a.apk" {
		t.Fatalf("non-Windows apksigner args = %v, want [verify a.apk]", args)
	}
}

// D-L2: `aixfy clean` must keep the shared debug keystore (its
// signature is what lets a rebuilt test APK install over the old
// one) while still cleaning the per-slug work dirs.
func TestCycle1D_CleanKeepsDebugKeystore(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: CleanTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	apkDir := filepath.Join(dir, ".AIXFY", "apk")
	keystore := filepath.Join(apkDir, "debug.keystore")
	slugFile := filepath.Join(apkDir, "someslug", "unsigned.apk")
	stale := filepath.Join(dir, ".AIXFY", "build", "classes", "x.class")
	for _, p := range []string{keystore, slugFile, stale} {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	c := NewCleanCommand(fs, services.NewLogger())
	if code := c.Run(false); code != 0 {
		t.Fatalf("clean exit %d, want 0", code)
	}
	if _, err := os.Stat(keystore); err != nil {
		t.Errorf("clean removed the shared debug keystore: %v", err)
	}
	if _, err := os.Stat(slugFile); !os.IsNotExist(err) {
		t.Errorf("clean kept the per-slug work file %s", slugFile)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("clean kept the stale build file %s", stale)
	}
}

// D-L3: `migrate rush` printed a dangling "2." for in-place
// migrations. The banner must number the build step after the
// steps actually shown.
func TestCycle1D_MigrateBannerInPlaceNumbering(t *testing.T) {
	out := captureStdout(t, func() { printMigrateBanner("RUSH PROJECT MIGRATED SUCCESSFULLY!", ".") })
	if strings.Contains(out, "    2. ") {
		t.Errorf("in-place banner prints a dangling step 2:\n%s", out)
	}
	if !strings.Contains(out, "    1. Run") {
		t.Errorf("in-place banner has no step 1 build step:\n%s", out)
	}
	out = captureStdout(t, func() { printMigrateBanner("RUSH PROJECT MIGRATED SUCCESSFULLY!", "foo") })
	if !strings.Contains(out, "    1. cd into") || !strings.Contains(out, "    2. Run") {
		t.Errorf("out-of-place banner misnumbers its steps:\n%s", out)
	}
}

// D-L4: an xmls entry at one of the three res paths MIT always
// generates must fail loudly instead of being silently overwritten.
func TestCycle1D_PrepareApkResourcesReservedXmls(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{"xml/provider_paths.xml", "xml/network_security_config.xml", "values/styles.xml"} {
		ext := &apkExt{xmls: []string{rel + ":<x/>"}}
		if _, _, err := prepareApkResources(ext, nil, "", nil, dir, dir, nil); err == nil {
			t.Errorf("xmls entry at %s: want a loud failure, got none", rel)
		} else if !strings.Contains(err.Error(), "reserved") || !strings.Contains(err.Error(), rel) {
			t.Errorf("xmls entry at %s: error %q, want it to name the reserved path", rel, err)
		}
	}
	// A non-reserved xmls entry passes the reserved-path check
	// (it fails later on the missing components.json, which is a
	// different, unrelated error).
	ext := &apkExt{xmls: []string{"xml/custom.xml:<x/>"}}
	if _, _, err := prepareApkResources(ext, nil, "", nil, dir, dir, nil); err == nil || strings.Contains(err.Error(), "reserved") {
		t.Errorf("non-reserved xmls entry: err = %v, want the components.json error, not a reserved-path failure", err)
	}
}

// cycle1DLibAar builds a minimal real AAR (a zip holding a
// classes.jar with one class) for the D-L5 library tests.
func cycle1DLibAar(t *testing.T) []byte {
	t.Helper()
	jar := buildJarBytes(t, map[string][]byte{
		"com/lib/Helper.class": {0xCA, 0xFE, 0xBA, 0xBE},
	})
	var buf bytes.Buffer
	aw := zip.NewWriter(&buf)
	w, err := aw.Create("classes.jar")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(jar); err != nil {
		t.Fatal(err)
	}
	if err := aw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// D-L5: `aixfy check` matched libraries by basename. A library
// shipped only at aars/sub/gone.aar must NOT satisfy a build-info
// entry "gone.aar" (MIT reads aars/gone.aar), and an entry
// "sub/gone.aar" must pass when the file is exactly there.
func TestCycle1D_CheckLibrarySubpath(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "sublib.aix")
	fx := goodCheckFixture()
	fx.buildInfos = `[{"type":"com.example.check.CheckTest","libraries":["gone.aar"],"assets":[]}]`
	fx.raw = map[string][]byte{"aars/sub/gone.aar": cycle1DLibAar(t)}
	writeCheckFixture(t, aix, fx)
	assertCheckFails(t, aix, `lists library "gone.aar"`)

	aix2 := filepath.Join(dir, "sublib2.aix")
	fx2 := goodCheckFixture()
	fx2.buildInfos = `[{"type":"com.example.check.CheckTest","libraries":["sub/gone.aar"],"assets":[]}]`
	fx2.raw = map[string][]byte{"aars/sub/gone.aar": cycle1DLibAar(t)}
	writeCheckFixture(t, aix2, fx2)
	if errs := checkErrors(t, aix2); len(errs) != 0 {
		t.Fatalf("library at exactly aars/sub/gone.aar failed: %v", errs)
	}
}

// D-L7: jetifyOne failure after the chmod/rename must leave the
// file restorable, not jetified-but-unrecorded with mode 0644.
// The fake "java" below jetifies successfully, then swaps the
// target file for a non-empty directory, so the rename fails
// even as root (rename onto a non-empty directory). jetifyOne
// must then put the original mode back.
func TestCycle1D_JetifyOneRenameFailureRestoresMode(t *testing.T) {
	dir := t.TempDir()
	// The fake "java" jetifies successfully, then swaps the target
	// file for a non-empty directory, so the rename fails even as
	// root. On Windows a .sh script cannot execute ("%1 is not a
	// valid Win32 application"), so the fake is a .bat there —
	// exec.Command runs batch files via cmd.exe.
	var script, scriptBody string
	if runtime.GOOS == "windows" {
		script = filepath.Join(dir, "fakejava.bat")
		scriptBody = "@echo off\r\n" +
			"set \"in=\"\r\n" +
			"set \"out=\"\r\n" +
			":parse\r\n" +
			"if \"%~1\"==\"-i\" set \"in=%~2\" & shift & shift & goto parse\r\n" +
			"if \"%~1\"==\"-o\" set \"out=%~2\" & shift & shift & goto parse\r\n" +
			"if not \"%~1\"==\"\" shift & goto parse\r\n" +
			"copy /y \"%in%\" \"%out%\" >nul\r\n" +
			"del /f \"%in%\"\r\n" +
			"mkdir \"%in%\"\r\n" +
			"echo x > \"%in%\\child\"\r\n" +
			"attrib +r \"%in%\"\r\n"
	} else {
		script = filepath.Join(dir, "fakejava.sh")
		scriptBody = "#!/bin/sh\n" +
			"in=\"\"; out=\"\"\n" +
			"while [ $# -gt 0 ]; do\n" +
			"  case \"$1\" in\n" +
			"    -i) in=\"$2\"; shift 2;;\n" +
			"    -o) out=\"$2\"; shift 2;;\n" +
			"    *) shift;;\n" +
			"  esac\n" +
			"done\n" +
			"cp \"$in\" \"$out\"\n" +
			"rm \"$in\"\n" +
			"mkdir \"$in\"\n" +
			"touch \"$in/child\"\n" +
			"chmod 0444 \"$in\"\n"
	}
	if err := os.WriteFile(script, []byte(scriptBody), 0755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "demo.jar")
	writeTestJar(t, f)
	if err := os.Chmod(f, 0444); err != nil {
		t.Fatal(err)
	}
	// The fake leaves f as a read-only directory holding a child;
	// TempDir removal needs write permission on it, and a non-root
	// runner cannot remove the child otherwise — make it writable
	// and clear it here, before TempDir's own cleanup runs.
	defer func() {
		_ = os.Chmod(f, 0755)
		_ = os.RemoveAll(f)
	}()
	j := &JetifyCommand{lgr: services.NewLogger()}
	err := j.jetifyOne("jetifier.jar", script, f)
	if err == nil {
		t.Fatal("jetifyOne with a rename failure: want an error, got none")
	}
	if !strings.Contains(err.Error(), "failed to replace") {
		t.Fatalf("jetifyOne error = %q, want it to name the failed replace (not a Jetifier failure)", err.Error())
	}
	info, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}
	// The invariant is "read-only again", not the exact bits: after
	// the fake swaps f for a directory, Go reports a read-only
	// directory as 0555 on Windows (directories always carry the
	// execute bits) but 0444 on Unix — asserting == 0444 fails on
	// Windows for a correctly restored mode. A mode left writable
	// (0644/0666) fails this check on both.
	if info.Mode().Perm()&0200 != 0 {
		t.Fatalf("mode after failed rename = %o, want read-only (the original mode put back, not left writable)", info.Mode().Perm())
	}
}

// D-L8: --init must not silently drop methods with `final` /
// annotated / varargs params, or with another annotation between
// @SimpleFunction and the declaration.
func TestCycle1D_ScanJavaMethodsFinalAnnotatedVarargs(t *testing.T) {
	src := `@SimpleFunction(description = "greet")
public String Greet(final String name, @Asset String file, String... args) {
    return name;
}
@SimpleFunction(description = "old")
@Deprecated
public int Old(int n) {
    return n;
}
@SimpleFunction(description = "warned")
@SuppressWarnings("unchecked")
public boolean Warned(String s) {
    return true;
}
`
	methods := scanJavaMethods(src)
	if len(methods) != 3 {
		t.Fatalf("got %d methods, want 3: %+v", len(methods), methods)
	}
	if methods[0].name != "Greet" || len(methods[0].params) != 3 {
		t.Fatalf("Greet parsed wrong: %+v", methods[0])
	}
	for i, want := range []string{"String", "String", "String"} {
		if methods[0].params[i].typeName != want {
			t.Errorf("Greet param %d type = %q, want %q", i, methods[0].params[i].typeName, want)
		}
	}
	if methods[1].name != "Old" || methods[2].name != "Warned" {
		t.Fatalf("annotated methods not recognised: %+v", methods)
	}
}

func TestCycle1D_ScanKotlinMethodsInterAnnotation(t *testing.T) {
	src := `@SimpleFunction(description = "old")
@Deprecated
fun Old(n: Int): Int {
    return n
}
@SimpleFunction(description = "speed")
public override fun Speed(count: Int): Int {
    return count
}
`
	methods := scanKotlinMethods(src)
	if len(methods) != 2 {
		t.Fatalf("got %d methods, want 2: %+v", len(methods), methods)
	}
	if methods[0].name != "Old" || methods[1].name != "Speed" {
		t.Fatalf("methods = %+v, want Old and Speed", methods)
	}
}

func TestCycle1D_ScaffoldSkipsNamedMethods(t *testing.T) {
	comp := &componentInfo{pkg: "com.example", class: "Foo", methods: []componentMethod{
		{name: "Greet", params: []componentParam{{typeName: "String", name: "name"}}},
		{name: "Weird", params: []componentParam{{typeName: "SomeUnknownType", name: "x"}}},
	}}
	if skipped := skippedScaffoldMethods(comp); len(skipped) != 1 || skipped[0] != "Weird" {
		t.Fatalf("skippedScaffoldMethods = %v, want [Weird]", skipped)
	}
	out := scaffoldJavaTest(comp)
	if !strings.Contains(out, "greetRuns") {
		t.Errorf("scaffold dropped the testable method:\n%s", out)
	}
	if strings.Contains(out, "weirdRuns") {
		t.Errorf("scaffold generated a test for the untestable method:\n%s", out)
	}
}
