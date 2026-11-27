package diagnostics

import (
	"strings"
	"testing"
)

// C-P2-6: the diagnostics collector had no Xtend pattern — Xtend
// compiler errors fell through unparsed. The lines below are the
// exact raw output of the AixfyXtend driver on a broken .xtend file
// (undefined variable), captured from a live build.
func TestC_P2_6_XtendError(t *testing.T) {
	c := NewCollector()
	c.Feed("9    [main] ERROR e.compiler.batch.XtendBatchCompiler  - ")
	c.Feed("ERROR: \tXtendTest.xtend - /home/hatch/workspace/.tmp/xtend-broken/src/com/example/xtendtest/XtendTest.xtend")
	c.Feed("16: The method or field unknownVariable is undefined")

	errs := c.Errors()
	if len(errs) != 1 {
		t.Fatalf("expected 1 error, got %d: %+v", len(errs), errs)
	}
	d := errs[0]
	if d.File != "/home/hatch/workspace/.tmp/xtend-broken/src/com/example/xtendtest/XtendTest.xtend" || d.Line != 16 {
		t.Fatalf("wrong location: %+v", d)
	}
	if !strings.Contains(d.Message, "unknownVariable") {
		t.Fatalf("message lost the problem: %q", d.Message)
	}
	if d.Hint == "" {
		t.Fatal("expected a hint for an undefined name")
	}
}

// The engine logs each issue twice — the same diagnostic must be
// reported once.
func TestC_P2_6_XtendDuplicateDeduped(t *testing.T) {
	c := NewCollector()
	for i := 0; i < 2; i++ {
		c.Feed("9    [main] ERROR e.compiler.batch.XtendBatchCompiler  - ")
		c.Feed("ERROR: \tXtendTest.xtend - /tmp/x/src/com/example/XtendTest.xtend")
		c.Feed("16: The method or field unknownVariable is undefined")
	}

	if len(c.Errors()) != 1 {
		t.Fatalf("expected 1 error after the duplicate block, got %d", len(c.Errors()))
	}
}

// The known engine noise must stay noise: the MissingResourceException
// lines, their stack traces, and the "compilation failed" summary
// are not diagnostics.
func TestC_P2_6_XtendNoiseIgnored(t *testing.T) {
	c := NewCollector()
	c.Feed("0    [main] ERROR xt.validation.ResourceValidatorImpl  - The string resource '_UI_DiagnosticRoot_diagnostic' could not be located")
	c.Feed("0 [main] ERROR org.eclipse.xtext.validation.ResourceValidatorImpl  - The string resource '_UI_DiagnosticRoot_diagnostic' could not be located")
	c.Feed("\tat org.eclipse.xtext.util.OnChangeEvictingCache.get(OnChangeEvictingCache.java:79)")
	c.Feed("error Xtend compilation failed with 1 error(s)")

	if c.HasErrors() {
		t.Fatalf("expected no errors from engine noise, got %+v", c.Errors())
	}
}

// Xtend warnings use the same two-line shape with a WARNING: tag.
func TestC_P2_6_XtendWarning(t *testing.T) {
	c := NewCollector()
	c.Feed("WARNING: \tXtendTest.xtend - /tmp/x/src/com/example/XtendTest.xtend")
	c.Feed("29: Discouraged use of raw type List")

	if len(c.Errors()) != 0 {
		t.Fatalf("expected 0 errors, got %d", len(c.Errors()))
	}
	if len(c.Warnings()) != 1 || c.Warnings()[0].Line != 29 {
		t.Fatalf("expected 1 warning at line 29, got %+v", c.Warnings())
	}
}

// A file line with no message line after it is not a complete issue —
// the pending is cancelled and the next line is still processed
// normally.
func TestC_P2_6_XtendFileLineWithoutMessage(t *testing.T) {
	c := NewCollector()
	c.Feed("ERROR: \tXtendTest.xtend - /tmp/x/src/com/example/XtendTest.xtend")
	c.Feed("src/com/example/MyExt.java:12: error: cannot find symbol")

	if len(c.Errors()) != 1 || c.Errors()[0].File != "src/com/example/MyExt.java" {
		t.Fatalf("expected only the javac error, got %+v", c.Errors())
	}
}
