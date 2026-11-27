package analyzer

import (
	"aixfy/pkg/config"
	"strings"
	"testing"
)

// Batch A3 regression tests (audit 2026-11-22 analyzer + build F2/F4/F7).
// Each test is a ledger fixture, re-expressed against the fixed
// behaviour, plus a control that must pass before and after the fix.

func a3Decls(t *testing.T, path, lang, src string) []blockDecl {
	t.Helper()
	sf := scanTestFile(t, path, lang, src)
	return scanBlocks(sf)
}

func a3Ctx(t *testing.T, path, lang, src string) (*SourceContext, SourceFile) {
	t.Helper()
	sf := scanTestFile(t, path, lang, src)
	return &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}, sf
}

func a3Has(diags []Diagnostic, level, substr string) bool {
	for _, d := range diags {
		if d.Level == level && strings.Contains(d.Message, substr) {
			return true
		}
	}
	return false
}

// --- P1-1: multi-line annotations make the member invisible ---

const a3MultiAnnoSrc = `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
public class MultiAnno extends AndroidNonvisibleComponent {
  public MultiAnno(ComponentContainer container) { super(container); }
  @SimpleEvent(description = "This is a very long description "
      + "that wraps onto a second line")
  public void Fired(String message) {
    EventDispatcher.dispatchEvent(this, "WrongName", message);
  }
}`

func TestA3_P1_1_WrappedSimpleEventSeen(t *testing.T) {
	decls := a3Decls(t, "MultiAnno.java", "java", a3MultiAnnoSrc)
	if len(decls) != 1 || decls[0].Name != "Fired" || decls[0].Kind != "event" {
		t.Fatalf("wrapped @SimpleEvent member invisible: %+v", decls)
	}
	ctx, _ := a3Ctx(t, "MultiAnno.java", "java", a3MultiAnnoSrc)
	diags := (&DispatchEventRule{}).Check(ctx)
	if !a3Has(diags, "ERROR", `"WrongName"`) {
		t.Fatalf("wrapped event must still catch the name mismatch, got %+v", diags)
	}
}

func TestA3_P1_1_WrappedSimpleFunctionReturnSeen(t *testing.T) {
	src := `package com.example;
public class MultiAnnoRet extends AndroidNonvisibleComponent {
  @SimpleFunction(description = "Returns a map "
      + "of things")
  public HashMap<String, String> GetMap() { return null; }
}`
	ctx, _ := a3Ctx(t, "MultiAnnoRet.java", "java", src)
	if len(ctx.Decls) != 1 || ctx.Decls[0].Name != "GetMap" {
		t.Fatalf("wrapped @SimpleFunction member invisible: %+v", ctx.Decls)
	}
	diags := (&BlockReturnTypeRule{}).Check(ctx)
	if !a3Has(diags, "ERROR", "HashMap") {
		t.Fatalf("wrapped function must still flag the HashMap return, got %+v", diags)
	}
}

func TestA3_P1_1_WrappedDesignerPropertySeen(t *testing.T) {
	// PropTest shape: multi-line @SimpleProperty on the getter, and a
	// wrapped @DesignerProperty between @SimpleProperty and the setter.
	src := `package com.example;
public class PropWrap extends AndroidNonvisibleComponent {
  private String text = "Hello";
  @SimpleProperty(category = PropertyCategory.BEHAVIOR,
      description = "A read/write text property.")
  public String Text() {
    return text;
  }
  @SimpleProperty
  @DesignerProperty(editorType = PropertyTypeConstants.PROPERTY_TYPE_TEXT,
      defaultValue = "42", alwaysSend = true)
  public void Text(String text) {
    this.text = text;
  }
}`
	decls := a3Decls(t, "PropWrap.java", "java", src)
	if len(decls) != 2 {
		t.Fatalf("want getter+setter (2 decls), got %d: %+v", len(decls), decls)
	}
	ctx, _ := a3Ctx(t, "PropWrap.java", "java", src)
	if diags := (&DuplicateBlockRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("getter+setter pair must not be a duplicate, got %+v", diags)
	}
}

