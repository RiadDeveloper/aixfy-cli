package analyzer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// A read/write @SimpleProperty is one getter + one setter with the same
// name — the standard App Inventor pattern. It must NOT be flagged as a
// duplicate (regression: the rule used to key on class+kind+name only,
// so every read/write property failed the build).
func TestDuplicateBlockRule_ReadWriteProperty(t *testing.T) {
	ctx := &SourceContext{Decls: []blockDecl{
		{Class: "MyExt", Kind: "property", Name: "Text", ReturnType: "String", Params: nil, File: "MyExt.java", Line: 10},
		{Class: "MyExt", Kind: "property", Name: "Text", ReturnType: "void", Params: []string{"String"}, File: "MyExt.java", Line: 15},
	}}
	if diags := (&DuplicateBlockRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("getter+setter pair flagged: %+v", diags)
	}
}

func TestDuplicateBlockRule_TwoGettersIsDuplicate(t *testing.T) {
	ctx := &SourceContext{Decls: []blockDecl{
		{Class: "MyExt", Kind: "property", Name: "Text", ReturnType: "String", Params: nil, File: "MyExt.java", Line: 10},
		{Class: "MyExt", Kind: "property", Name: "Text", ReturnType: "String", Params: nil, File: "MyExt.java", Line: 20},
	}}
	diags := (&DuplicateBlockRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" {
		t.Fatalf("two getters must be one ERROR, got %+v", diags)
	}
}

func TestDuplicateBlockRule_TwoSettersIsDuplicate(t *testing.T) {
	ctx := &SourceContext{Decls: []blockDecl{
		{Class: "MyExt", Kind: "property", Name: "Text", ReturnType: "void", Params: []string{"String"}, File: "MyExt.java", Line: 15},
		{Class: "MyExt", Kind: "property", Name: "Text", ReturnType: "void", Params: []string{"String"}, File: "MyExt.java", Line: 25},
	}}
	diags := (&DuplicateBlockRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" {
		t.Fatalf("two setters must be one ERROR, got %+v", diags)
	}
}

func TestDuplicateBlockRule_TwoMethodsIsDuplicate(t *testing.T) {
	ctx := &SourceContext{Decls: []blockDecl{
		{Class: "MyExt", Kind: "method", Name: "DoThing", ReturnType: "void", Params: nil, File: "MyExt.java", Line: 30},
		{Class: "MyExt", Kind: "method", Name: "DoThing", ReturnType: "void", Params: nil, File: "MyExt.java", Line: 40},
	}}
	diags := (&DuplicateBlockRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" {
		t.Fatalf("two methods must be one ERROR, got %+v", diags)
	}
}

func TestDuplicateBlockRule_KotlinReadWriteProperty(t *testing.T) {
	ctx := &SourceContext{Decls: []blockDecl{
		{Class: "MyExt", Kind: "property", Name: "Text", ReturnType: "String", Params: nil, File: "MyExt.kt", Line: 10},
		{Class: "MyExt", Kind: "property", Name: "Text", ReturnType: "Unit", Params: []string{"String"}, File: "MyExt.kt", Line: 15},
	}}
	if diags := (&DuplicateBlockRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("Kotlin getter+setter pair flagged: %+v", diags)
	}
}

// An enum implementing OptionList is a valid block type (the annotation
// processor turns it into a <Type>Enum dropdown helper). The rule must
// accept it as a method parameter, a property type, and written
// fully-qualified — regression: the rule used to reject every such type
// because "AdSize" is not a primitive, a component, or an MIT type,
// which made helper blocks impossible to use at all.
func TestBlockReturnTypeRule_OptionListEnum(t *testing.T) {
	enumFile := SourceFile{Path: "AdSize.java", Lang: "java", Lines: strings.Split(
		"package com.test.helper;\n\npublic enum AdSize implements OptionList<String> {\n    BANNER(\"banner\"),\n    LARGE_BANNER(\"large\");\n}", "\n")}
	extFile := SourceFile{Path: "MyExt.java", Lang: "java"}
	ctx := &SourceContext{
		Files: []SourceFile{enumFile, extFile},
		Decls: []blockDecl{
			{Class: "MyExt", Kind: "method", Name: "ShowAd", ReturnType: "String", Params: []string{"AdSize"}, File: "MyExt.java", Line: 10},
			{Class: "MyExt", Kind: "property", Name: "Size", ReturnType: "AdSize", Params: nil, File: "MyExt.java", Line: 20},
			{Class: "MyExt", Kind: "method", Name: "ShowFull", ReturnType: "void", Params: []string{"com.test.helper.AdSize"}, File: "MyExt.java", Line: 30},
		},
	}
	if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("OptionList enum flagged: %+v", diags)
	}
}

