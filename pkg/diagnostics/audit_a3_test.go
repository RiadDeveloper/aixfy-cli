package diagnostics

import (
	"strings"
	"testing"
)

// Batch A3, P2-7: the collector swallows an error that lands inside a
// javac error block — a processor-style "path: message" error printed
// within 4 lines after a javac error never reached Errors().
func TestA3_P2_7_ErrorInsideJavacBlockCollected(t *testing.T) {
	c := NewCollector()
	c.Feed("src/com/example/Foo.java:12: error: cannot find symbol")
	c.Feed("    String x = bar;")
	c.Feed("               ^")
	c.Feed("  symbol:   variable bar")
	c.Feed("/path/to/assets/icon.png: The source file doesn't exist.")
	c.Feed("src/com/example/Foo.java:20: error: ';' expected")

	errs := c.Errors()
	if len(errs) != 3 {
		t.Fatalf("want 3 errors (javac 12, missing icon, javac 20), got %d: %+v", len(errs), errs)
	}
	if !strings.Contains(errs[1].Message, "doesn't exist") {
		t.Fatalf("second error must be the missing-icon error, got %+v", errs[1])
	}
}

func TestA3_P2_7_ToolErrorInsideJavacBlockCollected(t *testing.T) {
	c := NewCollector()
	c.Feed("src/com/example/Foo.java:12: error: cannot find symbol")
	c.Feed("    String x = bar;")
	c.Feed("R8: Missing class com.example.Foo")
	c.Feed("src/com/example/Foo.java:20: error: ';' expected")

	errs := c.Errors()
	if len(errs) != 3 {
		t.Fatalf("want 3 errors (javac 12, R8, javac 20), got %d: %+v", len(errs), errs)
	}
	if !strings.Contains(errs[1].Message, "Missing class") {
		t.Fatalf("second error must be the R8 error, got %+v", errs[1])
	}
}

func TestA3_P2_7_JavacBlockContextStillAttached(t *testing.T) {
	// Control: ordinary javac block lines (source snippet, caret,
	// symbol context) must still attach to the pending error, not
	// create new errors.
	c := NewCollector()
	c.Feed("src/com/example/Foo.java:12: error: cannot find symbol")
	c.Feed("    String x = bar;")
	c.Feed("               ^")
	c.Feed("  symbol:   variable bar")
	c.Feed("  location: class com.example.Foo")
	c.Feed("1 error")

	errs := c.Errors()
	if len(errs) != 1 {
		t.Fatalf("want exactly 1 error, got %d: %+v", len(errs), errs)
	}
	if !strings.Contains(errs[0].Message, "variable bar") {
		t.Fatalf("symbol context must still attach: %q", errs[0].Message)
	}
}
