package analyzer

import "testing"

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