// --- P1-2: braces inside string literals unbalance the body scan ---

const a3BraceStrSrc = `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
public class BraceStr extends AndroidNonvisibleComponent {
  @SimpleEvent
  public void Fired(String message) {
    String s = "}";
    EventDispatcher.dispatchEvent(this, "WrongName", message);
  }
}`

func TestA3_P1_2_CloseBraceInString(t *testing.T) {
	ctx, _ := a3Ctx(t, "BraceStr.java", "java", a3BraceStrSrc)
	diags := (&DispatchEventRule{}).Check(ctx)
	if !a3Has(diags, "ERROR", `"WrongName"`) {
		t.Fatalf("} in a string must not hide the name mismatch, got %+v", diags)
	}
}

func TestA3_P1_2_OpenBraceInString(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
public class BraceOpen extends AndroidNonvisibleComponent {
  @SimpleEvent
  public void First(String message) {
    String s = "{";
    EventDispatcher.dispatchEvent(this, "First", message);
  }
  @SimpleEvent
  public void Second(String message) {
    EventDispatcher.dispatchEvent(this, "WrongName", message);
  }
}`
	ctx, _ := a3Ctx(t, "BraceOpen.java", "java", src)
	diags := (&DispatchEventRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" || !strings.Contains(diags[0].Message, `"Second"`) {
		t.Fatalf("want exactly 1 ERROR about Second, got %+v", diags)
	}
}

func TestA3_P1_2_BracesInStringsCorrectCodePasses(t *testing.T) {
	src := strings.Replace(a3BraceStrSrc, `"WrongName"`, `"Fired"`, 1)
	ctx, _ := a3Ctx(t, "BraceStr.java", "java", src)
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("correct dispatch with braces in strings must pass, got %+v", diags)
	}
}

// --- P1-3: dispatchEvent text inside a string literal ---

func TestA3_P1_3_CallTextInStringIgnored(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
public class StrCall2 extends AndroidNonvisibleComponent {
  @SimpleEvent
  public void Fired(String message) {
    String log = "dispatchEvent(WrongName, message)";
    EventDispatcher.dispatchEvent(this, "Fired", message);
  }
}`
	ctx, _ := a3Ctx(t, "StrCall2.java", "java", src)
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("dispatchEvent text inside a string must not be parsed as a call, got %+v", diags)
	}
}

func TestA3_P1_3_CallTextInKotlinRawStringIgnored(t *testing.T) {
	src := "package com.example\n" +
		"import com.google.appinventor.components.annotations.*\n" +
		"import com.google.appinventor.components.runtime.EventDispatcher\n" +
		"class KtRawCall(container: ComponentContainer) : AndroidNonvisibleComponent(container) {\n" +
		"  @SimpleEvent\n" +
		"  fun Fired(message: String) {\n" +
		"    val log = \"\"\"dispatchEvent(\"WrongName\", message)\"\"\"\n" +
		"    EventDispatcher.dispatchEvent(this, \"Fired\", message)\n" +
		"  }\n" +
		"}\n"
	ctx, _ := a3Ctx(t, "KtRawCall.kt", "kotlin", src)
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("dispatchEvent text inside a Kotlin raw string must not be parsed as a call, got %+v", diags)
	}
}

func TestA3_P1_3_TemplateInStringIgnored(t *testing.T) {
	// A ${...} interpolation inside a regular string may hold quotes,
	// commas and parens of its own — none of them may end the literal
	// early or be parsed as code.
	src := "package com.example\n" +
		"import com.google.appinventor.components.annotations.*\n" +
		"import com.google.appinventor.components.runtime.EventDispatcher\n" +
		"class KtTemplate(container: ComponentContainer) : AndroidNonvisibleComponent(container) {\n" +
		"  @SimpleEvent\n" +
		"  fun Fired(message: String) {\n" +
		"    val log = \"got ${foo(\"x,y\")}: dispatchEvent(WrongName, message)\"\n" +
		"    EventDispatcher.dispatchEvent(this, \"Fired\", message)\n" +
		"  }\n" +
		"}\n"
	ctx, _ := a3Ctx(t, "KtTemplate.kt", "kotlin", src)
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("interpolation inside a string must not be parsed as code, got %+v", diags)
	}
}

