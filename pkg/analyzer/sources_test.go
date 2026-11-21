package analyzer

import (
	"strings"
	"testing"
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
