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