func TestA3_P1_3_TemplateInRawStringIgnored(t *testing.T) {
	src := "package com.example\n" +
		"import com.google.appinventor.components.annotations.*\n" +
		"import com.google.appinventor.components.runtime.EventDispatcher\n" +
		"class KtRawTemplate(container: ComponentContainer) : AndroidNonvisibleComponent(container) {\n" +
		"  @SimpleEvent\n" +
		"  fun Fired(message: String) {\n" +
		"    val log = \"\"\"dispatchEvent(\"${message}\", message)\"\"\"\n" +
		"    EventDispatcher.dispatchEvent(this, \"Fired\", message)\n" +
		"  }\n" +
		"}\n"
	ctx, _ := a3Ctx(t, "KtRawTemplate.kt", "kotlin", src)
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("dispatchEvent text inside a raw-string template must not be parsed as a call, got %+v", diags)
	}
}

func TestA3_P1_3_RealCallStillChecked(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
public class StrCall3 extends AndroidNonvisibleComponent {
  @SimpleEvent
  public void Fired(String message) {
    String log = "dispatchEvent(WrongName, message)";
    EventDispatcher.dispatchEvent(this, "WrongName", message);
  }
}`
	ctx, _ := a3Ctx(t, "StrCall3.java", "java", src)
	diags := (&DispatchEventRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" || !strings.Contains(diags[0].Message, `"WrongName"`) {
		t.Fatalf("real mismatch beside a log string must still error once, got %+v", diags)
	}
}

// --- P1-4: @Event/@Function/@Property matched by substring ---

func TestA3_P1_4_EventHandlerNotAnEvent(t *testing.T) {
	for _, anno := range []string{"@EventHandler", "@EventListener", "@EventSubscriber"} {
		src := "package com.example;\npublic class EvHandler extends AndroidNonvisibleComponent {\n  " + anno + "\n  public String onSomething(String input) { return input; }\n}\n"
		decls := a3Decls(t, "EvHandler.java", "java", src)
		if len(decls) != 0 {
			t.Fatalf("%s must not create a block decl, got %+v", anno, decls)
		}
		ctx, _ := a3Ctx(t, "EvHandler.java", "java", src)
		if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
			t.Fatalf("%s must not be return-type checked as an event, got %+v", anno, diags)
		}
	}
}

func TestA3_P1_4_ShortAliasesStillWork(t *testing.T) {
	src := `package com.example;
public class ShortEv extends AndroidNonvisibleComponent {
  @Event
  public void Fired(String message) { }
  @Function
  public String Echo(String s) { return s; }
  @Property
  public String Text() { return ""; }
}`
	decls := a3Decls(t, "ShortEv.java", "java", src)
	if len(decls) != 3 {
		t.Fatalf("short aliases @Event/@Function/@Property must still work, got %+v", decls)
	}
	if decls[0].Kind != "event" || decls[1].Kind != "method" || decls[2].Kind != "property" {
		t.Fatalf("short alias kinds wrong: %+v", decls)
	}
}

// --- P1-5: Kotlin vararg/crossinline/noinline leak into parameter names ---

func TestA3_P1_5_KotlinParamModifiersStripped(t *testing.T) {
	src := `package com.example
class KtVararg {
  @SimpleFunction
  fun Join(separator: String, vararg items: String): String { return ""; }
  @SimpleFunction
  fun Run(crossinline cb: (String) -> Unit, noinline other: (String) -> Unit): String { return ""; }
}`
	decls := a3Decls(t, "KtVararg.kt", "kotlin", src)
	if len(decls) != 2 {
		t.Fatalf("want 2 decls, got %+v", decls)
	}
	if len(decls[0].ParamNames) != 2 || decls[0].ParamNames[0] != "separator" || decls[0].ParamNames[1] != "items" {
		t.Fatalf("vararg param names wrong: %+v", decls[0].ParamNames)
	}
	if len(decls[1].ParamNames) != 2 || decls[1].ParamNames[0] != "cb" || decls[1].ParamNames[1] != "other" {
		t.Fatalf("crossinline/noinline param names wrong: %+v", decls[1].ParamNames)
	}
	ctx, _ := a3Ctx(t, "KtVararg.kt", "kotlin", src)
	for _, d := range (&NamingConventionRule{}).Check(ctx) {
		if strings.Contains(d.Message, "vararg") || strings.Contains(d.Message, "crossinline") || strings.Contains(d.Message, "noinline") {
			t.Fatalf("modifier must not leak into a naming warning, got %+v", d)
		}
	}
}

// --- P1-6: dispatchEvent sequential check warns on a derived local ---

func TestA3_P1_6_DerivedLocalPasses(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
public class DispLocal extends AndroidNonvisibleComponent {
  @SimpleEvent
  public void Fired(String message) {
    String upper = message.toUpperCase();
    EventDispatcher.dispatchEvent(this, "Fired", upper);
  }
}`
	ctx, _ := a3Ctx(t, "DispLocal.java", "java", src)
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("passing a derived local must not warn, got %+v", diags)
	}
}