func TestBlockReturnTypeRule_KotlinOptionListEnum(t *testing.T) {
	ctx := &SourceContext{
		Files: []SourceFile{
			{Path: "Direction.kt", Lang: "kotlin", Lines: strings.Split(
				"package com.test.helper\n\nenum class Direction : OptionList<String> {\n    LEFT, RIGHT\n}", "\n")},
			{Path: "MyExt.kt", Lang: "kotlin"},
		},
		Decls: []blockDecl{
			{Class: "MyExt", Kind: "method", Name: "Turn", ReturnType: "String", Params: []string{"Direction"}, File: "MyExt.kt", Line: 10},
		},
	}
	if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("Kotlin OptionList enum flagged: %+v", diags)
	}
}

// A plain enum (not implementing OptionList) is still not a block type.
func TestBlockReturnTypeRule_PlainEnumStillRejected(t *testing.T) {
	ctx := &SourceContext{
		Files: []SourceFile{
			{Path: "Size.java", Lang: "java", Lines: strings.Split(
				"package com.test.helper;\n\npublic enum Size {\n    SMALL, LARGE;\n}", "\n")},
			{Path: "MyExt.java", Lang: "java"},
		},
		Decls: []blockDecl{
			{Class: "MyExt", Kind: "method", Name: "ShowAd", ReturnType: "void", Params: []string{"Size"}, File: "MyExt.java", Line: 10},
		},
	}
	diags := (&BlockReturnTypeRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" {
		t.Fatalf("plain enum must be one ERROR, got %+v", diags)
	}
}

// Annotations on return types and parameters (@Options, @Asset) must not
// break the source scanner: the declared types are what the rule checks,
// and a @Options/@Asset parameter is still a plain String/int block type.
func TestScanBlocks_AnnotatedTypes(t *testing.T) {
	src := "package com.test.helper2;\n\n" +
		"public class ZooOld extends AndroidNonvisibleComponent {\n" +
		"    @SimpleProperty(description = \"The favorite animal.\")\n" +
		"    public @Options(Animal.class) String FavoriteAnimal() {\n" +
		"        return favoriteAnimal;\n" +
		"    }\n" +
		"    @SimpleProperty(description = \"Sets the favorite animal.\")\n" +
		"    public void FavoriteAnimal(@Options(Animal.class) String animal) {\n" +
		"        favoriteAnimal = animal;\n" +
		"    }\n" +
		"    @SimpleFunction(description = \"Makes the animal run.\")\n" +
		"    public @Options(Animal.class) String MakeRun(@Options(Animal.class) String animal) {\n" +
		"        return animal;\n" +
		"    }\n" +
		"    @SimpleFunction(description = \"Sets the picture.\")\n" +
		"    public void SetPicture(@Asset({\".png\", \".jpeg\", \".jpg\"}) String picturePath) {\n" +
		"    }\n" +
		"    @SimpleFunction(description = \"Returns the size.\")\n" +
		"    public int GetFileSize(@Asset String assetPath) {\n" +
		"        return 0;\n" +
		"    }\n" +
		"    @SimpleEvent(description = \"Fired when hungry.\")\n" +
		"    public void OnHungry(@Options(Animal.class) String animal) {\n" +
		"    }\n" +
		"}\n"
	sf := SourceFile{Path: "ZooOld.java", Lang: "java", Lines: strings.Split(src, "\n")}
	decls := scanBlocks(sf)
	want := []blockDecl{
		{Class: "ZooOld", Kind: "property", Name: "FavoriteAnimal", ReturnType: "String"},
		{Class: "ZooOld", Kind: "property", Name: "FavoriteAnimal", ReturnType: "void", Params: []string{"String"}},
		{Class: "ZooOld", Kind: "method", Name: "MakeRun", ReturnType: "String", Params: []string{"String"}},
		{Class: "ZooOld", Kind: "method", Name: "SetPicture", ReturnType: "void", Params: []string{"String"}},
		{Class: "ZooOld", Kind: "method", Name: "GetFileSize", ReturnType: "int", Params: []string{"String"}},
		{Class: "ZooOld", Kind: "event", Name: "OnHungry", ReturnType: "void", Params: []string{"String"}},
	}
	if len(decls) != len(want) {
		t.Fatalf("expected %d decls, got %d: %+v", len(want), len(decls), decls)
	}
	for i, w := range want {
		g := decls[i]
		if g.Class != w.Class || g.Kind != w.Kind || g.Name != w.Name || g.ReturnType != w.ReturnType {
			t.Fatalf("decl %d: got %+v, want %+v", i, g, w)
		}
		if len(g.Params) != len(w.Params) {
			t.Fatalf("decl %d (%s): params got %+v, want %+v", i, g.Name, g.Params, w.Params)
		}
		for j := range w.Params {
			if g.Params[j] != w.Params[j] {
				t.Fatalf("decl %d (%s): param %d got %q, want %q", i, g.Name, j, g.Params[j], w.Params[j])
			}
		}
	}
}

