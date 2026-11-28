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
		// Swapping two arguments is one swap, so it warns once —
		// the two misplaced slots describe the same mistake.
		{`    EventDispatcher.dispatchEvent(this, "Graded", grade, name);`, "out of order", 1},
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
	// A non-parameter identifier in a slot (a local derived from a
	// parameter, a constant) is fine — dispatchEvent just forwards
	// values — so it must not warn.
	sf := scanTestFile(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Graded", name, other);`))
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("non-parameter identifier must pass, got %+v", diags)
	}
	// An expression in a slot is fine — it fills the slot without
	// naming a parameter.
	sf = scanTestFile(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Graded", name, grade + 1);`))
	ctx = &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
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
	if errors != 1 || warnings != 1 {
		t.Fatalf("Kotlin bad call: want 1 ERROR (name) + 1 WARNING (one swapped pair), got %+v", diags)
	}
}

func TestCodeTextPreservesLength(t *testing.T) {
	// codeText feeds byte offsets (method bodies, diagnostic
	// lines), so its output must be exactly as long as its input:
	// one byte out per byte in, comments replaced by spaces.
	// A multi-line /* */ comment used to drop the bytes before
	// the closing "*/", shifting every offset after it — the rule
	// then read a later method's body and flagged correct
	// dispatchEvent calls in AdMob (AdLoaded/AdImpression).
	lines := []string{
		`package com.example;`,
		`/* A block comment`,
		`   spanning several lines`,
		`   with a } brace inside */`,
		`public class Ev {`,
		`  // a line comment with "quotes" and { braces }`,
		`  String s = "a } brace { in a string"; // trailing`,
		`  /* inline */ int x = 1;`,
		`  /** Javadoc`,
		`   * more doc here`,
		`   */`,
		`}`,
	}
	got := codeText(lines)
	want := 0
	for _, l := range lines {
		want += len(l) + 1
	}
	if len(got) != want {
		t.Fatalf("codeText length: got %d, want %d (input length); offsets after a block comment would shift", len(got), want)
	}
	// And the cleaned text must still contain the code lines.
	for _, frag := range []string{`String s = "a } brace { in a string"`, `int x = 1;`} {
		if !strings.Contains(got, frag) {
			t.Fatalf("codeText lost code: %q not in output", frag)
		}
	}
}

func TestCodeTextTextBlocksAndRawStrings(t *testing.T) {
	// FP2-16: codeText used to read the first two quotes of a
	// """ text block / Kotlin raw string as an empty string and
	// the third as the start of a normal string. A // line inside
	// the block was then blanked as a comment, and a /* inside
	// it opened a phantom block comment that swallowed the rest
	// of the file — blankLiteralContents then ran on mangled
	// text and the rule read the wrong method (or none).
	lines := []string{
		`public class Ev {`,
		`  String s = """`,
		`    // not a comment`,
		`    /* not a comment either`,
		`    still a string */`,
		`  """;`,
		`  int x = 1; // a real comment`,
		`  String k = """raw // also not a comment { }""";`,
		`  int y = 2;`,
		`}`,
	}
	got := codeText(lines)
	// Length invariant: one byte out per byte in.
	want := 0
	for _, l := range lines {
		want += len(l) + 1
	}
	if len(got) != want {
		t.Fatalf("codeText length: got %d, want %d", len(got), want)
	}
	// The text-block contents survive verbatim (blankLiteralContents
	// blanks them later); the code after the block survives too.
	for _, frag := range []string{`// not a comment`, `/* not a comment either`, `still a string */`, `int x = 1;`, `int y = 2;`} {
		if !strings.Contains(got, frag) {
			t.Fatalf("codeText lost %q — the text block swallowed it", frag)
		}
	}
	// The real line comment after the block IS stripped.
	if strings.Contains(got, "a real comment") {
		t.Fatalf("codeText left a real // comment in the output")
	}
}

