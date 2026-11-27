package commands

// Tests for the Fixer B audit round (2026-11-18): one test per fixed
// bug, named after the finding it covers.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// P0-1: StopTask with no task running must not panic.
func TestStopTaskNoTaskRunningIsNoop(t *testing.T) {
	lgr := services.NewLogger()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("StopTask panicked with no task running: %v", r)
		}
	}()
	lgr.StopTask(false)
	lgr.StopTask(true)
	// And the normal start/stop cycle still works.
	lgr.StartTask("x")
	lgr.StopTask(true)
	lgr.StopTask(false) // again a no-op, not a panic
}

// P2: slicesEqual compares as a set, not in order.
func TestSlicesEqualIsSetComparison(t *testing.T) {
	if !slicesEqual([]string{"a", "b"}, []string{"b", "a"}) {
		t.Fatal("reordered lists must compare equal")
	}
	if slicesEqual([]string{"a", "a"}, []string{"a", "b"}) {
		t.Fatal("different multisets must not compare equal")
	}
	if !slicesEqual(nil, []string{}) {
		t.Fatal("empty lists must compare equal")
	}
}

// P2: isStableVersion is anchored to whole version segments.
func TestIsStableVersionAnchored(t *testing.T) {
	for _, v := range []string{"1.0.0", "2.3.1", "1.0-devtools", "1.2.3-developer"} {
		if !isStableVersion(v) {
			t.Fatalf("%s should be stable", v)
		}
	}
	for _, v := range []string{"1.0-SNAPSHOT", "1.0-alpha", "1.0-beta.2", "1.0-rc1", "1.0-dev", "2.0.0-M1"} {
		if isStableVersion(v) {
			t.Fatalf("%s should be unstable", v)
		}
	}
}

// P2 (fixed by R3-P1-13): --update replaces one list-item line in the
// caller's own section, never comments and never another section.
func TestUpdateCoordLine(t *testing.T) {
	lines := []string{
		"dependencies:",
		"  - 'com.example:foo:1.0.0'  # com.example:foo:1.0.0 is old",
		"# - 'com.example:foo:1.0.0' in a comment",
		"provided_dependencies:",
		"  - 'com.example:foo:1.0.0'",
	}
	if !updateCoordLine(lines, "dependencies", "com.example:foo:1.0.0", "com.example:foo:2.0.0") {
		t.Fatal("should have replaced the first list item")
	}
	if !strings.Contains(lines[1], "2.0.0") {
		t.Fatalf("line 1 not updated: %q", lines[1])
	}
	if strings.Contains(lines[2], "2.0.0") {
		t.Fatalf("comment line must not be rewritten: %q", lines[2])
	}
	if strings.Contains(lines[4], "2.0.0") {
		t.Fatalf("second section must not be rewritten by one call: %q", lines[4])
	}
}

// R3-P1-13: the same coordinate in two sections with different
// versions — only the caller's section is rewritten.
func TestUpdateCoordLineSameCoordTwoSections(t *testing.T) {
	lines := []string{
		"dependencies:",
		"  - 'com.example:foo:1.0.0'",
		"provided_dependencies:",
		"  - 'com.example:foo:1.5.0'",
	}
	if !updateCoordLine(lines, "provided_dependencies", "com.example:foo:1.5.0", "com.example:foo:2.0.0") {
		t.Fatal("should have replaced the provided_dependencies item")
	}
	if strings.Contains(lines[1], "2.0.0") {
		t.Fatalf("dependencies line must not be rewritten: %q", lines[1])
	}
	if !strings.Contains(lines[3], "2.0.0") {
		t.Fatalf("provided_dependencies line not updated: %q", lines[3])
	}
}

// R3-P1-13: a coordinate listed in compile_time: before dependencies:
// must not be rewritten when the update belongs to dependencies:.
func TestUpdateCoordLineSkipsEarlierSection(t *testing.T) {
	lines := []string{
		"compile_time:",
		"  - 'com.example:foo:1.0.0'",
		"dependencies:",
		"  - 'com.example:foo:1.0.0'",
	}
	if !updateCoordLine(lines, "dependencies", "com.example:foo:1.0.0", "com.example:foo:2.0.0") {
		t.Fatal("should have replaced the dependencies item")
	}
	if strings.Contains(lines[1], "2.0.0") {
		t.Fatalf("compile_time line must not be rewritten: %q", lines[1])
	}
	if !strings.Contains(lines[3], "2.0.0") {
		t.Fatalf("dependencies line not updated: %q", lines[3])
	}
}

