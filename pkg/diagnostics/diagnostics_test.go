package diagnostics

import (
	"strings"
	"testing"
)

func TestJavacError(t *testing.T) {
	c := NewCollector()
	// Real javac output: error line, source snippet, caret, context.
	c.Feed("src/com/example/MyExt.java:12: error: cannot find symbol")
	c.Feed("        return foo;")
	c.Feed("               ^")
	c.Feed("  symbol:   variable foo")
	c.Feed("  location: class com.example.MyExt")
	c.Feed("1 error")

	errs := c.Errors()
	if len(errs) != 1 {
		t.Fatalf("expected 1 error, got %d", len(errs))
	}
	d := errs[0]
	if d.File != "src/com/example/MyExt.java" || d.Line != 12 {
		t.Fatalf("wrong location: %+v", d)
	}
	if !strings.Contains(d.Message, "cannot find symbol") || !strings.Contains(d.Message, "variable foo") {
		t.Fatalf("context lines not attached: %q", d.Message)
	}
	if d.Hint == "" {
		t.Fatal("expected a hint for cannot find symbol")
	}
}

func TestJavacPackageMissing(t *testing.T) {
	c := NewCollector()
	c.Feed("src/com/example/MyExt.java:3: error: package com.squareup.okhttp3 does not exist")

	errs := c.Errors()
	if len(errs) != 1 {
		t.Fatalf("expected 1 error, got %d", len(errs))
	}
	if !strings.Contains(errs[0].Hint, "aixfy sync") {
		t.Fatalf("expected sync hint, got %q", errs[0].Hint)
	}
}

func TestKotlincError(t *testing.T) {
	c := NewCollector()
	c.Feed("e: src/com/example/MyExt.kt: (8, 12): Unresolved reference: foo")

	errs := c.Errors()
	if len(errs) != 1 {
		t.Fatalf("expected 1 error, got %d", len(errs))
	}
	d := errs[0]
	if d.File != "src/com/example/MyExt.kt" || d.Line != 8 || d.Col != 12 {
		t.Fatalf("wrong location: %+v", d)
	}
	if d.Hint == "" {
		t.Fatal("expected a hint for Unresolved reference")
	}
}

func TestNoiseIgnored(t *testing.T) {
	c := NewCollector()
	c.Feed("Picked 3 source file(s)")
	c.Feed("Note: Some input files use unchecked or unsafe operations.")
	c.Feed("Note: Recompile with -Xlint:unchecked for details.")
	c.Feed("warning: [options] source value 8 is obsolete and will be removed in a future release")
	c.Feed("src/com/example/MyExt.java:3: note: something happened")

	if c.HasErrors() {
		t.Fatalf("expected no errors, got %+v", c.Errors())
	}
}

func TestProcessorFileError(t *testing.T) {
	c := NewCollector()
	c.Feed("/tmp/proj/assets/icon.png: The source file doesn't exist.")

	errs := c.Errors()
	if len(errs) != 1 {
		t.Fatalf("expected 1 error, got %d", len(errs))
	}
	if errs[0].File != "/tmp/proj/assets/icon.png" {
		t.Fatalf("wrong file: %+v", errs[0])
	}
	if errs[0].Hint == "" {
		t.Fatal("expected a hint for the missing icon")
	}

	// A plain "path: info" line is not an error.
	c2 := NewCollector()
	c2.Feed("/tmp/proj/out/classes.jar: created")
	if c2.HasErrors() {
		t.Fatalf("expected no errors, got %+v", c2.Errors())
	}
}

func TestHintForError(t *testing.T) {
	h := HintForError(errString(`exec: "javac": executable file not found in $PATH`))
	if !strings.Contains(h, "JDK") {
		t.Fatalf("expected JDK hint, got %q", h)
	}
	if HintForError(errString("exit status 1")) != "" {
		t.Fatal("expected no hint for a bare exit status")
	}
	// A missing src/AndroidManifest.xml already names the file and
	// the fix in the error itself; the generic "file missing" hint
	// would contradict it, so there must be no hint.
	if h := HintForError(errString("src/AndroidManifest.xml is missing at /tmp/x/src/AndroidManifest.xml: every extension project needs one — run `aixfy create` to scaffold a new project: no such file or directory")); h != "" {
		t.Fatalf("expected no hint for a missing manifest, got %q", h)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// The Kotlin compiler prefixes processor errors with its own level tag,
// sometimes twice ("error error: ..."). The collector must still pick
// the file path out of the line.
func TestProcessorFileErrorWithLevelPrefix(t *testing.T) {
	c := NewCollector()
	c.Feed("error error: /tmp/proj/assets/icon.png: The source file doesn't exist.")

	errs := c.Errors()
	if len(errs) != 1 {
		t.Fatalf("expected 1 error, got %d", len(errs))
	}
	if errs[0].File != "/tmp/proj/assets/icon.png" {
		t.Fatalf("wrong file: %+v", errs[0])
	}
	if errs[0].Hint == "" {
		t.Fatal("expected a hint for the missing icon")
	}
}

// P1-30: warnings are tracked separately from errors.
func TestCollectorSeparatesWarnings(t *testing.T) {
	c := NewCollector()
	c.Feed("src/com/example/MyExt.java:12: warning: [deprecation] foo is deprecated")
	c.Feed("src/com/example/MyExt.java:20: error: cannot find symbol")
	c.Feed("e: src/com/example/MyExt.kt: (3, 5): Unresolved reference: bar")
	c.Feed("w: src/com/example/MyExt.kt: (9, 1): Unused variable")
	if len(c.Errors()) != 2 {
		t.Fatalf("errors = %d, want 2: %+v", len(c.Errors()), c.Errors())
	}
	if len(c.Warnings()) != 2 {
		t.Fatalf("warnings = %d, want 2: %+v", len(c.Warnings()), c.Warnings())
	}
	if !c.HasErrors() || !c.HasWarnings() {
		t.Fatal("HasErrors/HasWarnings mismatch")
	}
	for _, d := range c.Errors() {
		if d.Warning {
			t.Fatalf("error marked as warning: %+v", d)
		}
	}
}