func TestDispatchEventRuleBlockCommentsBeforeEvents(t *testing.T) {
	// Regression: with Javadoc-style /* */ blocks above the
	// events, correct dispatches must pass — the old codeText
	// dropped bytes at each "*/" and the rule read the NEXT
	// event's body, flagging AdLoaded/AdImpression in AdMob.
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
/**
 * A native ad component.
 * More documentation here.
 */
@DesignerComponent(version = 1, description = "")
public class Ev extends AndroidNonvisibleComponent {
  public Ev(ComponentContainer container) { super(container); }
  /* A block comment between methods,
     spanning lines, with a } inside. */
  @SimpleEvent(description = "A native ad loaded.")
  public void AdLoaded() {
    EventDispatcher.dispatchEvent(this, "AdLoaded");
  }
  @SimpleEvent(description = "A native ad failed.")
  public void AdFailedToLoad(String error) {
    EventDispatcher.dispatchEvent(this, "AdFailedToLoad", error);
  }
  @SimpleEvent(description = "The user tapped.")
  public void AdClicked() {
    EventDispatcher.dispatchEvent(this, "AdClicked");
  }
  @SimpleEvent(description = "Impression.")
  public void AdImpression() {
    EventDispatcher.dispatchEvent(this, "AdImpression");
  }
  @SimpleEvent(description = "Overlay closed.")
  public void AdClosed() {
    EventDispatcher.dispatchEvent(this, "AdClosed");
  }
}`
	sf := scanTestFile(t, "Ev.java", "java", src)
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("correct dispatches with block comments must pass, got %+v", diags)
	}
	// And a real mismatch in the same file must still be caught.
	bad := strings.Replace(src, `EventDispatcher.dispatchEvent(this, "AdImpression");`, `EventDispatcher.dispatchEvent(this, "AdClosed");`, 1)
	sf = scanTestFile(t, "Ev.java", "java", bad)
	ctx = &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	diags := (&DispatchEventRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" {
		t.Fatalf("real mismatch with block comments present: want exactly 1 ERROR, got %+v", diags)
	}
	if !strings.Contains(diags[0].Message, `"AdImpression"`) || !strings.Contains(diags[0].File, ":") {
		t.Fatalf("real mismatch must name the enclosing event AdImpression, got %+v", diags)
	}
}

// TestDispatchEventRuleLongerIdentifierSkipped pins the C-P1-1 fix:
// "dispatchEvent" inside a longer identifier (myDispatchEvent,
// redispatchEvent) is not an MIT dispatch — the old code matched
// the substring and parsed the call, so a wrong event name inside
// such a method reported a spurious mismatch.
func TestDispatchEventRuleLongerIdentifierSkipped(t *testing.T) {
	for _, body := range []string{
		`    myDispatchEvent(this, "Grade", name, grade);`,
		`    redispatchEvent(this, "Grade", name, grade);`,
		`    com.other.EventDispatcher.dispatchEvent(this, "Grade", name, grade);`,
		`    foo.dispatchEvent(this, "Grade", name, grade);`,
	} {
		sf := scanTestFile(t, "Ev.java", "java", dispatchTestSrc(body))
		ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
		if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
			t.Fatalf("body %q: non-MIT dispatch must be skipped, got %+v", body, diags)
		}
	}
}

// TestDispatchEventRuleFullyQualifiedMitPasses: MIT's own
// fully-qualified dispatcher name is still accepted.
func TestDispatchEventRuleFullyQualifiedMitPasses(t *testing.T) {
	sf := scanTestFile(t, "Ev.java", "java", dispatchTestSrc(`    com.google.appinventor.components.runtime.EventDispatcher.dispatchEvent(this, "Graded", name, grade);`))
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	if diags := (&DispatchEventRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("fully-qualified MIT dispatch must pass, got %+v", diags)
	}
}

// C-IMP-3: two events in one file share one comment-strip +
// literal-blanking of that file. The first event passes, the second
// mismatches its name — both must still be judged correctly from
// the shared stripped text (a per-file cache keyed wrong would read
// the second event's body at the first event's offsets, or vice versa).
func TestDispatchEventRuleTwoEventsShareOneStrip(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
@DesignerComponent(version = 1, description = "")
public class Ev extends AndroidNonvisibleComponent {
  public Ev(ComponentContainer container) { super(container); }
  @SimpleEvent(description = "")
  public void First(String name) {
    EventDispatcher.dispatchEvent(this, "First", name);
  }
  @SimpleEvent(description = "")
  public void Second(String name) {
    EventDispatcher.dispatchEvent(this, "Wrong", name);
  }
}`
	sf := scanTestFile(t, "Ev.java", "java", src)
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	diags := (&DispatchEventRule{}).Check(ctx)
	if len(diags) != 1 || diags[0].Level != "ERROR" || !strings.Contains(diags[0].Message, `"Wrong"`) {
		t.Fatalf("want exactly the Second-event name ERROR, got %+v", diags)
	}
}