// R3-P1-13: the coordinate must match as a whole token —
// "com.example:foo:1.0.0" must not match "com.example:foo:1.0.0.1"
// (the old substring match corrupted it into "2.0.0.1").
func TestUpdateCoordLineWholeToken(t *testing.T) {
	lines := []string{
		"dependencies:",
		"  - 'com.example:foo:1.0.0.1'",
	}
	if updateCoordLine(lines, "dependencies", "com.example:foo:1.0.0", "com.example:foo:2.0.0") {
		t.Fatal("a longer version must not match")
	}
	if !strings.Contains(lines[1], "1.0.0.1") {
		t.Fatalf("longer version line was corrupted: %q", lines[1])
	}
	// ...but the exact version on a later line is still updated,
	// with the longer one above it left alone.
	lines = []string{
		"dependencies:",
		"  - 'com.example:foo:1.0.0.1'",
		"  - 'com.example:foo:1.0.0'",
	}
	if !updateCoordLine(lines, "dependencies", "com.example:foo:1.0.0", "com.example:foo:2.0.0") {
		t.Fatal("should have replaced the exact-version item")
	}
	if !strings.Contains(lines[1], "1.0.0.1") || strings.Contains(lines[1], "2.0.0") {
		t.Fatalf("longer version line must be untouched: %q", lines[1])
	}
	if !strings.Contains(lines[2], "2.0.0") {
		t.Fatalf("exact version line not updated: %q", lines[2])
	}
}

// P1-10/P1-11: create validation.
func TestValidateCreateArgs(t *testing.T) {
	if err := validateCreateArgs("MyExt", "com.example", "java", false); err != nil {
		t.Fatalf("valid args rejected: %v", err)
	}
	if err := validateCreateArgs("MyExt", "com.example", "KOTLIN", false); err != nil {
		t.Fatalf("case-insensitive kotlin rejected: %v", err)
	}
	for _, tc := range []struct{ name, pkg, lang string }{
		{"../Evil", "com.example", "java"},
		{"a/b", "com.example", "java"},
		{"123abc", "com.example", "java"},
		{"", "com.example", "java"},
		{"MyExt", "com.foo-bar", "java"},
		{"MyExt", "com.123abc", "java"},
		{"MyExt", "com.example", "rust"},
		{"MyExt", "", "java"},
		{"MyExt", "com..example", "java"},
	} {
		if err := validateCreateArgs(tc.name, tc.pkg, tc.lang, false); err == nil {
			t.Fatalf("validateCreateArgs(%q, %q, %q, false) should have failed", tc.name, tc.pkg, tc.lang)
		}
	}
}

// P2 test.go: @SimpleFunction descriptions containing ')' must not
// break method scanning; Latest/Contest are not tests.
func TestScanJavaMethodsNestedParenDescription(t *testing.T) {
	src := `@SimpleFunction(description = "Say (hello) to the world")
public String Greet(String name) {
    return name;
}
@SimpleFunction(description = "Add (a) and (b)")
public int Add(int a, int b) {
    return a + b;
}
`
	methods := scanJavaMethods(src)
	if len(methods) != 2 {
		t.Fatalf("got %d methods, want 2: %+v", len(methods), methods)
	}
	if methods[0].name != "Greet" || len(methods[0].params) != 1 {
		t.Fatalf("Greet parsed wrong: %+v", methods[0])
	}
	if methods[1].name != "Add" || len(methods[1].params) != 2 {
		t.Fatalf("Add parsed wrong: %+v", methods[1])
	}
}

// B-P2-17: "public abstract class" (and any modifier run) must
// match the Java class regex — it used to match nothing, so the
// whole component was skipped by findComponents.
func TestJavaClassReMatchesModifierRuns(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"public abstract class Foo {", "Foo"},
		{"abstract class Foo {", "Foo"},
		{"public static final class Bar {", "Bar"},
		{"public final class Baz {", "Baz"},
		{"class Qux {", "Qux"},
		{"public sealed class Sealed {", "Sealed"},
	} {
		m := javaClassRe.FindStringSubmatch(tc.src)
		if m == nil || m[1] != tc.want {
			t.Errorf("javaClassRe(%q) = %v, want class %q", tc.src, m, tc.want)
		}
	}
}

