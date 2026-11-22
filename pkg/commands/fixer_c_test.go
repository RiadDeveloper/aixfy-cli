package commands

// Tests for the round-3 P2 Auditor C fixes.

import (
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// C6: Java keywords are not package segments or class names, and the
// name error message must mention '-'/'_'.
func TestValidateCreateArgsJavaKeywords(t *testing.T) {
	for _, tc := range []struct{ name, pkg, lang string }{
		{"MyExt", "com.class.foo", "java"},
		{"MyExt", "com.int.foo", "java"},
		{"MyExt", "com.example.void", "java"},
		{"class", "com.example", "java"},
		{"int", "com.example", "java"},
		{"MyExt", "com.true.foo", "java"},
	} {
		if err := validateCreateArgs(tc.name, tc.pkg, tc.lang, false); err == nil {
			t.Fatalf("validateCreateArgs(%q, %q, %q, false) should have failed (Java keyword)", tc.name, tc.pkg, tc.lang)
		}
	}
	// Hyphenated names are accepted (via toPascalCase), so the
	// error message must not claim only letters and digits.
	if err := validateCreateArgs("my-ext", "com.example", "java", false); err != nil {
		t.Fatalf("hyphenated name rejected: %v", err)
	}
	if err := validateCreateArgs("123abc", "com.example", "java", false); err == nil {
		t.Fatal("name starting with a digit should still fail")
	} else if !strings.Contains(err.Error(), "'-'") || !strings.Contains(err.Error(), "'_'") {
		t.Fatalf("name error must mention '-'/'_', got: %v", err)
	}
}

// C17: a double StartTask must not panic, mirroring StopTask's
// no-op-when-idle behaviour.
func TestStartTaskDoubleStartIsNoop(t *testing.T) {
	lgr := services.NewLogger()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("StartTask panicked on double start: %v", r)
		}
	}()
	lgr.StartTask("first")
	lgr.StartTask("second") // stray start: warning + no-op, not a panic
	lgr.StopTask(true)
	// Normal cycle still works afterwards.
	lgr.StartTask("third")
	lgr.StopTask(true)
}

// C15: the prune regex must match generated names for versions
// containing '+', and must not match hand-added dotted names.
func TestGeneratedLibXMLReMatchesPlusVersion(t *testing.T) {
	for _, name := range []string{
		"com_example_foo_1_0_0+build.xml",
		"org_jetbrains_kotlin_kotlin-stdlib_2_4_21.xml",
		"provided-deps.xml",
	} {
		if !generatedLibXMLRe.MatchString(name) {
			t.Fatalf("generatedLibXMLRe should match %q", name)
		}
	}
	for _, name := range []string{
		"my.hand.added.xml",
		"foo bar.xml",
		"foo.xml.bak",
		"foo.txt",
	} {
		if generatedLibXMLRe.MatchString(name) {
			t.Fatalf("generatedLibXMLRe must not match %q", name)
		}
	}
}

// C15: the library name attribute must be XML-escaped.
func TestXmlEscapeCoordinate(t *testing.T) {
	escaped := xmlEscape(`com.example:foo"bar<baz>&qux`)
	// Raw metacharacters must be gone; '&' survives only as part
	// of an entity (&quot;/&#34;, &lt;, &gt;, &amp;).
	stripped := escaped
	for _, ent := range []string{"&quot;", "&#34;", "&lt;", "&gt;", "&amp;", "&#39;"} {
		stripped = strings.ReplaceAll(stripped, ent, "")
	}
	if strings.ContainsAny(stripped, `"<>&`) {
		t.Fatalf("escaped coordinate still contains raw XML metacharacters: %q", escaped)
	}
	if !strings.Contains(escaped, "&quot;") && !strings.Contains(escaped, "&#34;") {
		t.Fatalf("quote was not escaped: %q", escaped)
	}
	if !strings.Contains(escaped, "&lt;") || !strings.Contains(escaped, "&amp;") {
		t.Fatalf("angle bracket / ampersand were not escaped: %q", escaped)
	}
	if got := xmlEscape("com.example:foo:1.0.0"); got != "com.example:foo:1.0.0" {
		t.Fatalf("plain coordinate must pass through unchanged, got %q", got)
	}
}

// C20: updateCoordLine already is section-aware (P1 round); a
// compile_time entry must update in place like any other section.
func TestUpdateCoordLineCompileTime(t *testing.T) {
	lines := []string{
		"compile_time:",
		"  - 'org.jetbrains.kotlin:kotlin-stdlib:2.4.21'",
		"dependencies:",
		"  - 'org.jetbrains.kotlin:kotlin-stdlib:2.4.21'",
	}
	if !updateCoordLine(lines, "compile_time", "org.jetbrains.kotlin:kotlin-stdlib:2.4.21", "org.jetbrains.kotlin:kotlin-stdlib:2.4.22") {
		t.Fatal("should have replaced the compile_time item")
	}
	if !strings.Contains(lines[1], "2.4.22") {
		t.Fatalf("compile_time line not updated: %q", lines[1])
	}
	if strings.Contains(lines[3], "2.4.22") {
		t.Fatalf("dependencies line must not be rewritten by a compile_time update: %q", lines[3])
	}
}