func TestA3_P1_6_SwappedParamsStillWarn(t *testing.T) {
	ctx, _ := a3Ctx(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Graded", grade, name);`))
	diags := (&DispatchEventRule{}).Check(ctx)
	// One swapped pair is one warning (2026-11-23 audit P2-8).
	if len(diags) != 1 || !a3Has(diags, "WARNING", "out of order") {
		t.Fatalf("swapped parameters must still warn once, got %+v", diags)
	}
}

// --- P1-7: Unicode identifiers ---

func TestA3_P1_7_UnicodeParamPasses(t *testing.T) {
	src := `package com.example;
public class UniParam extends AndroidNonvisibleComponent {
  @SimpleFunction
  public String Echo(String café) { return café; }
}`
	ctx, _ := a3Ctx(t, "UniParam.java", "java", src)
	if diags := (&NamingConventionRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("café is valid lowerCamelCase and must not warn, got %+v", diags)
	}
}

func TestA3_P1_7_UnicodeMethodStillWarnsWithRealSuggestion(t *testing.T) {
	src := `package com.example;
public class UniMethod extends AndroidNonvisibleComponent {
  @SimpleFunction
  public String café(String s) { return s; }
}`
	ctx, _ := a3Ctx(t, "UniMethod.java", "java", src)
	diags := (&NamingConventionRule{}).Check(ctx)
	if len(diags) != 1 || !strings.Contains(diags[0].Message, `"Café"`) {
		t.Fatalf("lowercase Unicode method must warn suggesting Café, got %+v", diags)
	}
}

func TestA3_P1_7_UnicodeEnumConstPasses(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.common.OptionList;
public class UniEnum extends AndroidNonvisibleComponent {
  public enum Size implements OptionList<String> {
    CAFÉ, LARGE
  }
  @SimpleFunction
  public String GetSize(Size s) { return ""; }
}`
	ctx, _ := a3Ctx(t, "UniEnum.java", "java", src)
	// The constant's recorded name must be the full "CAFÉ", not the
	// ASCII-truncated "CAF" the old ident regex produced.
	found := false
	for _, e := range scanOptionEnums(ctx.Files[0]) {
		for _, c := range e.consts {
			if c.name == "CAFÉ" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("enum constant must be recorded as CAFÉ, got %+v", scanOptionEnums(ctx.Files[0]))
	}
	for _, d := range (&NamingConventionRule{}).Check(ctx) {
		if strings.Contains(d.Message, "CAFÉ") {
			t.Fatalf("CAFÉ is a valid enum constant and must not warn, got %+v", d)
		}
	}
}

// --- P2-1 + F7: scanOptionEnums truncation ---

func TestA3_P2_1_EnumConstWithClassBody(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.common.OptionList;
public class EnumBody extends AndroidNonvisibleComponent {
  public enum Size implements OptionList<String> {
    SMALL {
      @Override public String toString() { return "s"; }
    },
    medium,
    LARGE
  }
}`
	ctx, _ := a3Ctx(t, "EnumBody.java", "java", src)
	diags := (&NamingConventionRule{}).Check(ctx)
	if !a3Has(diags, "WARNING", `"medium"`) {
		t.Fatalf("lowercase choice medium after a class-body constant must warn, got %+v", diags)
	}
}

// --- C-P2-2: annotated constants and char-literal ';' ---

func TestA3_C_P2_2_AnnotatedEnumConstKept(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.common.OptionList;
public class EnumAnnot extends AndroidNonvisibleComponent {
  public enum Size implements OptionList<String> {
    @Deprecated SMALL,
    @A @B(1, 2) medium,
    LARGE
  }
}`
	ctx, _ := a3Ctx(t, "EnumAnnot.java", "java", src)
	var names []string
	for _, e := range scanOptionEnums(ctx.Files[0]) {
		for _, c := range e.consts {
			names = append(names, c.name)
		}
	}
	want := []string{"SMALL", "medium", "LARGE"}
	if len(names) != len(want) {
		t.Fatalf("annotated constants must be kept, got %v, want %v", names, want)
	}
	for i, w := range want {
		if names[i] != w {
			t.Fatalf("constant %d = %q, want %q (all: %v)", i, names[i], w, names)
		}
	}
}

func TestA3_C_P2_2_CharLiteralSemicolonKept(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.common.OptionList;
public class EnumSemi extends AndroidNonvisibleComponent {
  public enum Sep implements OptionList<String> {
    COMMA(','),
    SEMI(';'),
    colon(':')
  }
}`
	ctx, _ := a3Ctx(t, "EnumSemi.java", "java", src)
	var names []string
	for _, e := range scanOptionEnums(ctx.Files[0]) {
		for _, c := range e.consts {
			names = append(names, c.name)
		}
	}
	want := []string{"COMMA", "SEMI", "colon"}
	if len(names) != len(want) {
		t.Fatalf("';' inside a char literal must not cut the list, got %v, want %v", names, want)
	}
	for i, w := range want {
		if names[i] != w {
			t.Fatalf("constant %d = %q, want %q (all: %v)", i, names[i], w, names)
		}
	}
	// The lowercase constant after the ';' literal must still be
	// seen by the naming rule, proving the list was not truncated.
	diags := (&NamingConventionRule{}).Check(ctx)
	if !a3Has(diags, "WARNING", `"colon"`) {
		t.Fatalf("lowercase choice colon after ';' literal must warn, got %+v", diags)
	}
}

func TestA3_F7_EnumBraceInComment(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.common.OptionList;
public class EnumComment extends AndroidNonvisibleComponent {
  public enum Size implements OptionList<String> {
    SMALL, // closing brace } in a comment
    medium,
    LARGE;
  }
}`
	ctx, _ := a3Ctx(t, "EnumComment.java", "java", src)
	diags := (&NamingConventionRule{}).Check(ctx)
	if !a3Has(diags, "WARNING", `"medium"`) {
		t.Fatalf("} in a comment must not truncate the constant list, got %+v", diags)
	}
}

// --- P2-2: commented-out enum must not count ---

func TestA3_P2_2_CommentedOutEnumIgnored(t *testing.T) {
	src := `package com.example;
public class CommentEnum extends AndroidNonvisibleComponent {
  // enum OldSize implements OptionList { SMALL, MEDIUM }
  @SimpleFunction
  public OldSize GetSize() { return null; }
}`
	ctx, _ := a3Ctx(t, "CommentEnum.java", "java", src)
	diags := (&BlockReturnTypeRule{}).Check(ctx)
	if !a3Has(diags, "ERROR", "OldSize") {
		t.Fatalf("commented-out enum must not make OldSize a block type, got %+v", diags)
	}
}

func TestA3_P2_2_RealEnumStillAccepted(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.common.OptionList;
public class RealEnum extends AndroidNonvisibleComponent {
  public enum OldSize implements OptionList<String> { SMALL, MEDIUM }
  @SimpleFunction
  public OldSize GetSize() { return null; }
}`
	ctx, _ := a3Ctx(t, "RealEnum.java", "java", src)
	if diags := (&BlockReturnTypeRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("real OptionList enum must still be accepted, got %+v", diags)
	}
}

// --- P2-3: DuplicateBlockRule getter Text + setter text ---

func TestA3_P2_3_PropertyCaseMismatchWarns(t *testing.T) {
	ctx := &SourceContext{Decls: []blockDecl{
		{Class: "MyExt", Kind: "property", Name: "Text", ReturnType: "String", Params: nil, File: "MyExt.java", Line: 10},
		{Class: "MyExt", Kind: "property", Name: "text", ReturnType: "void", Params: []string{"String"}, File: "MyExt.java", Line: 15},
	}}
	diags := (&DuplicateBlockRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "WARNING" {
		t.Fatalf("getter Text + setter text must be one case WARNING, got %+v", diags)
	}
	if strings.Contains(diags[0].Message, "propertys") || !strings.Contains(diags[0].Message, "properties") {
		t.Fatalf("message must say \"properties\", not \"propertys\": %q", diags[0].Message)
	}
}

func TestA3_P2_3_SameNamePairStillPasses(t *testing.T) {
	ctx := &SourceContext{Decls: []blockDecl{
		{Class: "MyExt", Kind: "property", Name: "Text", ReturnType: "String", Params: nil, File: "MyExt.java", Line: 10},
		{Class: "MyExt", Kind: "property", Name: "Text", ReturnType: "void", Params: []string{"String"}, File: "MyExt.java", Line: 15},
	}}
	if diags := (&DuplicateBlockRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("same-name getter+setter pair must pass, got %+v", diags)
	}
}

// --- P2-4: MinSdkApiRule line number ---

func TestA3_P2_4_MinSdkErrorCarriesLine(t *testing.T) {
	src := "package com.example;\n" +
		"import java.time.LocalDate;\n" +
		"public class MinSdkTime extends AndroidNonvisibleComponent {\n" +
		"  @SimpleFunction\n" +
		"  public String Today() {\n" +
		"    LocalDate d = LocalDate.now();\n" +
		"    return d.toString();\n" +
		"  }\n" +
		"}\n"
	sf := scanTestFile(t, "MinSdkTime.java", "java", src)
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf), Cfg: &config.Config{MinSDK: 7}}
	diags := (&MinSdkApiRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" {
		t.Fatalf("want one min-sdk ERROR, got %+v", diags)
	}
	if diags[0].File != "MinSdkTime.java:6" {
		t.Fatalf("diagnostic must carry the first-use line 6, got File %q", diags[0].File)
	}
}