// B-P2-17: an unbalanced paren in one @SimpleFunction annotation
// must not abort the whole scan — the broken one is skipped and
// the methods after it are still found.
func TestScanJavaMethodsUnbalancedParenSkipsOnlyThatMethod(t *testing.T) {
	src := `@SimpleFunction(description = "broken (never closed"
public String Broken(String name) {
    return name;
}
@SimpleFunction(description = "fine")
public int Add(int a, int b) {
    return a + b;
}
`
	methods := scanJavaMethods(src)
	if len(methods) != 1 || methods[0].name != "Add" {
		t.Fatalf("got %d methods %+v, want only Add", len(methods), methods)
	}
	if len(methods[0].params) != 2 {
		t.Fatalf("Add parsed wrong: %+v", methods[0])
	}
}

// B-P2-17: a Kotlin default value ("count: Int = 5") is not part
// of the type — the param must come out as Int, not "Int = 5"
// (which no scaffold literal matches, so the method was skipped).
func TestScanKotlinMethodsDefaultValues(t *testing.T) {
	src := `@SimpleFunction(description = "speed")
fun Speed(count: Int = 5, label: String = "x", ratio: Double = 1.5) {
}
`
	methods := scanKotlinMethods(src)
	if len(methods) != 1 || methods[0].name != "Speed" {
		t.Fatalf("got %+v, want one Speed method", methods)
	}
	want := []componentParam{
		{typeName: "Int", name: "count"},
		{typeName: "String", name: "label"},
		{typeName: "Double", name: "ratio"},
	}
	if len(methods[0].params) != len(want) {
		t.Fatalf("Speed params = %+v, want %+v", methods[0].params, want)
	}
	for i, w := range want {
		if methods[0].params[i] != w {
			t.Errorf("param %d = %+v, want %+v", i, methods[0].params[i], w)
		}
	}
}

func TestDiscoverTestsIgnoresNonTestClasses(t *testing.T) {
	dir := t.TempDir()
	testDir := filepath.Join(dir, "test")
	if err := os.MkdirAll(testDir, 0755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"Latest.java":  "package com.example;\npublic class Latest {}\n",
		"Contest.java": "package com.example;\npublic class Contest {}\n",
		"MyExtTest.java": `package com.example;
import org.junit.jupiter.api.Test;
public class MyExtTest {
    @Test public void x() {}
}
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(testDir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	tc := NewTestCommand(fs, services.NewLogger(), nil)
	tests, err := tc.discoverTests()
	if err != nil {
		t.Fatal(err)
	}
	if len(tests) != 1 || tests[0].class != "MyExtTest" {
		t.Fatalf("discovered %v, want only MyExtTest", tests)
	}
}

// P2 test.go: the console jar is selected by coordinate, not by [0].
func TestSelectConsoleJar(t *testing.T) {
	jars := []string{
		"/cache/org/junit/jupiter/junit-jupiter-api-5.10.2.jar",
		"/cache/org/junit/platform/junit-platform-console-standalone-1.10.2.jar",
		"/cache/org/opentest4j/opentest4j-3.3.0.jar",
	}
	if got := selectConsoleJar(jars); !strings.Contains(got, "console-standalone") {
		t.Fatalf("selectConsoleJar = %q", got)
	}
	if got := selectConsoleJar([]string{"/a/b.jar"}); got != "/a/b.jar" {
		t.Fatalf("fallback should be [0], got %q", got)
	}
}

// P1-9: Kotlin package lines (no ';') parse, and the package comes
// from the @DesignerComponent file.
func TestFindComponentPackageKotlin(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src", "com", "example")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	// Lexically-first helper in another package must NOT win.
	if err := os.WriteFile(filepath.Join(src, "AAAHelper.kt"), []byte("package com.example.helper\n\nfun help() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "MyExt.kt"), []byte("package com.example\n\n@DesignerComponent(version = 1, description = \"x\", iconName = \"icon.png\")\nclass MyExt\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ac := NewAddCommand(fs, services.NewLogger())
	pkg, lang, err := ac.findComponentPackage()
	if err != nil {
		t.Fatal(err)
	}
	if pkg != "com.example" || lang != "kotlin" {
		t.Fatalf("package = %q (%s), want com.example (kotlin)", pkg, lang)
	}
}