func TestScanBlocks_ShortAnnotations(t *testing.T) {
	// Same members as TestScanBlocks_AnnotatedTypes, written with the
	// short aliases (@Component, @Property, @Function, @Event,
	// @Designer) — the scanner must read exactly the same blocks.
	src := "package com.test.helper2;\n\n" +
		"@Component(description = \"Short-annotation zoo.\", version = 1)\n" +
		"public class ZooShort extends AndroidNonvisibleComponent {\n" +
		"    @Property(description = \"The favorite animal.\")\n" +
		"    public @Options(Animal.class) String FavoriteAnimal() {\n" +
		"        return favoriteAnimal;\n" +
		"    }\n" +
		"    @Property(description = \"Sets the favorite animal.\")\n" +
		"    @Designer(editorType = PropertyTypeConstants.PROPERTY_TYPE_STRING, defaultValue = \"Lion\")\n" +
		"    public void FavoriteAnimal(@Options(Animal.class) String animal) {\n" +
		"        favoriteAnimal = animal;\n" +
		"    }\n" +
		"    @Function(description = \"Makes the animal run.\")\n" +
		"    public @Options(Animal.class) String MakeRun(@Options(Animal.class) String animal) {\n" +
		"        return animal;\n" +
		"    }\n" +
		"    @Event(description = \"Fired when hungry.\")\n" +
		"    public void OnHungry(@Options(Animal.class) String animal) {\n" +
		"    }\n" +
		"}\n"
	sf := SourceFile{Path: "ZooShort.java", Lang: "java", Lines: strings.Split(src, "\n")}
	decls := scanBlocks(sf)
	want := []blockDecl{
		{Class: "ZooShort", Kind: "property", Name: "FavoriteAnimal", ReturnType: "String"},
		{Class: "ZooShort", Kind: "property", Name: "FavoriteAnimal", ReturnType: "void", Params: []string{"String"}},
		{Class: "ZooShort", Kind: "method", Name: "MakeRun", ReturnType: "String", Params: []string{"String"}},
		{Class: "ZooShort", Kind: "event", Name: "OnHungry", ReturnType: "void", Params: []string{"String"}},
	}
	if len(decls) != len(want) {
		t.Fatalf("expected %d decls, got %d: %+v", len(want), len(decls), decls)
	}
	for i, w := range want {
		g := decls[i]
		if g.Class != w.Class || g.Kind != w.Kind || g.Name != w.Name || g.ReturnType != w.ReturnType {
			t.Fatalf("decl %d: got %+v, want %+v", i, g, w)
		}
		if len(g.Params) != len(w.Params) {
			t.Fatalf("decl %d (%s): params got %+v, want %+v", i, g.Name, g.Params, w.Params)
		}
		for j := range w.Params {
			if g.Params[j] != w.Params[j] {
				t.Fatalf("decl %d (%s): param %d got %q, want %q", i, g.Name, j, g.Params[j], w.Params[j])
			}
		}
	}
}