func TestA3_P2_4_UnusedImportStillPasses(t *testing.T) {
	src := "package com.example;\n" +
		"import java.time.LocalDate;\n" +
		"public class MinSdkUnused extends AndroidNonvisibleComponent {\n" +
		"  @SimpleFunction\n" +
		"  public String Hi() { return \"hi\"; }\n" +
		"}\n"
	sf := scanTestFile(t, "MinSdkUnused.java", "java", src)
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf), Cfg: &config.Config{MinSDK: 7}}
	if diags := (&MinSdkApiRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("unused import must not flag, got %+v", diags)
	}
}

// --- P2-5: Kotlin nested-paren function-type params ---

func TestA3_P2_5_KotlinNestedParensSeen(t *testing.T) {
	src := "package com.example\n" +
		"class KtNested {\n" +
		"  @SimpleFunction\n" +
		"  fun Foo(cb: (Int, (String) -> Unit) -> Unit): HashMap<String, String> { return HashMap() }\n" +
		"}\n"
	decls := a3Decls(t, "KtNested.kt", "kotlin", src)
	if len(decls) != 1 || decls[0].Name != "Foo" {
		t.Fatalf("nested-paren Kotlin method invisible: %+v", decls)
	}
	ctx, _ := a3Ctx(t, "KtNested.kt", "kotlin", src)
	diags := (&BlockReturnTypeRule{}).Check(ctx)
	if !a3Has(diags, "ERROR", "HashMap") {
		t.Fatalf("nested-paren method must still flag the HashMap return, got %+v", diags)
	}
}

