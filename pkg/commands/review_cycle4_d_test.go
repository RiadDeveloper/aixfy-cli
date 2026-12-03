package commands

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"

	"gopkg.in/yaml.v3"
)

// Cycle-4 area-D review fixes (D4-L1..L9): one test per finding,
// each written from the reviewer's probe so it fails before the
// fix and passes after.

func makeClassJar(t *testing.T, classes []string) []byte {
	t.Helper()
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

func sizeClassNames(classes []sizeClass) map[string]bool {
	out := make(map[string]bool, len(classes))
	for _, c := range classes {
		out[c.name] = true
	}
	return out
}

// D4-L1: `aixfy size` must find the code jars by MIT path, not
// by group / first-in-zip-order — a stray top-level classes.jar
// listed first used to win the top-classes section, and a
// top-level files/AndroidRuntime.jar was never read at all.
func TestSize_StrayFirstClassesJarIgnored(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "stray.aix")
	desc := `[{"name":"T","type":"com.example.T","version":"1"}]`
	stray := buildJarBytes(t, map[string][]byte{"com/stray/Foo.class": bytes.Repeat([]byte{'F'}, 300)})
	realDex := buildJarBytes(t, map[string][]byte{
		"classes.dex": buildTestDex(t, []string{"com.example.T"}, nil),
	})
	rt := buildJarBytes(t, map[string][]byte{"com/example/T.class": bytes.Repeat([]byte{'T'}, 100)})
	writeOrderedZip(t, aix, zip.Deflate, []zipEntry{
		{"classes.jar", stray},
		{"com.example.test/components.json", []byte(desc)},
		{"com.example.test/classes.jar", realDex},
		{"com.example.test/files/AndroidRuntime.jar", rt},
	})
	r, err := sizeAix(aix)
	if err != nil {
		t.Fatalf("sizeAix: %v", err)
	}
	dex := sizeClassNames(r.dexClasses)
	if dex["com.stray.Foo"] {
		t.Fatalf("stray first jar's class listed as a top class: %+v", r.dexClasses)
	}
	if !dex["com.example.T"] {
		t.Fatalf("real component class missing from top classes: %+v", r.dexClasses)
	}
}

func TestSize_TopLevelRuntimeJarTopClasses(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "toplevel.aix")
	desc := `[{"name":"T","type":"com.example.T","version":"1"}]`
	dexJar := buildJarBytes(t, map[string][]byte{
		"classes.dex": buildTestDex(t, []string{"com.example.T"}, nil),
	})
	rt := buildJarBytes(t, map[string][]byte{"com/example/Real.class": bytes.Repeat([]byte{'R'}, 500)})
	writeOrderedZip(t, aix, zip.Deflate, []zipEntry{
		{"components.json", []byte(desc)},
		{"classes.jar", dexJar},
		{"files/AndroidRuntime.jar", rt},
	})
	r, err := sizeAix(aix)
	if err != nil {
		t.Fatalf("sizeAix: %v", err)
	}
	rtClasses := sizeClassNames(r.runtimeClasses)
	if !rtClasses["com.example.Real"] {
		t.Fatalf("top-level files/AndroidRuntime.jar class missing from top classes: %+v", r.runtimeClasses)
	}
	found := false
	for _, g := range r.groups {
		if g.name == "files/AndroidRuntime.jar" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no files/AndroidRuntime.jar group in %+v", r.groups)
	}
}

// D4-L2: `aixfy apk` must resolve the build infos by MIT path
// under the descriptor's package directory — a stray top-level
// component_build_infos.json (invalid JSON) listed first used
// to make apk fail on a file `aixfy check` passes.
func TestReadApkExt_StrayBuildInfosIgnored(t *testing.T) {
	dir := t.TempDir()
	aixPath := filepath.Join(dir, "stray-bi.aix")
	writeOrderedZip(t, aixPath, zip.Deflate, []zipEntry{
		{"component_build_infos.json", []byte("this is not json at all")},
		{"com.example.foo/components.json", []byte(`[{"type":"com.example.foo.Foo","name":"Foo","version":1}]`)},
		{"com.example.foo/files/component_build_infos.json", []byte(`[{"type":"com.example.foo.Foo"}]`)},
	})
	ext, err := readApkExt(aixPath)
	if err != nil {
		t.Fatalf("readApkExt failed on the stray top-level build infos: %v", err)
	}
	if len(ext.components) != 1 || ext.components[0].typ != "com.example.foo.Foo" {
		t.Fatalf("components = %+v, want the one real Foo component", ext.components)
	}
}

// D4-L3: `aixfy check` must validate a native lib at top-level
// files/<abi>/*.so, the shape `aixfy apk` stages — a garbage
// .so there used to pass check silently.
func TestCheck_TopLevelNativeLibValidated(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "toplevel-so.aix")
	jar := makeClassJar(t, []string{"com/example/check/CheckTest.class"})
	writeOrderedZip(t, aix, zip.Deflate, []zipEntry{
		{"com.example.check/components.json", []byte(`[{"name":"CheckTest","type":"com.example.check.CheckTest","version":"1","categoryString":"EXTENSION"}]`)},
		{"com.example.check/files/component_build_infos.json", []byte(`[{"type":"com.example.check.CheckTest","libraries":[],"assets":[],"permissions":[]}]`)},
		{"com.example.check/classes.jar", jar},
		{"com.example.check/files/AndroidRuntime.jar", jar},
		{"files/arm64-v8a/bad.so", []byte("definitely not an ELF file, just garbage bytes")},
	})
	assertCheckFails(t, aix, "bad.so")
}