func TestScanBlocks_ShortAnnotationsKotlin(t *testing.T) {
	src := "package com.test.helper2\n\n" +
		"@Component(description = \"Short-annotation zoo.\", version = 1)\n" +
		"class ZooShortKt(container: ComponentContainer) : AndroidNonvisibleComponent(container.`$form`()) {\n" +
		"    @Property(description = \"The favorite animal.\")\n" +
		"    fun FavoriteAnimal(): String {\n" +
		"        return favoriteAnimal\n" +
		"    }\n" +
		"    @Function(description = \"Makes the animal run.\")\n" +
		"    fun MakeRun(animal: String): String {\n" +
		"        return animal\n" +
		"    }\n" +
		"    @Event(description = \"Fired when hungry.\")\n" +
		"    fun OnHungry() {\n" +
		"    }\n" +
		"}\n"
	sf := SourceFile{Path: "ZooShortKt.kt", Lang: "kotlin", Lines: strings.Split(src, "\n")}
	decls := scanBlocks(sf)
	want := []blockDecl{
		{Class: "ZooShortKt", Kind: "property", Name: "FavoriteAnimal", ReturnType: "String"},
		{Class: "ZooShortKt", Kind: "method", Name: "MakeRun", ReturnType: "String", Params: []string{"String"}},
		{Class: "ZooShortKt", Kind: "event", Name: "OnHungry", ReturnType: "Unit"},
	}
	if len(decls) != len(want) {
		t.Fatalf("expected %d decls, got %d: %+v", len(want), len(decls), decls)
	}
	for i, w := range want {
		g := decls[i]
		if g.Class != w.Class || g.Kind != w.Kind || g.Name != w.Name || g.ReturnType != w.ReturnType {
			t.Fatalf("decl %d: got %+v, want %+v", i, g, w)
		}
		if len(g.Params) != len(w.Params) {
			t.Fatalf("decl %d (%s): params got %+v, want %+v", i, g.Name, g.Params, w.Params)
		}
	}
}

func TestScanBlocks_LongSignatureWarnsInsteadOfDroppingSilently(t *testing.T) {
	// A signature that runs past 25 lines without closing used to
	// vanish silently: the member never reached any source rule.
	// It must now produce one WARNING naming the member, and the
	// members after it must still parse.
	var b strings.Builder
	b.WriteString("package com.test;\n\npublic class LongSig extends AndroidNonvisibleComponent {\n")
	b.WriteString("    @SimpleFunction(description = \"x\")\n")
	b.WriteString("    public String LongMethod(\n")
	for i := 1; i <= 27; i++ {
		b.WriteString("        String p" + strings.Repeat("x", i) + ",\n")
	}
	b.WriteString("        String last) {\n" +
		"        return \"\";\n" +
		"    }\n" +
		"    @SimpleFunction(description = \"y\")\n" +
		"    public String ShortOne() {\n" +
		"        return \"\";\n" +
		"    }\n" +
		"}\n")
	src := b.String()
	sf := SourceFile{Path: "LongSig.java", Lang: "java", Lines: strings.Split(src, "\n")}
	decls, diags := scanBlocksDiags(sf)
	if len(decls) != 1 || decls[0].Name != "ShortOne" {
		t.Fatalf("long member must be dropped but ShortOne must survive, got decls %+v", decls)
	}
	if len(diags) != 1 {
		t.Fatalf("want exactly 1 diagnostic, got %+v", diags)
	}
	d := diags[0]
	if d.Level != "WARNING" || d.Rule != "LongSignature" {
		t.Fatalf("diagnostic must be WARNING/LongSignature, got %+v", d)
	}
	if !strings.Contains(d.Message, "LongMethod") || !strings.Contains(d.Message, "25 lines") {
		t.Fatalf("diagnostic must name the member and the 25-line limit, got %+v", d)
	}
	if d.File != "LongSig.java:5" {
		t.Fatalf("diagnostic file must be LongSig.java:5 (the signature's first line), got %q", d.File)
	}
	if d.Suggestion == "" {
		t.Fatalf("diagnostic must carry a suggestion, got %+v", d)
	}
}

func TestBlockReturnTypeRule_AnnotatedParams(t *testing.T) {
	enumFile := SourceFile{Path: "Animal.java", Lang: "java", Lines: strings.Split(
		"package com.test.helper2;\n\npublic enum Animal implements OptionList<String> {\n    Lion(\"lion\");\n}", "\n")}
	extFile := SourceFile{Path: "ZooOld.java", Lang: "java", Lines: strings.Split(
		"package com.test.helper2;\n\npublic class ZooOld extends AndroidNonvisibleComponent {\n"+
			"    @SimpleProperty(description = \"x\")\n"+
			"    public @Options(Animal.class) String FavoriteAnimal() { return \"\"; }\n"+
			"    @SimpleProperty(description = \"x\")\n"+
			"    public void FavoriteAnimal(@Options(Animal.class) String animal) {}\n"+
			"    @SimpleFunction(description = \"x\")\n"+
			"    public void SetPicture(@Asset({\".png\"}) String p) {}\n"+
			"}", "\n")}
	ctx := &SourceContext{
		Files: []SourceFile{enumFile, extFile},
		Decls: scanBlocks(extFile),
	}
	if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("@Options/@Asset members flagged: %+v", diags)
	}
}

