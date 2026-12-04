package commands

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// Cycle-7 area-D review fixes (D7-L1..L5): one test per finding,
// each written from the reviewer's probe so it fails before the
// fix and passes after.

// D7-L1: `test --init` must not scaffold phantom methods for
// @SimpleFunction mentioned in a comment or a string inside a
// method body — a same-line `// @SimpleFunction public void
// Fake(...)` note or a `"@SimpleFunction ..."` help string used
// to sail straight into the method regex, and the generated
// test called methods that do not exist, so it did not compile.
// Same gap on the Kotlin side.
func TestFindComponents_MentionInCommentOrStringIsNotAMethod(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src", "com", "example", "phantom")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	javaSrc := `package com.example.phantom;
@DesignerComponent(version = 1, description = "Phantom", iconName = "")
public class Phantom extends AndroidNonvisibleComponent {
  public Phantom(ComponentContainer container) { super(container); }
  @SimpleFunction(description = "Real")
  public void Real() {
    // @SimpleFunction public void Fake(String x)
    String note = "@SimpleFunction public String Ghost(String y)";
  }
}
`
	if err := os.WriteFile(filepath.Join(src, "Phantom.java"), []byte(javaSrc), 0644); err != nil {
		t.Fatal(err)
	}
	ktSrc := `package com.example.phantom
@DesignerComponent(version = 1, description = "KPhantom", iconName = "")
class KPhantom(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleFunction(description = "Real")
  fun Real() {
    // @SimpleFunction fun Fake(x: String)
    val note = "@SimpleFunction fun Ghost(y: String)"
  }
}
`
	if err := os.WriteFile(filepath.Join(src, "KPhantom.kt"), []byte(ktSrc), 0644); err != nil {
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
	methods := map[string][]string{}
	for _, c := range comps {
		var names []string
		for _, m := range c.methods {
			names = append(names, m.name)
		}
		methods[c.class] = names
	}
	if got := methods["Phantom"]; len(got) != 1 || got[0] != "Real" {
		t.Errorf("Phantom methods = %v, want [Real]", got)
	}
	if got := methods["KPhantom"]; len(got) != 1 || got[0] != "Real" {
		t.Errorf("KPhantom methods = %v, want [Real]", got)
	}
	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("runInit: exit code %d, want 0", code)
	}
	for _, tcFile := range []string{
		filepath.Join(dir, "test", "com", "example", "phantom", "PhantomTest.java"),
		filepath.Join(dir, "test", "com", "example", "phantom", "KPhantomTest.kt"),
	} {
		content, err := os.ReadFile(tcFile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(content), "realRuns") {
			t.Fatalf("%s must test Real:\n%s", tcFile, content)
		}
		if strings.Contains(string(content), "fakeRuns") || strings.Contains(string(content), "ghostRuns") {
			t.Fatalf("%s must not scaffold phantom methods from a comment or string:\n%s", tcFile, content)
		}
	}
}

// D7-L2: `test --init` must not take a `{` in the class header
// as the class's opening brace — a lambda default value in the
// primary constructor, or a lambda argument to a superclass
// constructor call, is legal Kotlin, and the header's `{` used
// to win firstCodeBrace, closing the span inside the lambda so
// every method was silently dropped and the scaffold fell back
// to builds() only.
func TestFindComponents_LambdaDefaultInConstructorIsNotClassBrace(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src", "com", "example", "super")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	ktSrc := `package com.example.super
@DesignerComponent(version = 1, description = "Super", iconName = "")
class Super(val onReady: () -> Unit = { println("hi") }, container: ComponentContainer)
    : AndroidNonvisibleComponent(container) {
  @SimpleFunction(description = "Does it")
  fun DoIt() {}
  @SimpleFunction(description = "Plain")
  fun Plain() {}
}
`
	if err := os.WriteFile(filepath.Join(src, "Super.kt"), []byte(ktSrc), 0644); err != nil {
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
	methods := map[string][]string{}
	for _, c := range comps {
		var names []string
		for _, m := range c.methods {
			names = append(names, m.name)
		}
		methods[c.class] = names
	}
	if got := methods["Super"]; len(got) != 2 || got[0] != "DoIt" || got[1] != "Plain" {
		t.Errorf("Super methods = %v, want [DoIt Plain]", got)
	}
	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("runInit: exit code %d, want 0", code)
	}
	content, err := os.ReadFile(filepath.Join(dir, "test", "com", "example", "super", "SuperTest.kt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "doItRuns") || !strings.Contains(string(content), "plainRuns") {
		t.Fatalf("SuperTest.kt must test DoIt and Plain, not fall back to builds() only:\n%s", content)
	}
}

// D7-L3: `test --init` must not emit duplicate test-method names
// for overloaded (or case-variant) @SimpleFunction methods — two
// Sum overloads, and Foo vs foo, used to emit sumRuns() and
// fooRuns() twice each, and the generated test did not compile.
// The first keeps the plain name; later ones get a numeric
// suffix (sumRuns2, fooRuns2). Both scaffolds.
func TestScaffold_OverloadedMethodsGetUniqueTestNames(t *testing.T) {
	comp := &componentInfo{lang: "java", pkg: "com.example.over", class: "Over", methods: []componentMethod{
		{name: "Sum", params: []componentParam{{typeName: "int"}, {typeName: "int"}}},
		{name: "Sum", params: []componentParam{{typeName: "String"}, {typeName: "String"}}},
		{name: "Foo"},
		{name: "foo"},
	}}
	java := scaffoldJavaTest(comp)
	for _, want := range []string{"public void sumRuns() {", "public void sumRuns2() {", "public void fooRuns() {", "public void fooRuns2() {"} {
		if !strings.Contains(java, want) {
			t.Errorf("Java scaffold missing %q:\n%s", want, java)
		}
	}
	if n := strings.Count(java, "public void sumRuns() {"); n != 1 {
		t.Errorf("Java scaffold has %d sumRuns() methods, want exactly 1:\n%s", n, java)
	}
	if n := strings.Count(java, "public void fooRuns() {"); n != 1 {
		t.Errorf("Java scaffold has %d fooRuns() methods, want exactly 1:\n%s", n, java)
	}

	ktComp := &componentInfo{lang: "kotlin", pkg: "com.example.over", class: "Over", methods: []componentMethod{
		{name: "Sum", params: []componentParam{{typeName: "Int"}, {typeName: "Int"}}},
		{name: "Sum", params: []componentParam{{typeName: "String"}, {typeName: "String"}}},
		{name: "Foo"},
		{name: "foo"},
	}}
	kt := scaffoldKotlinTest(ktComp)
	for _, want := range []string{"fun sumRuns() {", "fun sumRuns2() {", "fun fooRuns() {", "fun fooRuns2() {"} {
		if !strings.Contains(kt, want) {
			t.Errorf("Kotlin scaffold missing %q:\n%s", want, kt)
		}
	}
	if n := strings.Count(kt, "fun sumRuns() {"); n != 1 {
		t.Errorf("Kotlin scaffold has %d sumRuns() methods, want exactly 1:\n%s", n, kt)
	}
	if n := strings.Count(kt, "fun fooRuns() {"); n != 1 {
		t.Errorf("Kotlin scaffold has %d fooRuns() methods, want exactly 1:\n%s", n, kt)
	}
}

// D7-L4: `test --init` must not take a commented-out `class`
// after the annotation as the component class — a /* */ block
// holding an old implementation between @DesignerComponent and
// the real class used to win the class regex, so --init created
// OldTest.java (for a class that exists only inside a comment)
// and no test at all for the real component.
func TestFindComponents_CommentedOutClassIsNotTheComponent(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src", "com", "example", "cmtclass")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	javaSrc := `package com.example.cmtclass;
@DesignerComponent(version = 1, description = "CmtClass", iconName = "")
/*
class Old {
  @SimpleFunction
  public void OldMethod() { }
}
*/
public class Real extends AndroidNonvisibleComponent {
  public Real(ComponentContainer container) { super(container); }
  @SimpleFunction(description = "Real method")
  public void RealMethod() { }
}
`
	if err := os.WriteFile(filepath.Join(src, "CmtClass.java"), []byte(javaSrc), 0644); err != nil {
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
	if len(comps) != 1 || comps[0].class != "Real" {
		t.Fatalf("components = %v, want exactly [Real]", comps)
	}
	if len(comps[0].methods) != 1 || comps[0].methods[0].name != "RealMethod" {
		t.Fatalf("Real methods = %v, want [RealMethod]", comps[0].methods)
	}
	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("runInit: exit code %d, want 0", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "test", "com", "example", "cmtclass", "OldTest.java")); err == nil {
		t.Fatalf("OldTest.java must not be created for a class that exists only inside a comment")
	}
	content, err := os.ReadFile(filepath.Join(dir, "test", "com", "example", "cmtclass", "RealTest.java"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "realMethodRuns") {
		t.Fatalf("RealTest.java must test RealMethod:\n%s", content)
	}
	if strings.Contains(string(content), "oldMethodRuns") {
		t.Fatalf("RealTest.java must not test the commented-out OldMethod:\n%s", content)
	}
}

// D7-L5: `aixfy size` must warn loudly naming a code jar that
// is missing entirely — a hand-made or half-built .aix with no
// classes.jar and no files/AndroidRuntime.jar used to print its
// breakdown with exit 0 and no warning at all, so a reader
// concluded the extension has no classes, when the jars are
// simply absent. `aixfy check` fails loudly for both jars and
// `aixfy diff` warns per side; size was the odd one out. The
// breakdown still prints and the exit stays 0.
func TestSize_MissingCodeJarsWarnLoudly(t *testing.T) {
	dir := t.TempDir()
	// Neither code jar present.
	aix := filepath.Join(dir, "nojars.aix")
	writeSizeFixture(t, aix, nil, nil, map[string][]byte{
		"files/component_build_infos.json": []byte(`[]`),
	})
	result, err := sizeAix(aix)
	if err != nil {
		t.Fatalf("sizeAix: %v", err)
	}
	joined := strings.Join(result.warnings, "\n")
	if !strings.Contains(joined, "classes.jar") {
		t.Fatalf("warnings = %v, want one naming the missing classes.jar", result.warnings)
	}
	if !strings.Contains(joined, "files/AndroidRuntime.jar") {
		t.Fatalf("warnings = %v, want one naming the missing files/AndroidRuntime.jar", result.warnings)
	}
	if len(result.dexClasses) != 0 || len(result.runtimeClasses) != 0 {
		t.Fatalf("top classes = dex %v runtime %v, want both empty when the jars are missing", result.dexClasses, result.runtimeClasses)
	}

	// Only one jar missing: warn for that one only.
	aix = filepath.Join(dir, "noruntime.aix")
	rt := buildJarBytes(t, map[string][]byte{
		"com/example/check/SizeTest.class": bytes.Repeat([]byte{0xCA}, 100),
	})
	writeSizeFixture(t, aix, nil, rt, nil)
	result, err = sizeAix(aix)
	if err != nil {
		t.Fatalf("sizeAix: %v", err)
	}
	joined = strings.Join(result.warnings, "\n")
	if !strings.Contains(joined, "classes.jar") {
		t.Fatalf("warnings = %v, want one naming the missing classes.jar", result.warnings)
	}
	if strings.Contains(joined, "AndroidRuntime.jar") {
		t.Fatalf("warnings = %v, must not name the runtime jar that is present", result.warnings)
	}
}