// D4-L4: `aixfy classes` must skip (with a warning) an
// .aar-suffixed entry that is not a valid zip, the way the
// .jar case already does — it used to fail the whole listing.
func TestClasses_BadAarSkipped(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "badarr.aix")
	desc := `[{"name":"T","type":"com.example.T","version":"1"}]`
	dexJar := buildJarBytes(t, map[string][]byte{
		"classes.dex": buildTestDex(t, []string{"com.example.T"}, nil),
	})
	rt := buildJarBytes(t, map[string][]byte{"com/example/T.class": bytes.Repeat([]byte{'T'}, 100)})
	writeOrderedZip(t, aix, zip.Deflate, []zipEntry{
		{"components.json", []byte(desc)},
		{"com.example.test/classes.jar", dexJar},
		{"com.example.test/files/AndroidRuntime.jar", rt},
		{"com/example/test/assets/foo.aar", []byte("just plain text, not an AAR")},
	})
	classes, err := aixClassNames(aix)
	if err != nil {
		t.Fatalf("aixClassNames failed on a non-zip .aar entry: %v", err)
	}
	if !classes["com.example.T"] {
		t.Fatalf("real class missing from listing: %v", classes)
	}
}

// D4-L5: `test --init` must scaffold one test per
// @DesignerComponent class in a file — two components in one
// Kotlin file used to merge into a single uncompilable test
// (Beta's Multiply called on an Alpha instance, no BetaTest).
func TestFindComponents_TwoComponentsOneFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src", "com", "example", "two")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	ktSrc := `package com.example.two
@DesignerComponent(version = 1, description = "Alpha", iconName = "")
class Alpha(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleFunction(description = "Adds")
  fun Sum(a: Int, b: Int): Int { return a + b }
}

