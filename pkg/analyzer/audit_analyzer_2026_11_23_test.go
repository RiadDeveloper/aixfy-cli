package analyzer

// Regression tests for the 2026-11-23 analyzer audit
// (audit-2026-11-23-analyzer.md): 7 P1 + 9 P2 findings.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/blocks"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

func audit23Diags(t *testing.T, path, lang, src string, rule SourceRule) []Diagnostic {
	t.Helper()
	sf := scanTestFile(t, path, lang, src)
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	return rule.Check(ctx)
}

// P1-1: a concatenated string literal "Fir" + "ed" is the
// compile-time constant "Fired" — it must pass.
func TestAudit23ConcatEventNamePasses(t *testing.T) {
	diags := audit23Diags(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Grad" + "ed", name, grade);`), &DispatchEventRule{})
	if len(diags) != 0 {
		t.Fatalf("concatenated event name must pass, got %+v", diags)
	}
	// ... but a concatenation that still spells the wrong name errors.
	diags = audit23Diags(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Grad" + "e", name, grade);`), &DispatchEventRule{})
	if len(diags) != 1 || diags[0].Level != "ERROR" || !strings.Contains(diags[0].Message, `"Grade"`) {
		t.Fatalf("wrong concatenated name: want one ERROR naming \"Grade\", got %+v", diags)
	}
	// A concatenation with a non-literal part skips the name check.
	diags = audit23Diags(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Grad" + suffix, name, grade);`), &DispatchEventRule{})
	if len(diags) != 0 {
		t.Fatalf("non-literal concatenation must skip the name check, got %+v", diags)
	}
}

// P1-2: a single `new Object[]{...}` varargs array carries both
// values — it must not count as one argument.
func TestAudit23VarargsArrayPasses(t *testing.T) {
	diags := audit23Diags(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Graded", new Object[]{name, grade});`), &DispatchEventRule{})
	if len(diags) != 0 {
		t.Fatalf("new Object[]{name, grade} must pass, got %+v", diags)
	}
	diags = audit23Diags(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Graded", new Object[]{name});`), &DispatchEventRule{})
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "1 argument(s)") {
		t.Fatalf("one-element varargs array: want one count ERROR, got %+v", diags)
	}
}

// P1-3: a Kotlin raw string / Java text block """Graded""" is the
// name Graded — it must pass.
func TestAudit23RawStringEventNamePasses(t *testing.T) {
	src := `package com.example
import com.google.appinventor.components.annotations.*
import com.google.appinventor.components.runtime.EventDispatcher
@DesignerComponent(version = 1, description = "")
class EvKt(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleEvent(description = "")
  fun Graded(name: String, grade: Int) {
    EventDispatcher.dispatchEvent(this, """Graded""", name, grade)
  }
}`
	diags := audit23Diags(t, "EvKt.kt", "kotlin", src, &DispatchEventRule{})
	if len(diags) != 0 {
		t.Fatalf("raw-string event name must pass, got %+v", diags)
	}
	bad := strings.Replace(src, `"""Graded"""`, `"""Grade"""`, 1)
	diags = audit23Diags(t, "EvKt.kt", "kotlin", bad, &DispatchEventRule{})
	if len(diags) != 1 || diags[0].Level != "ERROR" || !strings.Contains(diags[0].Message, `"Grade"`) {
		t.Fatalf("wrong raw-string name: want one ERROR naming \"Grade\", got %+v", diags)
	}
}

// P1-4: Kotlin named arguments must not skip the checks.
func TestAudit23KotlinNamedArgumentsChecked(t *testing.T) {
	src := `package com.example
import com.google.appinventor.components.annotations.*
import com.google.appinventor.components.runtime.EventDispatcher
@DesignerComponent(version = 1, description = "")
class EvKt(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleEvent(description = "")
  fun Graded(name: String, grade: Int) {
    EventDispatcher.dispatchEvent(component = this, eventName = "Wrong", message = name, grade = grade)
  }
}`
	// Note: the event's params are (name, grade); the named args
	// above use the wrong event name, so at least the name ERROR
	// must fire. (Kotlin named args use the call-site parameter
	// names of dispatchEvent itself — component/eventName — for the
	// first two; the trailing ones are the event's values.)
	diags := audit23Diags(t, "EvKt.kt", "kotlin", src, &DispatchEventRule{})
	var errors int
	for _, d := range diags {
		if d.Level == "ERROR" {
			errors++
		}
	}
	if errors < 1 {
		t.Fatalf("named-argument call with wrong event name must error, got %+v", diags)
	}
	for _, d := range diags {
		if strings.Contains(d.Message, `"Wrong"`) {
			return
		}
	}
	t.Fatalf("no diagnostic names the wrong event name \"Wrong\": %+v", diags)
}

// P2-3: when the named event exists, the message must not claim it
// does not exist, and the count is checked against that event.
func TestAudit23CrossEventMessage(t *testing.T) {
	src := dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Other", name, grade);`)
	// Add a second event "Other" with one parameter to the file.
	src = strings.Replace(src, `  @SimpleFunction(description = "")`, `  @SimpleEvent(description = "")
  public void Other(String only) {
    EventDispatcher.dispatchEvent(this, "Other", only);
  }
  @SimpleFunction(description = "")`, 1)
	diags := audit23Diags(t, "Ev.java", "java", src, &DispatchEventRule{})
	// Two args against Other's one parameter: the name ERROR plus a
	// count ERROR measured against Other's parameters, not Graded's.
	if len(diags) != 2 {
		t.Fatalf("cross-event dispatch: want 2 diagnostics (name + count against Other), got %+v", diags)
	}
	for _, d := range diags {
		if d.Level != "ERROR" {
			t.Fatalf("cross-event diagnostics must be errors, got %+v", diags)
		}
		if strings.Contains(d.Message, "no event with that name exists") {
			t.Fatalf("message must not claim the named event does not exist: %q", d.Message)
		}
	}
	joined := diags[0].Message + "\n" + diags[1].Message
	if !strings.Contains(joined, `"Other"`) || !strings.Contains(joined, `"Graded"`) {
		t.Fatalf("diagnostics must name both events: %q", joined)
	}
	if !strings.Contains(joined, `event "Other" declares 1 parameter(s)`) {
		t.Fatalf("count check must use Other's 1 parameter, not Graded's 2: %q", joined)
	}
}

// P1-6: a multi-line raw-string annotation must not swallow the
// member that follows it — the member stays visible to every rule.
func TestAudit23RawStringAnnotationKeepsMember(t *testing.T) {
	src := `package com.example
import com.google.appinventor.components.annotations.*
import com.google.appinventor.components.runtime.EventDispatcher
@DesignerComponent(version = 1, description = "")
class EvKt(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleEvent(description = """
    A very long description
    spanning several lines
    to shift the line count.
    """)
  fun Fired(message: String) {
    EventDispatcher.dispatchEvent(this, "Fired", message, message)
  }
  @SimpleFunction(description = "")
  fun lowercase_name(text: String): String { return text }
}`
	sf := scanTestFile(t, "EvKt.kt", "kotlin", src)
	decls := scanBlocks(sf)
	var found bool
	for _, d := range decls {
		if d.Name == "Fired" && d.Kind == "event" {
			found = true
		}
	}
	if !found {
		t.Fatalf("event Fired after a raw-string annotation must still be scanned, got decls %+v", decls)
	}
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: decls}
	diags := (&DispatchEventRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" || !strings.Contains(diags[0].Message, "2 argument(s)") {
		t.Fatalf("wrong arg count after a raw-string annotation must error, got %+v", diags)
	}
	// The naming rule must also see the member after it.
	ndiags := (&NamingConventionRule{}).Check(ctx)
	var named bool
	for _, d := range ndiags {
		if strings.Contains(d.Message, "lowercase_name") {
			named = true
		}
	}
	if !named {
		t.Fatalf("naming rule must still see lowercase_name, got %+v", ndiags)
	}
}

// P1-6 (Java text block): the same shape in Java.
func TestAudit23TextBlockAnnotationKeepsMember(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
@DesignerComponent(version = 1, description = "")
public class Ev extends AndroidNonvisibleComponent {
  public Ev(ComponentContainer container) { super(container); }
  @SimpleEvent(description = """
    A very long description
    spanning several lines.
    """)
  public void Fired(String message) {
    EventDispatcher.dispatchEvent(this, "Fired", message, message);
  }
}`
	sf := scanTestFile(t, "Ev.java", "java", src)
	decls := scanBlocks(sf)
	var found bool
	for _, d := range decls {
		if d.Name == "Fired" && d.Kind == "event" {
			found = true
		}
	}
	if !found {
		t.Fatalf("event Fired after a text-block annotation must still be scanned, got decls %+v", decls)
	}
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: decls}
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 1 {
		t.Fatalf("wrong arg count after a text-block annotation must error, got %+v", diags)
	}
}

// P1-5: a wildcard import plus an unqualified use must flag.
func TestAudit23MinSdkWildcardImport(t *testing.T) {
	cfg := &config.Config{MinSDK: 7}
	ctx := &SourceContext{Cfg: cfg, Files: []SourceFile{
		{Path: "A.java", Lang: "java", Lines: []string{
			"package x;",
			"import java.util.stream.*;",
			"import java.time.*;",
			"public class A {",
			"  public void M(String text) { Stream.of(text).count(); LocalDate.now(); }",
			"}",
		}, Imports: []string{"java.util.stream.*", "java.time.*"}},
	}}
	diags := (&MinSdkApiRule{}).Check(ctx)
	if len(diags) != 2 {
		t.Fatalf("wildcard imports with unqualified use must flag both APIs, got %+v", diags)
	}
	// ... but a wildcard import with no use at all must not flag.
	ctx.Files[0].Lines[4] = "  public void M(String text) { System.out.println(text); }"
	if diags := (&MinSdkApiRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("unused wildcard imports must not flag, got %+v", diags)
	}
	// A wildcard import of an enclosing package (java.util.*) also
	// covers the single-class APIs under it (Optional, Base64).
	ctx.Files[0] = SourceFile{Path: "B.java", Lang: "java", Lines: []string{
		"package x;",
		"import java.util.*;",
		"public class B {",
		"  public void M() { Optional.empty(); }",
		"}",
	}, Imports: []string{"java.util.*"}}
	if diags := (&MinSdkApiRule{}).Check(ctx); len(diags) != 1 || !strings.Contains(diags[0].Message, "java.util.Optional") {
		t.Fatalf("java.util.* + Optional.empty() must flag Optional, got %+v", diags)
	}
}

// P2-2: a same-named local shadowing the imported class must not flag.
func TestAudit23MinSdkShadowedImport(t *testing.T) {
	cfg := &config.Config{MinSDK: 7}
	ctx := &SourceContext{Cfg: cfg, Files: []SourceFile{
		{Path: "A.java", Lang: "java", Lines: []string{
			"package x;",
			"import java.time.LocalDate;",
			"public class A {",
			"  public String M() { String LocalDate = \"2024-01-01\"; return LocalDate; }",
			"}",
		}, Imports: []string{"java.time.LocalDate"}},
	}}
	if diags := (&MinSdkApiRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("shadowed import must not flag, got %+v", diags)
	}
	// A real use on another line still flags.
	ctx.Files[0].Lines[3] = "  public String M() { String LocalDate = \"2024-01-01\"; return LocalDate.now().toString(); }"
	// (LocalDate.now() here refers to the local String, not the
	// class — so it must still NOT flag: the word is the variable.)
	if diags := (&MinSdkApiRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("use of the shadowing variable must not flag, got %+v", diags)
	}
	ctx.Files[0].Lines[3] = "  public String M() { java.time.LocalDate d = java.time.LocalDate.now(); return d.toString(); }"
	if diags := (&MinSdkApiRule{}).Check(ctx); len(diags) != 1 {
		t.Fatalf("a fully-qualified use must still flag, got %+v", diags)
	}
	// A parameter named like the class shadows it on its own line.
	ctx.Files[0] = SourceFile{Path: "B.java", Lang: "java", Lines: []string{
		"package x;",
		"import java.time.LocalDate;",
		"public class B {",
		"  public String M(String LocalDate) { return LocalDate; }",
		"}",
	}, Imports: []string{"java.time.LocalDate"}}
	if diags := (&MinSdkApiRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("parameter shadowing the import must not flag, got %+v", diags)
	}
}

// P1-7: Xtend sources are scanned like Java/Kotlin ones — the
// audit's three injected violations must all be caught.
func TestAudit23XtendScanned(t *testing.T) {
	src := `package com.example
import com.google.appinventor.components.annotations.*
import com.google.appinventor.components.runtime.EventDispatcher
@DesignerComponent(version = 1, description = "")
class XtendProbe extends AndroidNonvisibleComponent {
  new(ComponentContainer container) {
    super(container)
  }
  @SimpleFunction(description = "Greets.")
  def String greet(String name) {
    return "Hi, " + name
  }
  @SimpleFunction(description = "DUPLICATE of greet.")
  def String greet(String name) {
    return "Hi, " + name
  }
  @SimpleFunction(description = "Bad return type.")
  def java.util.HashMap<String, String> badType() {
    return null
  }
  @SimpleFunction(description = "lowercase name.")
  def String lowercase_name(String text) {
    return text
  }
  @SimpleEvent(description = "Fired.")
  def void Fired(String message) {
    EventDispatcher.dispatchEvent(this, "Fired", message, message)
  }
}`
	sf := scanTestFile(t, "XtendProbe.xtend", "xtend", src)
	decls := scanBlocks(sf)
	if len(decls) != 5 {
		t.Fatalf("Xtend file: want 5 decls, got %+v", decls)
	}
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: decls}
	var dup, badType, naming, dispatch bool
	for _, d := range (&DuplicateBlockRule{}).Check(ctx) {
		if strings.Contains(d.Message, "greet") {
			dup = true
		}
	}
	for _, d := range (&BlockReturnTypeRule{}).Check(ctx) {
		if strings.Contains(d.Message, "badType") {
			badType = true
		}
	}
	for _, d := range (&NamingConventionRule{}).Check(ctx) {
		if strings.Contains(d.Message, "lowercase_name") {
			naming = true
		}
	}
	for _, d := range (&DispatchEventRule{}).Check(ctx) {
		if d.Level == "ERROR" && strings.Contains(d.Message, "2 argument(s)") {
			dispatch = true
		}
	}
	if !dup || !badType || !naming || !dispatch {
		t.Fatalf("Xtend violations: dup=%v badType=%v naming=%v dispatch=%v", dup, badType, naming, dispatch)
	}
}

// P1-7: a correct Xtend file passes, including a dispatchEvent and
// a template string (which must not unbalance the body scan).
func TestAudit23XtendCorrectPasses(t *testing.T) {
	src := `package com.example
import com.google.appinventor.components.annotations.*
import com.google.appinventor.components.runtime.EventDispatcher
@DesignerComponent(version = 1, description = "")
class XtendOk extends AndroidNonvisibleComponent {
  new(ComponentContainer container) {
    super(container)
  }
  @SimpleFunction(description = "Greets.")
  def String Greet(String name) {
    val msg = '''Hello «name» — with a } brace and // slashes inside'''
    return msg
  }
  @SimpleEvent(description = "Fired.")
  def void Fired(String message) {
    EventDispatcher.dispatchEvent(this, "Fired", message)
  }
}`
	sf := scanTestFile(t, "XtendOk.xtend", "xtend", src)
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	for _, rule := range []SourceRule{&DuplicateBlockRule{}, &BlockReturnTypeRule{}, &NamingConventionRule{}, &DispatchEventRule{}} {
		if diags := rule.Check(ctx); len(diags) != 0 {
			t.Fatalf("correct Xtend file: rule %s must pass, got %+v", rule.Name(), diags)
		}
	}
}

// P2-1: a project-defined Kotlin @Options enum must error early —
// the build would fail ~4 minutes in at the processor stage.
func TestAudit23KotlinOptionsEnumErrors(t *testing.T) {
	src := `package com.example
import com.google.appinventor.components.annotations.*
import com.google.appinventor.components.common.OptionList
@DesignerComponent(version = 1, description = "")
class KtOpts(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  enum class Speed : OptionList<String> {
    SLOW, FAST;
    override fun toUnderlyingValue(): String = name
  }
  @SimpleFunction(description = "")
  fun SetSpeed(@Options(Speed::class) speed: String): String { return speed }
}`
	sf := scanTestFile(t, "KtOpts.kt", "kotlin", src)
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	diags := (&KotlinOptionsEnumRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" || !strings.Contains(diags[0].Message, "Speed") {
		t.Fatalf("project Kotlin @Options enum: want one ERROR naming Speed, got %+v", diags)
	}
	// The same shape in Java must pass: a Java enum is compiled
	// before the processor runs.
	jsrc := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.common.OptionList;
@DesignerComponent(version = 1, description = "")
public class JOpts extends AndroidNonvisibleComponent {
  public enum Speed implements OptionList<String> {
    SLOW, FAST;
    public String toUnderlyingValue() { return name(); }
  }
  @SimpleFunction(description = "")
  public String SetSpeed(@Options(Speed.class) String speed) { return speed; }
}`
	jsf := scanTestFile(t, "JOpts.java", "java", jsrc)
	jctx := &SourceContext{Files: []SourceFile{jsf}, Decls: scanBlocks(jsf)}
	if diags := (&KotlinOptionsEnumRule{}).Check(jctx); len(diags) != 0 {
		t.Fatalf("Java @Options enum must pass, got %+v", diags)
	}
	// A Kotlin enum that does not implement OptionList is not a
	// K05 case (the processor rejects it for another reason).
	plain := strings.Replace(src, "enum class Speed : OptionList<String> {", "enum class Speed {", 1)
	plain = strings.Replace(plain, "    override fun toUnderlyingValue(): String = name\n", "", 1)
	psf := scanTestFile(t, "KtPlain.kt", "kotlin", plain)
	pctx := &SourceContext{Files: []SourceFile{psf}, Decls: scanBlocks(psf)}
	if diags := (&KotlinOptionsEnumRule{}).Check(pctx); len(diags) != 0 {
		t.Fatalf("non-OptionList Kotlin enum must not get the K05 diagnostic, got %+v", diags)
	}
}

// P2-4 + P2-5: acronym suggestions keep the acronym, and the
// component-name warning carries a Suggestion like every sibling.
func TestAudit23NamingAcronymAndSuggestion(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
@DesignerComponent(version = 1, description = "")
public class mycomp extends AndroidNonvisibleComponent {
  public mycomp(ComponentContainer container) { super(container); }
  @SimpleFunction(description = "")
  public String getURL(String userName) { return ""; }
  @SimpleFunction(description = "")
  public String myURLFetcher(String userName) { return ""; }
}`
	sf := scanTestFile(t, "MyComp.java", "java", src)
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	diags := (&NamingConventionRule{}).Check(ctx)
	for _, d := range diags {
		if d.Suggestion == "" {
			t.Fatalf("every naming warning must carry a Suggestion, got %+v", d)
		}
		if strings.Contains(d.Message, `"GetUrl"`) || strings.Contains(d.Message, `"MyUrlfetcher"`) {
			t.Fatalf("suggestion must not mangle the acronym: %q", d.Message)
		}
	}
	var gotURL, gotFetcher, gotComp bool
	for _, d := range diags {
		if strings.Contains(d.Message, `"GetURL"`) {
			gotURL = true
		}
		if strings.Contains(d.Message, `"MyURLFetcher"`) {
			gotFetcher = true
		}
		if strings.Contains(d.Message, `Component name "mycomp"`) && strings.Contains(d.Suggestion, `"Mycomp"`) {
			gotComp = true
		}
	}
	if !gotURL || !gotFetcher || !gotComp {
		t.Fatalf("want GetURL + MyURLFetcher + component suggestions, got %+v", diags)
	}
}

// P2-6: metadata diagnostics point at a source file:line, and say
// so in the message when the source cannot be resolved.
func TestAudit23MetadataRulesPointAtSource(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src", "com", "example")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
@DesignerComponent(version = 1, description = "")
public class Comp extends AndroidNonvisibleComponent {
  public Comp(ComponentContainer container) { super(container); }
  @SimpleProperty(description = "")
  public String text() { return ""; }
}`
	if err := os.WriteFile(filepath.Join(srcDir, "Comp.java"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	fs := &services.FileService{Cwd: dir}
	diags := (&PropertyAlignmentRule{}).Check(fs, nil,
		[]blocks.ComponentMetadata{{Name: "Comp", Type: "com.example.Comp", BlockProperties: []blocks.ComponentProperty{{Name: "text"}}}}, nil)
	if len(diags) != 1 {
		t.Fatalf("want 1 property warning, got %+v", diags)
	}
	if diags[0].File != "src/com/example/Comp.java:7" {
		t.Fatalf("property warning must point at the getter line, got File=%q", diags[0].File)
	}
	// A duplicate component name points at the second component's file.
	diags = (&NamespaceConflictRule{}).Check(fs, nil,
		[]blocks.ComponentMetadata{{Name: "Comp", Type: "com.example.Comp"}, {Name: "Comp", Type: "com.other.Comp"}}, nil)
	if len(diags) != 1 || diags[0].File != "src/com/example/Comp.java:4" {
		t.Fatalf("namespace conflict must point at the class line, got %+v", diags)
	}
	// Unresolvable: no bare component name as File, and the message
	// says the source was not found.
	diags = (&PropertyAlignmentRule{}).Check(fs, nil,
		[]blocks.ComponentMetadata{{Name: "Ghost", BlockProperties: []blocks.ComponentProperty{{Name: "text"}}}}, nil)
	if len(diags) != 1 || diags[0].File != "" || !strings.Contains(diags[0].Message, "no source file found") {
		t.Fatalf("unresolvable component: want empty File + note in message, got %+v", diags)
	}
}

// P2-7: Kotlin Char gets the specific char hint, like Java char.
func TestAudit23KotlinCharHint(t *testing.T) {
	src := `package com.example
import com.google.appinventor.components.annotations.*
@DesignerComponent(version = 1, description = "")
class KtChar(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleFunction(description = "")
  fun EchoChar(c: Char): Char { return c }
}`
	sf := scanTestFile(t, "KtChar.kt", "kotlin", src)
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	diags := (&BlockReturnTypeRule{}).Check(ctx)
	if len(diags) == 0 {
		t.Fatalf("Char return type must error, got no diagnostics")
	}
	for _, d := range diags {
		if !strings.Contains(d.Message, "char is not a block type") {
			t.Fatalf("Char must get the specific char hint, got %+v", diags)
		}
	}
}

// P2-9: @Uses* annotations get fail-fast source coverage.
func TestAudit23UsesAnnotations(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "good.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
@DesignerComponent(version = 1, description = "")
@UsesAssets(fileNames = "good.txt, missing.txt")
@UsesLibraries(libraries = "lib.jar, notes.txt")
@UsesPermission(value = "android.permission.CAMERA")
public class UsesProbe extends AndroidNonvisibleComponent {
  public UsesProbe(ComponentContainer container) { super(container); }
  @SimpleFunction(description = "")
  public String Go() { return ""; }
}`
	sf := scanTestFile(t, "UsesProbe.java", "java", src)
	ctx := &SourceContext{FS: &services.FileService{Cwd: dir}, Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	diags := (&UsesAnnotationsRule{}).Check(ctx)
	var missingAsset, badLib, unknown bool
	for _, d := range diags {
		switch {
		case strings.Contains(d.Message, "missing.txt"):
			missingAsset = d.Level == "ERROR"
		case strings.Contains(d.Message, "notes.txt"):
			badLib = d.Level == "ERROR"
		case strings.Contains(d.Message, "@UsesPermission"):
			unknown = d.Level == "WARNING"
		}
	}
	if !missingAsset || !badLib || !unknown {
		t.Fatalf("Uses checks: missingAsset=%v badLib=%v unknown=%v; got %+v", missingAsset, badLib, unknown, diags)
	}
	if len(diags) != 3 {
		t.Fatalf("want exactly 3 Uses diagnostics (good.txt and lib.jar pass), got %+v", diags)
	}
	// A nested asset path errors too, and a clean file passes.
	src2 := strings.Replace(src, `"good.txt, missing.txt"`, `"sub/good.txt"`, 1)
	src2 = strings.Replace(src2, `libraries = "lib.jar, notes.txt"`, `libraries = "lib.aar"`, 1)
	src2 = strings.Replace(src2, "@UsesPermission(value = \"android.permission.CAMERA\")\n", "", 1)
	sf2 := scanTestFile(t, "UsesProbe2.java", "java", src2)
	ctx2 := &SourceContext{FS: &services.FileService{Cwd: dir}, Files: []SourceFile{sf2}, Decls: scanBlocks(sf2)}
	diags = (&UsesAnnotationsRule{}).Check(ctx2)
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "nested path") {
		t.Fatalf("nested asset path: want exactly 1 nested-path ERROR, got %+v", diags)
	}
	// "@Uses*" mentioned inside a string literal (a description) is
	// example text, not an annotation — it must not flag.
	src3 := `package com.example;
import com.google.appinventor.components.annotations.*;
@DesignerComponent(version = 1, description = "Fixture for the @Uses* annotations.")
public class UsesProbe3 extends AndroidNonvisibleComponent {
  public UsesProbe3(ComponentContainer container) { super(container); }
}`
	sf3 := scanTestFile(t, "UsesProbe3.java", "java", src3)
	ctx3 := &SourceContext{FS: &services.FileService{Cwd: dir}, Files: []SourceFile{sf3}, Decls: scanBlocks(sf3)}
	if diags := (&UsesAnnotationsRule{}).Check(ctx3); len(diags) != 0 {
		t.Fatalf("@Uses* inside a string literal must not flag, got %+v", diags)
	}
}

// P2-8: one swapped pair produces exactly one warning.
func TestAudit23SwapIsOneWarning(t *testing.T) {
	diags := audit23Diags(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Graded", grade, name);`), &DispatchEventRule{})
	if len(diags) != 1 || diags[0].Level != "WARNING" || !strings.Contains(diags[0].Message, "swapped") {
		t.Fatalf("one swap: want exactly 1 WARNING mentioning the swap, got %+v", diags)
	}
}
