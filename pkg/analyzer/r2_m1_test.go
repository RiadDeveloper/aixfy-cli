package analyzer

import (
	"strings"
	"testing"
)

// R2-M1: the DispatchEvent name lookup searches ALL declarations
// with no class filter, so in a multi-component project component
// A's dispatchEvent can pick up component B's event of the same
// name and run the count/sequential checks against B's parameters
// — a spurious count ERROR, or a genuinely wrong count passing.
func TestR2M1_DispatchEventIgnoresOtherComponentsEvents(t *testing.T) {
	compA := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.runtime.EventDispatcher;
@DesignerComponent(version = 1, description = "")
public class A extends AndroidNonvisibleComponent {
  public A(ComponentContainer container) { super(container); }
  @SimpleEvent(description = "")
  public void Foo(String name, int grade) {
    EventDispatcher.dispatchEvent(this, "Bar", name, grade);
  }
}`
	compB := `package com.example;
import com.google.appinventor.components.annotations.*;
@DesignerComponent(version = 1, description = "")
public class B extends AndroidNonvisibleComponent {
  public B(ComponentContainer container) { super(container); }
  @SimpleEvent(description = "")
  public void Bar(String only) {
  }
}`
	sfA := scanTestFile(t, "A.java", "java", compA)
	sfB := scanTestFile(t, "B.java", "java", compB)
	ctx := &SourceContext{Files: []SourceFile{sfA, sfB}, Decls: append(scanBlocks(sfA), scanBlocks(sfB)...)}
	diags := (&DispatchEventRule{}).Check(ctx)
	// The call has the right argument count for Foo (2) and the
	// wrong name: exactly one ERROR, the name mismatch. B's
	// one-parameter Bar must not drive a spurious count ERROR.
	if len(diags) != 1 || diags[0].Level != "ERROR" {
		t.Fatalf("want exactly one name-mismatch ERROR, got %+v", diags)
	}
	if !strings.Contains(diags[0].Message, "no event with that name exists") {
		t.Fatalf("name error must say no such event exists in this component, got %q", diags[0].Message)
	}

	// Reverse direction: a genuinely wrong count must not pass
	// because B's Bar happens to declare that many parameters.
	compAWrongCount := strings.Replace(compA, `EventDispatcher.dispatchEvent(this, "Bar", name, grade);`, `EventDispatcher.dispatchEvent(this, "Bar", name);`, 1)
	sfA2 := scanTestFile(t, "A.java", "java", compAWrongCount)
	ctx2 := &SourceContext{Files: []SourceFile{sfA2, sfB}, Decls: append(scanBlocks(sfA2), scanBlocks(sfB)...)}
	diags2 := (&DispatchEventRule{}).Check(ctx2)
	var countErrs int
	for _, d := range diags2 {
		if d.Level == "ERROR" && strings.Contains(d.Message, "argument(s) but the event") {
			countErrs++
		}
	}
	if countErrs != 1 {
		t.Fatalf("one-value call for two-parameter Foo must produce a count ERROR, got %+v", diags2)
	}
}