// TestAnalyzeSourcesSymlinkedFileNoDuplicates (A9R9-01): a symlinked
// src/ *file* pointing at a real file that is also walked must be
// scanned once. AnalyzeSources used to WalkDir the file and its
// symlink as two separate sources, so every @Simple* member was
// declared twice and the Duplicate Block Name rule failed the build
// before compilation — even though there is only one such member.
// This is the analyzer half of the fix; listSourceFiles
// (pkg/commands) has the same dedup, pinned by
// TestListSourceFilesSymlinkedFileNoDuplicates. Both shapes from
// the live repro: Java (PropTest) and Kotlin (KtBasic).
func TestAnalyzeSourcesSymlinkedFileNoDuplicates(t *testing.T) {
	noDuplicateBlockErrors := func(t *testing.T, diags []Diagnostic) {
		t.Helper()
		for _, d := range diags {
			if d.Level == "ERROR" && d.Rule == "Duplicate Block Name Check" {
				t.Fatalf("phantom duplicate-block error: %+v (all diags: %+v)", d, diags)
			}
		}
	}

	// Java shape: PropTest.java + PropTestLink.java -> PropTest.java.
	javaDir := t.TempDir()
	javaPkg := filepath.Join(javaDir, "src", "com", "example", "props", "proptest")
	if err := os.MkdirAll(javaPkg, 0755); err != nil {
		t.Fatal(err)
	}
	javaSrc := `package com.example.props.proptest;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.*;
@DesignerComponent(version = 1, description = "", category = ComponentCategory.EXTENSION, nonVisible = true, iconName = "")
@SimpleObject(external = true)
public class PropTest extends AndroidNonvisibleComponent {
  public PropTest(ComponentContainer container) { super(container.$form()); }
  @SimpleFunction(description = "")
  public String SumAll(String a, String b) { return a + b; }
  @SimpleProperty(description = "")
  public String Text() { return ""; }
}
`
	if err := os.WriteFile(filepath.Join(javaPkg, "PropTest.java"), []byte(javaSrc), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("PropTest.java", filepath.Join(javaPkg, "PropTestLink.java")); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(javaDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	noDuplicateBlockErrors(t, AnalyzeSources(fs, nil, "", nil))

	// Kotlin shape: KtBasic.kt + KtBasicLink.kt -> KtBasic.kt.
	ktDir := t.TempDir()
	ktPkg := filepath.Join(ktDir, "src", "com", "riaddeveloper", "ktbasic")
	if err := os.MkdirAll(ktPkg, 0755); err != nil {
		t.Fatal(err)
	}
	ktSrc := `package com.riaddeveloper.ktbasic
import com.google.appinventor.components.annotations.*
import com.google.appinventor.components.runtime.*
@DesignerComponent(version = 1, description = "", category = ComponentCategory.EXTENSION, nonVisible = true, iconName = "")
@SimpleObject(external = true)
class KtBasic(container: ComponentContainer) : AndroidNonvisibleComponent(container.$form()) {
  @SimpleFunction(description = "")
  fun SumAll(a: String, b: String): String = a + b
}
`
	if err := os.WriteFile(filepath.Join(ktPkg, "KtBasic.kt"), []byte(ktSrc), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("KtBasic.kt", filepath.Join(ktPkg, "KtBasicLink.kt")); err != nil {
		t.Fatal(err)
	}
	fs, err = services.NewFileService(ktDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	noDuplicateBlockErrors(t, AnalyzeSources(fs, nil, "", nil))
}

// TestAnalyzeSourcesSymlinkedDirIsScanned (A8R10-01 + E8R10-07): a
// component reachable ONLY through a symlinked directory must still
// be scanned — a duplicate block name in it must fail the build.
// The analyzer's old plain WalkDir never descended into a symlinked
// dir, so the duplicate shipped silently in the .aix while the
// compiler compiled the same file fine. Shapes: (1) the component's
// own dir is a symlink to a dir outside src/ (A8R10-01 live repro:
// PropTest.java moved to extsrc/, aaa -> extsrc); (2) a symlinked
// src/ subdir holding the component (E8R10-07 live repro: linkdir
// -> extsrc). Control: the same symlinked-dir layout with no
// duplicate — no duplicate error (the file is scanned exactly once,
// not twice).
func TestAnalyzeSourcesSymlinkedDirIsScanned(t *testing.T) {
	dupSrc := `package com.example.props.proptest;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.*;
@DesignerComponent(version = 1, description = "", category = ComponentCategory.EXTENSION, nonVisible = true, iconName = "")
@SimpleObject(external = true)
public class PropTest extends AndroidNonvisibleComponent {
  public PropTest(ComponentContainer container) { super(container.$form()); }
  @SimpleFunction(description = "")
  public String SumAll(String a, String b) { return a + b; }
  @SimpleFunction(description = "")
  public int SumAll(int a, int b) { return a + b; }
}
`
	singleSrc := `package com.example.props.proptest;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.*;
@DesignerComponent(version = 1, description = "", category = ComponentCategory.EXTENSION, nonVisible = true, iconName = "")
@SimpleObject(external = true)
public class PropTest extends AndroidNonvisibleComponent {
  public PropTest(ComponentContainer container) { super(container.$form()); }
  @SimpleFunction(description = "")
  public String SumAll(String a, String b) { return a + b; }
}
`
	hasDuplicateBlockError := func(t *testing.T, diags []Diagnostic) {
		t.Helper()
		for _, d := range diags {
			if d.Level == "ERROR" && d.Rule == "Duplicate Block Name Check" {
				return
			}
		}
		t.Fatalf("want a Duplicate Block Name ERROR, got %+v", diags)
	}
	noDuplicateBlockErrors := func(t *testing.T, diags []Diagnostic) {
		t.Helper()
		for _, d := range diags {
			if d.Level == "ERROR" && d.Rule == "Duplicate Block Name Check" {
				t.Fatalf("phantom duplicate-block error: %+v (all diags: %+v)", d, diags)
			}
		}
	}
	build := func(t *testing.T, linkName, src string) []Diagnostic {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "extsrc"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "extsrc", "PropTest.java"), []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
		pkg := filepath.Join(dir, "src", "com", "example", "props", "proptest")
		if err := os.MkdirAll(pkg, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../../../../../extsrc", filepath.Join(pkg, linkName)); err != nil {
			t.Fatal(err)
		}
		fs, err := services.NewFileService(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		return AnalyzeSources(fs, nil, "", nil)
	}

	// Shape 1 (A8R10-01): aaa -> extsrc, duplicate SumAll.
	hasDuplicateBlockError(t, build(t, "aaa", dupSrc))
	// Shape 2 (E8R10-07): linkdir -> extsrc, duplicate SumAll.
	hasDuplicateBlockError(t, build(t, "linkdir", dupSrc))
	// Control: same layout, no duplicate — scanned once, no error.
	noDuplicateBlockErrors(t, build(t, "aaa", singleSrc))
}

// TestAnalyzeSourcesSymlinkedFileLinkSortsFirst (B8R10-01): a
// symlinked file whose name sorts BEFORE its target's
// (Linked.java -> PropTest.java) must be scanned exactly once — no
// phantom duplicate-block error. The shared walk now also prefers
// the real file's path (pinned at the walker level and in
// TestListSourceFilesSymlinkedFilePrefersRealPath), so the analyzer
// sees the file under its real name.
func TestAnalyzeSourcesSymlinkedFileLinkSortsFirst(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "src", "com", "example", "props", "proptest")
	if err := os.MkdirAll(pkg, 0755); err != nil {
		t.Fatal(err)
	}
	src := `package com.example.props.proptest;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.*;
@DesignerComponent(version = 1, description = "", category = ComponentCategory.EXTENSION, nonVisible = true, iconName = "")
@SimpleObject(external = true)
public class PropTest extends AndroidNonvisibleComponent {
  public PropTest(ComponentContainer container) { super(container.$form()); }
  @SimpleFunction(description = "")
  public String SumAll(String a, String b) { return a + b; }
}
`
	if err := os.WriteFile(filepath.Join(pkg, "PropTest.java"), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("PropTest.java", filepath.Join(pkg, "Linked.java")); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range AnalyzeSources(fs, nil, "", nil) {
		if d.Level == "ERROR" && d.Rule == "Duplicate Block Name Check" {
			t.Fatalf("phantom duplicate-block error: %+v", d)
		}
	}
}
