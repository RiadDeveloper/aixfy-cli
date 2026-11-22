package analyzer

import (
	"strings"
	"testing"
)

func dispatchTestSrc(body string) string {
	return `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
@DesignerComponent(version = 1, description = "")
public class Ev extends AndroidNonvisibleComponent {
  public Ev(ComponentContainer container) { super(container); }
  @SimpleEvent(description = "")
  public void Graded(String name, int grade) {
` + body + `
  }
  @SimpleFunction(description = "")
  public void Helper() {
    EventDispatcher.dispatchEvent(this, "Graded", name, grade);
  }
}`
}

func TestDispatchEventRuleCorrectCodePasses(t *testing.T) {
	sf := scanTestFile(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Graded", name, grade);`))
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("correct dispatchEvent must pass, got %+v", diags)
	}
}

func TestDispatchEventRuleNameMismatchIsError(t *testing.T) {
	sf := scanTestFile(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Grade", name, grade);`))
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	diags := (&DispatchEventRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" || !strings.Contains(diags[0].Message, `"Grade"`) {
		t.Fatalf("want one name-mismatch ERROR, got %+v", diags)
	}
}

func TestDispatchEventRuleCountMismatchIsError(t *testing.T) {
	for _, body := range []string{
		`    EventDispatcher.dispatchEvent(this, "Graded", name);`,
		`    EventDispatcher.dispatchEvent(this, "Graded", name, grade, name);`,
	} {
		sf := scanTestFile(t, "Ev.java", "java", dispatchTestSrc(body))
		ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
		diags := (&DispatchEventRule{}).Check(ctx)
		if len(diags) != 1 || diags[0].Level != "ERROR" || !strings.Contains(diags[0].Message, "argument") {
			t.Fatalf("body %q: want one count-mismatch ERROR, got %+v", body, diags)
		}
	}
}

func TestDispatchEventRuleSequentialIsWarning(t *testing.T) {
	cases := []struct {
		body string
		want string
		n    int
	}{
		// Swapping two arguments is wrong in both slots, so it
		// warns twice — once per misplaced argument.
		{`    EventDispatcher.dispatchEvent(this, "Graded", grade, name);`, "out of order", 2},
		{`    EventDispatcher.dispatchEvent(this, "Graded", name, other);`, "not a parameter", 1},
	}
	for _, c := range cases {
		sf := scanTestFile(t, "Ev.java", "java", dispatchTestSrc(c.body))
		ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
		diags := (&DispatchEventRule{}).Check(ctx)
		if len(diags) != c.n {
			t.Fatalf("body %q: want %d warning(s), got %+v", c.body, c.n, diags)
		}
		for _, d := range diags {
			if d.Level != "WARNING" || !strings.Contains(d.Message, c.want) {
				t.Fatalf("body %q: want a %q WARNING, got %+v", c.body, c.want, d)
			}
		}
	}
	// An expression in a slot is fine — it fills the slot without
	// naming a parameter.
	sf := scanTestFile(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Graded", name, grade + 1);`))
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("expression argument must pass, got %+v", diags)
	}
}

func TestDispatchEventRuleSkipsNonLiteralAndOutside(t *testing.T) {
	// Computed event name: no name check (count still passes).
	sf := scanTestFile(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, eventName, name, grade);`))
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("non-literal event name must pass, got %+v", diags)
	}
	// A multi-line call inside the event still checks.
	sf = scanTestFile(t, "Ev.java", "java", dispatchTestSrc("    EventDispatcher.dispatchEvent(\n      this, \"Grade\",\n      name, grade);"))
	ctx = &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 1 || diags[0].Level != "ERROR" {
		t.Fatalf("multi-line call must still catch the name mismatch, got %+v", diags)
	}
	// The dispatchEvent in Helper() (not an event method) is not
	// checked: it references names that do not exist there, and the
	// rule only covers calls inside event methods.
	sf = scanTestFile(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Graded", name, grade);`))
	ctx = &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("call outside the event method must not be checked, got %+v", diags)
	}
}

func TestDispatchEventRuleKotlin(t *testing.T) {
	src := `package com.example
import com.google.appinventor.components.annotations.*
import com.google.appinventor.components.runtime.EventDispatcher
@DesignerComponent(version = 1, description = "")
class EvKt(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleEvent(description = "")
  fun Graded(name: String, grade: Int) {
    EventDispatcher.dispatchEvent(this, "Graded", name, grade)
  }
}`
	sf := scanTestFile(t, "EvKt.kt", "kotlin", src)
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("correct Kotlin dispatchEvent must pass, got %+v", diags)
	}
	bad := strings.Replace(src, `"Graded", name, grade`, `"Grade", grade, name`, 1)
	sf = scanTestFile(t, "EvKt.kt", "kotlin", bad)
	ctx = &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	diags := (&DispatchEventRule{}).Check(ctx)
	var errors, warnings int
	for _, d := range diags {
		if d.Level == "ERROR" {
			errors++
		} else {
			warnings++
		}
	}
	if errors != 1 || warnings != 2 {
		t.Fatalf("Kotlin bad call: want 1 ERROR (name) + 2 WARNINGS (both slots swapped), got %+v", diags)
	}
}