@DesignerComponent(version = 1, description = "Beta", iconName = "")
class Beta(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleFunction(description = "Multiplies")
  fun Multiply(a: Int, b: Int): Int { return a * b }
}
`
	if err := os.WriteFile(filepath.Join(src, "Two.kt"), []byte(ktSrc), 0644); err != nil {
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
		t.Fatalf("found %d components, want 2 (Alpha and Beta): %+v", len(comps), comps)
	}
	methods := map[string][]string{}
	for _, c := range comps {
		var names []string
		for _, m := range c.methods {
			names = append(names, m.name)
		}
		methods[c.class] = names
	}
	if got := methods["Alpha"]; len(got) != 1 || got[0] != "Sum" {
		t.Errorf("Alpha methods = %v, want [Sum]", got)
	}
	if got := methods["Beta"]; len(got) != 1 || got[0] != "Multiply" {
		t.Errorf("Beta methods = %v, want [Multiply]", got)
	}

	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("runInit: exit code %d, want 0", code)
	}
	alphaTest, err := os.ReadFile(filepath.Join(dir, "test", "com", "example", "two", "AlphaTest.kt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(alphaTest), "Multiply") {
		t.Fatalf("AlphaTest.kt must not call Beta's Multiply:\n%s", alphaTest)
	}
	if !strings.Contains(string(alphaTest), "Sum") {
		t.Fatalf("AlphaTest.kt must test Sum:\n%s", alphaTest)
	}
	betaTest, err := os.ReadFile(filepath.Join(dir, "test", "com", "example", "two", "BetaTest.kt"))
	if err != nil {
		t.Fatalf("BetaTest.kt was not created: %v", err)
	}
	if !strings.Contains(string(betaTest), "Multiply") {
		t.Fatalf("BetaTest.kt must test Multiply:\n%s", betaTest)
	}
}

// D4-L6: `aixfy retrace` must check the Java runtime exists
// up front — with a stale JAVA_HOME it used to fail only at
// spawn time as "fork/exec ... no such file", never saying
// "no Java runtime found".
func TestRetrace_StaleJavaHomeFailsWithNoJavaRuntime(t *testing.T) {
	root := retraceOutDir(t, map[string]string{
		"com.example.ext.mapping.txt": "com.example.Foo -> a:\n    1:2:void hello() -> a\n",
	})
	tracePath := filepath.Join(root, "trace.txt")
	if err := os.WriteFile(tracePath, []byte("java.lang.RuntimeException: boom\n\tat a.a(Unknown Source)\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(root, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVA_HOME", "/nonexistent-jdk-xyz")
	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	code := runRetraceCommand(fs, lib, []string{tracePath}, "", strings.NewReader(""), false)
	w.Close()
	os.Stderr = oldStderr
	out, _ := io.ReadAll(r)
	if code != 1 {
		t.Fatalf("retrace with a stale JAVA_HOME: exit code %d, want 1", code)
	}
	if !strings.Contains(string(out), "no Java runtime found") {
		t.Fatalf("retrace error must say no Java runtime found, got: %s", out)
	}
	if strings.Contains(string(out), "fork/exec") || strings.Contains(string(out), "R8 Retrace failed") {
		t.Fatalf("retrace must fail at the runtime check, not at spawn: %s", out)
	}
}

// D4-L7: `aixfy watch` must rebuild when a prebuilt
// native.jni_libs .so or the license file changes — both are
// hashed into the build fingerprint, but the snapshot never
// watched them.
func TestAuditWatchWatchesJniLibsAndLicense(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"src", "jni/arm64-v8a"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, content string) {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("src/Foo.java", "class Foo {}")
	write("jni/arm64-v8a/libfoo.so", "so-bytes-v1")
	write("LICENSE.txt", "License v1")
	write("aixfy.yml", "native:\n  jni_libs:\n    - 'jni/arm64-v8a/libfoo.so'\nlicense: 'LICENSE.txt'\n")

	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	snap := snapshotProject(fs)
	for _, rel := range []string{
		"jni/arm64-v8a/libfoo.so",
		"LICENSE.txt",
	} {
		if _, ok := snap[filepath.Join(dir, rel)]; !ok {
			t.Errorf("snapshot missing %s (D4-L7: file not watched)", rel)
		}
	}
	write("jni/arm64-v8a/libfoo.so", "so-bytes-v2-longer")
	after := snapshotProject(fs)
	if snapshotsEqual(snap, after) {
		t.Error("editing the prebuilt .so did not change the snapshot")
	}
	write("LICENSE.txt", "License v2, longer text")
	after2 := snapshotProject(fs)
	if snapshotsEqual(after, after2) {
		t.Error("editing the license file did not change the snapshot")
	}
}

// D4-L8: doctor's Termux check must fail (not warn) for a
// Kotlin project on JDK 11–16, mirroring checkJava — the warn
// used to let the build fail later at the Kotlin compiler.
func TestCheckTermux_KotlinProjectFailsOnJDK11(t *testing.T) {
	// Build the fake javac FIRST, while `go` is still on PATH.
	binDir := t.TempDir()
	writeFakeExe(t, binDir, "javac", fakeExeBehavior{Stderr: "javac 11.0.20"})
	t.Setenv("PATH", binDir)

	proj := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj, "aixfy.yml"), []byte("kotlin: true\n"), 0644); err != nil {
		t.Fatal(err)
	}
	check := testDoctorCommand(t, proj).checkTermux()
	if check.status != "fail" {
		t.Fatalf("Kotlin project on javac 11 under Termux gave %+v, want fail", check)
	}
	if !strings.Contains(check.detail, "Kotlin projects need JDK 17+") {
		t.Fatalf("fail detail must name the Kotlin JDK 17+ requirement, got: %q", check.detail)
	}
	if !strings.Contains(check.fix, "pkg install openjdk-17") {
		t.Fatalf("fail fix must give the Termux install command, got: %q", check.fix)
	}

	// Control: the same JDK for a Java-only project still warns.
	javaProj := t.TempDir()
	if err := os.WriteFile(filepath.Join(javaProj, "aixfy.yml"), []byte("version: '1.0'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	check = testDoctorCommand(t, javaProj).checkTermux()
	if check.status != "warn" {
		t.Fatalf("Java-only project on javac 11 under Termux gave %+v, want warn", check)
	}
}

// D4-L9: the generated CI workflow's NDK step must not call a
// bare `sdkmanager` with an assumed $ANDROID_HOME — neither is
// provisioned by the workflow. The step must invoke sdkmanager
// by its full SDK path, provision the command-line tools when
// they are missing, set ANDROID_HOME, and accept the SDK
// licences non-interactively.
func TestGenerateWorkflowYAMLNativeProvisionsSdkManager(t *testing.T) {
	out := GenerateWorkflowYAML(17, true)
	for _, want := range []string{
		`"$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager" "ndk;30.0.16248370" "cmake;3.22.1"`,
		"commandlinetools-linux",
		`--licenses`,
		`ANDROID_HOME="$HOME/Android/Sdk"`,
		"ANDROID_NDK_HOME",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("native workflow is missing %q:\n%s", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "sdkmanager ") || trimmed == "sdkmanager" {
			t.Fatalf("native workflow still calls bare sdkmanager on PATH: %q\n%s", line, out)
		}
	}
	if !strings.Contains(out, "does NOT\n# assume the runner ships") && !strings.Contains(out, "does NOT assume the runner ships") {
		t.Fatalf("workflow header must document that no runner SDK is assumed:\n%s", out)
	}
	var wf map[string]any
	if err := yaml.Unmarshal([]byte(out), &wf); err != nil {
		t.Fatalf("native workflow does not parse as YAML: %v\n%s", err, out)
	}
	if out := GenerateWorkflowYAML(17, false); strings.Contains(out, "ndk;") || strings.Contains(out, "ANDROID_NDK_HOME") {
		t.Fatalf("non-native workflow must not install the NDK:\n%s", out)
	}
}