func TestA3_P2_5_KotlinNestedDefaultValueSeen(t *testing.T) {
	src := "package com.example\n" +
		"class KtNestedDef {\n" +
		"  @SimpleFunction\n" +
		"  fun Foo(x: Int = foo(bar(1))): String { return \"\" }\n" +
		"}\n"
	decls := a3Decls(t, "KtNestedDef.kt", "kotlin", src)
	if len(decls) != 1 || decls[0].Name != "Foo" {
		t.Fatalf("doubly-nested default value hid the method: %+v", decls)
	}
}

// --- P2-6: dispatchEvent qualifier split across lines ---

func TestA3_P2_6_SplitQualifierChecked(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
public class QualSplit extends AndroidNonvisibleComponent {
  @SimpleEvent
  public void Fired(String message) {
    EventDispatcher
        .dispatchEvent(this, "WrongName", message);
  }
}`
	ctx, _ := a3Ctx(t, "QualSplit.java", "java", src)
	diags := (&DispatchEventRule{}).Check(ctx)
	if !a3Has(diags, "ERROR", `"WrongName"`) {
		t.Fatalf("split qualifier must still catch the name mismatch, got %+v", diags)
	}
}

// --- Build F4: splitParams char-literal comma ---

func TestA3_F4_CharLiteralComma(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
public class CharComma extends AndroidNonvisibleComponent {
  @SimpleEvent
  public void Chosen(char sep, String name) {
    EventDispatcher.dispatchEvent(this, "Chosen", ',', name);
  }
}`
	ctx, _ := a3Ctx(t, "CharComma.java", "java", src)
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("',' argument must count as one argument, got %+v", diags)
	}
}

func TestA3_F4_RealCountMismatchStillErrors(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
public class CharCommaBad extends AndroidNonvisibleComponent {
  @SimpleEvent
  public void Chosen(char sep, String name) {
    EventDispatcher.dispatchEvent(this, "Chosen", ',', name, sep);
  }
}`
	ctx, _ := a3Ctx(t, "CharCommaBad.java", "java", src)
	diags := (&DispatchEventRule{}).Check(ctx)
	if !a3Has(diags, "ERROR", "3 argument(s)") {
		t.Fatalf("three values for two parameters must still error, got %+v", diags)
	}
}

// --- P1-1 control: single-line annotation still works ---

func TestA3_P1_1_SingleLineControl(t *testing.T) {
	src := strings.Replace(a3MultiAnnoSrc, "@SimpleEvent(description = \"This is a very long description \"\n      + \"that wraps onto a second line\")", "@SimpleEvent(description = \"Short.\")", 1)
	ctx, _ := a3Ctx(t, "SingleAnno.java", "java", src)
	if len(ctx.Decls) != 1 {
		t.Fatalf("single-line control member missing: %+v", ctx.Decls)
	}
	diags := (&DispatchEventRule{}).Check(ctx)
	if !a3Has(diags, "ERROR", `"WrongName"`) {
		t.Fatalf("single-line control must catch the mismatch, got %+v", diags)
	}
}
